package users

import (
	"context"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/resource"
)

// SetQuota serializes the operator change with A02 reservations and file
// membership. A new limit must cover both usage (including trash) and pending
// reservations. An explicit increase can always be made to unlimited.
func SetQuota(ctx context.Context, tx database.Transactor, email string, quota int64) error {
	email, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	if quota < resource.UnlimitedQuota {
		return apperr.Validation("invalid storage quota")
	}
	return tx.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := NewPostgresStore(q)
		user, err := store.LockByEmail(ctx, email)
		if err != nil {
			return err
		}
		return store.SetQuotaByID(ctx, user.ID, quota)
	})
}

// SetQuotaByID checks and updates quota after the caller locks the user row.
// The usage query must be a separate statement after that lock so it sees A02
// reservations committed while the lock was being acquired.
func (s *PostgresStore) SetQuotaByID(ctx context.Context, id uuid.UUID, quota int64) error {
	if quota < resource.UnlimitedQuota {
		return apperr.Validation("invalid storage quota")
	}
	if quota != resource.UnlimitedQuota {
		var fits bool
		err := s.db.QueryRowContext(ctx, `SELECT
			COALESCE((SELECT sum(size) FROM file_versions WHERE owner_id=$1),0) +
			COALESCE((SELECT sum(reserved_bytes) FROM upload_operations WHERE owner_id=$1 AND state='pending'),0)
			<= $2::bigint`, id, quota).Scan(&fits)
		if err != nil {
			return err
		}
		if !fits {
			return apperr.Conflict("quota must cover used bytes and active upload reservations")
		}
	}
	_, err := s.db.ExecContext(ctx, `UPDATE users SET quota_bytes=$2 WHERE id=$1`, id, quota)
	return err
}
