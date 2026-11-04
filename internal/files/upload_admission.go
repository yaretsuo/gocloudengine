package files

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

type PendingConfirmation struct {
	Operation      UploadOperation
	Remaining      time.Duration
	AvailableBytes int64 // A hint, not a reservation or final quota check.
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
			return apperr.QuotaExceeded("storage quota exceeded")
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
		result = PendingConfirmation{Operation: op, Remaining: time.Duration(micros) * time.Microsecond, AvailableBytes: max(0, tx.quota-used)}
		return nil
	})
	if err != nil {
		return PendingConfirmation{}, err
	}
	return result, nil
}
