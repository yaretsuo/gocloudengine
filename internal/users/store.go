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
	ByEmail(ctx context.Context, email string) (User, error)
	ByID(ctx context.Context, id uuid.UUID) (User, error)
	Profile(ctx context.Context, id uuid.UUID) (Profile, error)
	SetStartPage(ctx context.Context, id uuid.UUID, page string) error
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
	return s.CreateAccount(ctx, email, passwordHash, quotaBytes, RoleUser, false)
}

// CreateAccount inserts an account using credentials prepared by the caller.
func (s *PostgresStore) CreateAccount(ctx context.Context, email, passwordHash string, quotaBytes int64, role Role, temporary bool) (User, error) {
	return s.createAccount(ctx, nil, email, passwordHash, quotaBytes, role, temporary)
}

// CreateAccountWithID inserts an account using the ID bound to its confirmation.
func (s *PostgresStore) CreateAccountWithID(ctx context.Context, id uuid.UUID, email, passwordHash string, quotaBytes int64, role Role, temporary bool) (User, error) {
	return s.createAccount(ctx, &id, email, passwordHash, quotaBytes, role, temporary)
}

func (s *PostgresStore) createAccount(ctx context.Context, id *uuid.UUID, email, passwordHash string, quotaBytes int64, role Role, temporary bool) (User, error) {
	const query = `
		INSERT INTO users (email, password_hash, quota_bytes, role, password_change_required, id)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6::uuid, gen_random_uuid()))
		RETURNING ` + authColumns

	u, err := s.scanUser(s.db.QueryRowContext(ctx, query, email, passwordHash, quotaBytes, role, temporary, id))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		if pgErr.ConstraintName == "users_pkey" {
			return User{}, apperr.Conflict("target account already exists")
		}
		return User{}, apperr.Conflict("email already registered")
	}
	if err != nil {
		if ctx.Err() != nil {
			return User{}, ctx.Err()
		}
		return User{}, errors.New("could not create user")
	}
	return u, nil
}

func (s *PostgresStore) ByEmail(ctx context.Context, email string) (User, error) {
	const query = `
		SELECT ` + authColumns + `
		FROM users
		WHERE email = $1 AND deletion_started_at IS NULL`
	return s.scanUser(s.db.QueryRowContext(ctx, query, email))
}

func (s *PostgresStore) ByID(ctx context.Context, id uuid.UUID) (User, error) {
	const query = `
		SELECT ` + authColumns + `
		FROM users
		WHERE id = $1 AND deletion_started_at IS NULL`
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
		       COALESCE((SELECT sum(size) FROM file_versions WHERE owner_id=u.id), 0),
		       LEAST(COALESCE((SELECT sum(reserved_bytes) FROM upload_operations
		                     WHERE owner_id=u.id AND state='pending'),0),9223372036854775807)::bigint,
		       COALESCE(u.otp_secret,'') <> '', u.start_page
		FROM users u
		WHERE u.id = $1 AND u.deletion_started_at IS NULL`

	var p Profile
	err := s.db.QueryRowContext(ctx, query, id).Scan(
		&p.ID, &p.Email, &p.QuotaBytes, &p.CreatedAt, &p.UsedBytes, &p.ReservedBytes, &p.TOTPEnabled, &p.StartPage,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, apperr.NotFound("user not found")
	}
	if err != nil {
		return Profile{}, fmt.Errorf("load user profile: %w", err)
	}
	return p, nil
}

// SetStartPage changes only the preference, preserving active sessions.
func (s *PostgresStore) SetStartPage(ctx context.Context, id uuid.UUID, page string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE users SET start_page = $2
		WHERE id = $1 AND deletion_started_at IS NULL`, id, page)
	if err != nil {
		return fmt.Errorf("update start page: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count updated profiles: %w", err)
	}
	if n == 0 {
		return apperr.NotFound("user not found")
	}
	return nil
}

func (s *PostgresStore) scanUser(row *sql.Row) (User, error) {
	var (
		u          User
		otpSecret  sql.NullString
		otpPending sql.NullString
	)
	err := row.Scan(
		&u.ID, &u.Email, &u.PasswordHash, &u.QuotaBytes, &u.CreatedAt, &otpSecret, &otpPending, &u.SecurityVersion, &u.OTPLastStep, &u.OTPPendingUntil,
		&u.BlockedAt, &u.PasswordChangeRequired, &u.Role,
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
