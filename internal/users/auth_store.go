package users

import (
	"context"
	"errors"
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
	CompletePasswordChange(context.Context, uuid.UUID, string) (int64, error)
	ConsumeOTP(context.Context, uuid.UUID, int64) error
	StageOTP(context.Context, uuid.UUID, string, time.Time) error
	ActivateOTP(context.Context, uuid.UUID, string, int64) error
	DisableOTP(context.Context, uuid.UUID) error
}

func (s *PostgresStore) WithAuthTx(q database.Querier) AuthStore { return NewPostgresStore(q) }
func (s *PostgresStore) LockByID(ctx context.Context, id uuid.UUID) (User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx, `SELECT `+authColumns+` FROM users WHERE id=$1 AND deletion_started_at IS NULL FOR UPDATE`, id))
}

// LockByEmail loads and locks an account in the caller's transaction.
func (s *PostgresStore) LockByEmail(ctx context.Context, email string) (User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx, `SELECT `+authColumns+` FROM users WHERE email=$1 AND deletion_started_at IS NULL FOR UPDATE`, email))
}

const authColumns = `id,email,password_hash,quota_bytes,created_at,otp_secret,otp_secret_pending,security_version,otp_last_step,otp_pending_until,blocked_at,password_change_required,role`

// CompletePasswordChange runs with the user row already locked. The trigger
// revokes old sessions and sets the version for the new session.
func (s *PostgresStore) CompletePasswordChange(ctx context.Context, id uuid.UUID, hash string) (int64, error) {
	const query = `UPDATE users SET password_hash=$2, password_change_required=false
		WHERE id=$1 AND blocked_at IS NULL AND password_change_required
		RETURNING security_version`
	var version int64
	if err := s.db.QueryRowContext(ctx, query, id, hash).Scan(&version); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errors.New("password change could not be confirmed")
	}
	return version, nil
}

// ChangePassword updates a locked permanent account and fires the session revocation trigger.
func (s *PostgresStore) ChangePassword(ctx context.Context, id uuid.UUID, hash string) error {
	var changed uuid.UUID
	return s.db.QueryRowContext(ctx, `UPDATE users SET password_hash=$2
		WHERE id=$1 AND blocked_at IS NULL AND NOT password_change_required RETURNING id`, id, hash).Scan(&changed)
}

// ResetPasswordByID sets a temporary password on a locked account. The B4
// trigger revokes sessions and keeps the active TOTP secret and replay state.
func (s *PostgresStore) ResetPasswordByID(ctx context.Context, id uuid.UUID, hash string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET password_hash=$2, password_change_required=true WHERE id=$1`, id, hash)
	return err
}

// ReplaceOTP installs a verified factor and consumes its step on a locked
// account. The B4 trigger revokes sessions and clears pending enrollment.
func (s *PostgresStore) ReplaceOTP(ctx context.Context, id uuid.UUID, secret string, step int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET otp_secret=$2, otp_last_step=$3, security_version=security_version+1 WHERE id=$1`, id, secret, step)
	return err
}

// ConsumeOTP advances replay state after the caller matches a code against the
// active secret of a locked user. Only the step is sent to PostgreSQL.
func (s *PostgresStore) ConsumeOTP(ctx context.Context, id uuid.UUID, step int64) error {
	result, err := s.db.ExecContext(ctx, `UPDATE users SET otp_last_step=$2 WHERE id=$1 AND COALESCE(otp_secret,'')<>'' AND (otp_last_step IS NULL OR otp_last_step<$2)`, id, step)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("otp consumption could not be confirmed")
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
