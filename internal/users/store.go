package users

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
)

type Store interface {
	Create(ctx context.Context, email, passwordHash string, quotaBytes int64) (User, error)
	ResetPassword(ctx context.Context, email, passwordHash string) error
	ByEmail(ctx context.Context, email string) (User, error)
	ByID(ctx context.Context, id uuid.UUID) (User, error)
	Profile(ctx context.Context, id uuid.UUID) (Profile, error)
	SetOTPSecretPending(ctx context.Context, id uuid.UUID, secret string) error
	ActivateOTPSecret(ctx context.Context, id uuid.UUID, pendingSecret string) error
}

type PostgresStore struct {
	db database.Querier
}

func NewPostgresStore(db database.Querier) *PostgresStore {
	return &PostgresStore{db: db}
}

func (s *PostgresStore) Create(ctx context.Context, email, passwordHash string, quotaBytes int64) (User, error) {
	const query = `
		INSERT INTO users (email, password_hash, quota_bytes)
		VALUES ($1, $2, $3)
		RETURNING id, email, password_hash, quota_bytes, created_at`

	var u User
	err := s.db.QueryRowContext(ctx, query, email, passwordHash, quotaBytes).
		Scan(&u.ID, &u.Email, &u.PasswordHash, &u.QuotaBytes, &u.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return User{}, apperr.Conflict("email already registered")
		}
		return User{}, fmt.Errorf("create user: %w", err)
	}
	return u, nil
}

func (s *PostgresStore) ByEmail(ctx context.Context, email string) (User, error) {
	const query = `
		SELECT ` + authColumns + `
		FROM users
		WHERE email = $1`
	return s.scanUser(s.db.QueryRowContext(ctx, query, email))
}

func (s *PostgresStore) ByID(ctx context.Context, id uuid.UUID) (User, error) {
	const query = `
		SELECT ` + authColumns + `
		FROM users
		WHERE id = $1`
	return s.scanUser(s.db.QueryRowContext(ctx, query, id))
}

// SetOTPSecretPending stages a base32 TOTP secret. It never changes the active
// factor; ConfirmTOTP promotes the pending secret after the user proves
// possession of it.
func (s *PostgresStore) SetOTPSecretPending(ctx context.Context, id uuid.UUID, secret string) error {
	const query = `UPDATE users SET otp_secret_pending = $2 WHERE id = $1`
	res, err := s.db.ExecContext(ctx, query, id, secret)
	if err != nil {
		return fmt.Errorf("stage pending otp secret: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("count staged otp secrets: %w", err)
	}
	if n == 0 {
		return apperr.NotFound("user not found")
	}
	return nil
}

// ActivateOTPSecret promotes exactly the pending secret that was just
// validated. The extra predicate closes the race between validation and
// activation if another enrollment request replaced the pending value.
func (s *PostgresStore) ActivateOTPSecret(ctx context.Context, id uuid.UUID, pendingSecret string) error {
	const query = `
		UPDATE users
		SET otp_secret = otp_secret_pending,
		    otp_secret_pending = NULL
		WHERE id = $1 AND otp_secret_pending = $2`
	res, err := s.db.ExecContext(ctx, query, id, pendingSecret)
	if err != nil {
		return fmt.Errorf("activate otp secret: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("count activated otp secrets: %w", err)
	}
	if n == 0 {
		return apperr.Conflict("two-factor enrollment is no longer pending")
	}
	return nil
}

// Profile performs a cross-domain read to report quota usage. It is read-only
// and intentionally lives here to keep /me a single query.
func (s *PostgresStore) Profile(ctx context.Context, id uuid.UUID) (Profile, error) {
	const query = `
		SELECT u.id, u.email, u.quota_bytes, u.created_at,
		       COALESCE((SELECT sum(size) FROM files WHERE owner_id=u.id), 0),
		       LEAST(COALESCE((SELECT sum(reserved_bytes) FROM upload_operations
		                     WHERE owner_id=u.id AND state='pending'),0),9223372036854775807)::bigint
		FROM users u
		WHERE u.id = $1`

	var p Profile
	err := s.db.QueryRowContext(ctx, query, id).Scan(
		&p.ID, &p.Email, &p.QuotaBytes, &p.CreatedAt, &p.UsedBytes, &p.ReservedBytes,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, apperr.NotFound("user not found")
	}
	if err != nil {
		return Profile{}, fmt.Errorf("load user profile: %w", err)
	}
	return p, nil
}

func (s *PostgresStore) scanUser(row *sql.Row) (User, error) {
	var (
		u          User
		otpSecret  sql.NullString
		otpPending sql.NullString
	)
	err := row.Scan(
		&u.ID, &u.Email, &u.PasswordHash, &u.QuotaBytes, &u.CreatedAt, &otpSecret, &otpPending, &u.SecurityVersion, &u.OTPLastStep, &u.OTPPendingUntil,
		&u.BlockedAt, &u.PasswordChangeRequired,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, apperr.NotFound("user not found")
	}
	if err != nil {
		return User{}, fmt.Errorf("load user: %w", err)
	}
	u.OTPSecret = otpSecret.String
	u.OTPSecretPending = otpPending.String
	return u, nil
}

// ResetPassword takes the user row lock as part of UPDATE. The existing
// security-change trigger advances the session version and revokes refresh
// tokens atomically, retaining both the active TOTP secret and replay state.
func (s *PostgresStore) ResetPassword(ctx context.Context, email, passwordHash string) error {
	var id uuid.UUID
	err := s.db.QueryRowContext(ctx, `UPDATE users SET password_hash=$2 WHERE email=$1 RETURNING id`, email, passwordHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return apperr.NotFound("user not found")
	}
	if err != nil {
		// Do not propagate database error detail that could include a hash.
		return errors.New("password reset could not be confirmed")
	}
	return nil
}
