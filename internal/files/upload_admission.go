package files

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/resource"
)

type PendingConfirmation struct {
	Operation      UploadOperation
	Remaining      time.Duration
	AvailableBytes int64 // Confirmed reservation, or legacy hint for old fixtures.
}

// CreatePendingUpload is only T1. It never writes bytes or creates files.
func (r *UploadOperations) CreatePendingUpload(ctx context.Context, owner, id uuid.UUID, in UploadIntent) error {
	return r.WithTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		if r.capacity > 0 {
			// All capacity-bound T1 writers take this after users and before
			// operations; neither T2 nor cleanup waits for this lock.
			if _, err := tx.tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1195595089)`); err != nil {
				return err
			}
			var used int64
			if err := tx.tx.QueryRowContext(ctx, `SELECT pg_total_relation_size('upload_operations')`).Scan(&used); err != nil {
				return err
			}
			if used >= r.capacity {
				return apperr.New(http.StatusServiceUnavailable, "upload_capacity", "upload journal capacity exhausted")
			}
		}
		if in.FolderID != nil {
			owned, err := NewPostgresRepository(tx.tx).FolderOwned(ctx, owner, *in.FolderID)
			if err != nil {
				return err
			}
			if !owned {
				return apperr.NotFound("folder not found")
			}
		}
		used, err := NewPostgresRepository(tx.tx).UsedBytes(ctx, owner)
		if err != nil {
			return err
		}
		if used > tx.quota {
			resource.CountRejection("quota")
			return apperr.QuotaExceeded("storage quota exceeded")
		}
		var pending, count int64
		var reserved string
		// SUM(bigint) is numeric; clamp in SQL before casting to avoid overflow
		// from deliberately conservative migration charges on old operations.
		if err := tx.tx.QueryRowContext(ctx, `SELECT count(*),LEAST(COALESCE(sum(reserved_bytes),0),9223372036854775807)::text FROM upload_operations WHERE owner_id=$1 AND state='pending'`, owner).Scan(&pending, &reserved); err != nil {
			return err
		}
		var bytes int64
		if _, err := fmt.Sscan(reserved, &bytes); err != nil {
			return err
		}
		if r.maxFiles > 0 {
			if err := tx.tx.QueryRowContext(ctx, `SELECT count(*) FROM files WHERE owner_id=$1`, owner).Scan(&count); err != nil {
				return err
			}
			if count >= r.maxFiles || pending >= r.maxFiles-count {
				return resource.Denied("files")
			}
		}
		if in.ReserveBytes > 0 {
			available := tx.quota - used
			if bytes > available || (available == bytes && pending > 0) {
				resource.CountRejection("quota")
				return apperr.QuotaExceeded("quota reserved by other uploads")
			}
			charge := min(in.ReserveBytes, available-bytes)
			tx.reserved = &charge
		}
		_, err = tx.Create(in)
		return err
	})
}

// ConfirmPendingUpload always uses a NEW transaction against the supplied
// primary pool. The locking protocol also rejects a read-only standby. No
// identity/permission is returned unless the read transaction's COMMIT succeeds.
func (r *UploadOperations) ConfirmPendingUpload(ctx context.Context, owner, id uuid.UUID) (PendingConfirmation, error) {
	var result PendingConfirmation
	err := r.WithTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		op, err := tx.Lock()
		if err != nil {
			return err
		}
		if op.State != UploadPending {
			return ErrUploadTerminal
		}
		if op.Expired {
			return ErrUploadExpired
		}
		repo := NewPostgresRepository(tx.tx)
		if op.FolderID != nil {
			owned, err := repo.FolderOwned(ctx, owner, *op.FolderID)
			if err != nil {
				return err
			}
			if !owned {
				return apperr.NotFound("folder not found")
			}
		}
		used, err := repo.UsedBytes(ctx, owner)
		if err != nil {
			return err
		}
		var micros int64
		var primary bool
		err = tx.tx.QueryRowContext(ctx, `SELECT NOT pg_is_in_recovery(), GREATEST(0,FLOOR(EXTRACT(EPOCH FROM(expires_at-clock_timestamp()))*1000000))::bigint
			FROM upload_operations WHERE id=$1`, id).Scan(&primary, &micros)
		if err != nil {
			return err
		}
		if !primary {
			return fmt.Errorf("upload admission confirmation requires primary")
		}
		if micros <= 0 {
			return ErrUploadExpired
		}
		if micros > math.MaxInt64/int64(time.Microsecond) {
			return fmt.Errorf("upload remaining lifetime overflows duration")
		}
		available := max(0, tx.quota-used)
		if op.ReservedBytes != nil {
			available = min(available, *op.ReservedBytes)
		}
		result = PendingConfirmation{Operation: op, Remaining: time.Duration(micros) * time.Microsecond, AvailableBytes: available}
		return nil
	})
	if err != nil {
		return PendingConfirmation{}, err
	}
	return result, nil
}
