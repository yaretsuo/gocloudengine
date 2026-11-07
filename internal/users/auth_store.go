package users

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
)

// AuthStore mutations are bound to the auth service's owner-locked transaction.
type AuthStore interface {
	ByEmail(context.Context, string) (User, error)
	ByID(context.Context, uuid.UUID) (User, error)
	WithAuthTx(database.Querier) AuthStore
	LockByID(context.Context, uuid.UUID) (User, error)
	ConsumeOTP(context.Context, uuid.UUID, string, int64) error
	StageOTP(context.Context, uuid.UUID, string, time.Time) error
	ActivateOTP(context.Context, uuid.UUID, string, int64) error
	DisableOTP(context.Context, uuid.UUID) error
}

func (s *PostgresStore) WithAuthTx(q database.Querier) AuthStore { return NewPostgresStore(q) }
func (s *PostgresStore) LockByID(ctx context.Context, id uuid.UUID) (User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx, `SELECT `+authColumns+` FROM users WHERE id=$1 FOR UPDATE`, id))
}

const authColumns = `id,email,password_hash,quota_bytes,created_at,otp_secret,otp_secret_pending,security_version,otp_last_step,otp_pending_until`

func (s *PostgresStore) ConsumeOTP(ctx context.Context, id uuid.UUID, secret string, step int64) error {
	result, err := s.db.ExecContext(ctx, `UPDATE users SET otp_last_step=$3 WHERE id=$1 AND otp_secret=$2 AND (otp_last_step IS NULL OR otp_last_step<$3)`, id, secret, step)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return apperr.New(401, "invalid_otp", "invalid or already used otp code")
	}
	return nil
}
func (s *PostgresStore) StageOTP(ctx context.Context, id uuid.UUID, secret string, until time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET otp_secret_pending=$2,otp_pending_until=$3 WHERE id=$1`, id, secret, until)
	return err
}
func (s *PostgresStore) ActivateOTP(ctx context.Context, id uuid.UUID, secret string, step int64) error {
	r, err := s.db.ExecContext(ctx, `UPDATE users SET otp_secret=$2,otp_last_step=$3,otp_secret_pending=NULL,otp_pending_until=NULL WHERE id=$1 AND otp_secret_pending=$2 AND otp_pending_until>clock_timestamp()`, id, secret, step)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return apperr.Conflict("two-factor enrollment expired or changed")
	}
	return nil
}
func (s *PostgresStore) DisableOTP(ctx context.Context, id uuid.UUID) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET otp_secret=NULL,otp_last_step=NULL,otp_secret_pending=NULL,otp_pending_until=NULL WHERE id=$1`, id)
	return err
}
