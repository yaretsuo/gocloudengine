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
		return r.admitUpload(tx, in)
	})
}

func (r *UploadOperations) admitUpload(tx *UploadOperationTx, in UploadIntent) error {
	if err := tx.requireAdmission(); err != nil {
		return err
	}
	ctx, owner := tx.ctx, tx.ownerID
	if r.capacity > 0 || r.disk != nil {
		// All admissions take this after users and before the operation.
		if _, err := tx.tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1195595089)`); err != nil {
			return err
		}
	}
	if r.capacity > 0 {
		var used int64
		if err := tx.tx.QueryRowContext(ctx, `SELECT pg_total_relation_size('upload_operations')`).Scan(&used); err != nil {
			return err
		}
		if used >= r.capacity {
			return apperr.New(http.StatusServiceUnavailable, "upload_capacity", "upload journal capacity exhausted")
		}
	}

	repo := NewPostgresRepository(tx.tx)
	if in.FolderID != nil {
		owned, err := repo.FolderOwned(ctx, owner, *in.FolderID)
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
	var pending, reserved, pendingFiles int64
	// SUM(bigint) uses numeric; legacy reservations may include the old full
	// quota per row. Saturate the observation, then do subtraction safely.
	if err := tx.tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE replace_file_id IS NULL),LEAST(COALESCE(sum(reserved_bytes),0),9223372036854775807)::bigint
		FROM upload_operations WHERE owner_id=$1 AND state='pending'`, owner).Scan(&pending, &pendingFiles, &reserved); err != nil {
		return err
	}
	if in.Session != nil && in.Session.ReplaceFileID != nil {
		if in.Session.ExpectedGeneration == nil {
			return apperr.Validation("missing generation")
		}
		if err := tx.admitReplacement(*in.Session.ReplaceFileID, *in.Session.ExpectedGeneration); err != nil {
			return err
		}
	} else if r.maxFiles > 0 {
		var count int64
		if err := tx.tx.QueryRowContext(ctx, `SELECT count(*) FROM files WHERE owner_id=$1`, owner).Scan(&count); err != nil {
			return err
		}
		if count >= r.maxFiles || pendingFiles >= r.maxFiles-count {
			return resource.Denied("files")
		}
	}
	if in.ReserveBytes < 0 {
		return apperr.Validation("invalid upload reservation")
	}
	exact := in.ExactReservation || in.Session != nil
	if in.ReserveBytes > 0 || exact {
		charge, err := uploadQuotaCharge(tx.quota, used, reserved, pending, in.ReserveBytes, exact)
		if err != nil {
			return err
		}
		tx.reserved = &charge
		if r.disk != nil {
			if err := r.reserveDisk(tx, charge); err != nil {
				return err
			}
		} else if in.Session != nil {
			return fmt.Errorf("upload session requires disk admission")
		}
	} else if tx.quota != resource.UnlimitedQuota && used > tx.quota {
		return quotaDenied("storage quota exceeded")
	}
	_, err = tx.Create(in)
	return err
}

func quotaDenied(message string) error {
	resource.CountRejection("quota")
	return apperr.QuotaExceeded(message)
}

func uploadQuotaCharge(quota, used, reserved, pending, requested int64, exact bool) (int64, error) {
	if quota == resource.UnlimitedQuota {
		if reserved > math.MaxInt64-used || requested > math.MaxInt64-used-reserved {
			return 0, quotaDenied("account usage would exceed the supported byte count")
		}
		return requested, nil
	}
	available := quota - used
	if available < 0 || reserved > available || (exact && requested > available-reserved) {
		return 0, quotaDenied("storage quota exceeded, including active reservations")
	}
	if !exact && pending > 0 && available == reserved {
		return 0, quotaDenied("quota reserved by other uploads")
	}
	return min(requested, available-reserved), nil
}

func (r *UploadOperations) reserveDisk(tx *UploadOperationTx, charge int64) error {
	var active, owned, bytes, ownerBytes int64
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT count(*),count(*) FILTER(WHERE owner_id=$1),
		LEAST(COALESCE(sum(disk_reserved_bytes),0),9223372036854775807)::bigint,
		LEAST(COALESCE(sum(disk_reserved_bytes) FILTER(WHERE owner_id=$1),0),9223372036854775807)::bigint
		FROM upload_operations WHERE disk_reserved_bytes IS NOT NULL`, tx.ownerID).Scan(&active, &owned, &bytes, &ownerBytes)
	if err != nil {
		return err
	}
	if bytes > math.MaxInt64-charge {
		return resource.Denied("staging")
	}
	if err := r.disk.limits.AdmitStorage(r.disk.probe, active, owned, bytes, ownerBytes, charge); err != nil {
		return err
	}
	tx.diskReserved = &charge
	return nil
}

// ConfirmPendingUpload always uses a NEW transaction against the supplied
// primary pool. The locking protocol also rejects a read-only standby. No
// identity/permission is returned unless the read transaction's COMMIT succeeds.
func (r *UploadOperations) ConfirmPendingUpload(ctx context.Context, owner, id uuid.UUID) (PendingConfirmation, error) {
	var result PendingConfirmation
	err := r.WithTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		if err := tx.requireAdmission(); err != nil {
			return err
		}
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
		err = tx.tx.QueryRowContext(ctx, `SELECT NOT pg_is_in_recovery(), GREATEST(0,FLOOR(EXTRACT(EPOCH FROM(LEAST(expires_at,idle_until)-clock_timestamp()))*1000000))::bigint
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
		var available int64
		if op.ReservedBytes != nil {
			available = *op.ReservedBytes
		}
		if tx.quota != resource.UnlimitedQuota {
			available = max(0, tx.quota-used)
			if op.ReservedBytes != nil {
				available = min(available, *op.ReservedBytes)
			}
		}
		result = PendingConfirmation{Operation: op, Remaining: time.Duration(micros) * time.Microsecond, AvailableBytes: available}
		return nil
	})
	if err != nil {
		return PendingConfirmation{}, err
	}
	return result, nil
}
