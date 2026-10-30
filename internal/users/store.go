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
	UpdateOTPSecret(ctx context.Context, id uuid.UUID, secret string) error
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
		SELECT id, email, password_hash, quota_bytes, created_at, otp_secret
		FROM users
		WHERE email = $1`
	return s.scanUser(s.db.QueryRowContext(ctx, query, email))
}

func (s *PostgresStore) ByID(ctx context.Context, id uuid.UUID) (User, error) {
	const query = `
		SELECT id, email, password_hash, quota_bytes, created_at, otp_secret
		FROM users
		WHERE id = $1`
	return s.scanUser(s.db.QueryRowContext(ctx, query, id))
}

// UpdateOTPSecret persists the base32 TOTP secret of an account. An empty
// secret disables two-factor authentication.
func (s *PostgresStore) UpdateOTPSecret(ctx context.Context, id uuid.UUID, secret string) error {
	const query = `UPDATE users SET otp_secret = $2 WHERE id = $1`
	if _, err := s.db.ExecContext(ctx, query, id, secret); err != nil {
		return fmt.Errorf("update otp secret: %w", err)
	}
	return nil
}

// Profile performs a cross-domain read to report quota usage. It is read-only
// and intentionally lives here to keep /me a single query.
func (s *PostgresStore) Profile(ctx context.Context, id uuid.UUID) (Profile, error) {
	const query = `
		SELECT u.id, u.email, u.password_hash, u.quota_bytes, u.created_at,
		       COALESCE(SUM(f.size) FILTER (WHERE f.deleted_at IS NULL), 0)
		FROM users u
		LEFT JOIN files f ON f.owner_id = u.id
		WHERE u.id = $1
		GROUP BY u.id`

	var p Profile
	err := s.db.QueryRowContext(ctx, query, id).Scan(
		&p.ID, &p.Email, &p.PasswordHash, &p.QuotaBytes, &p.CreatedAt, &p.UsedBytes,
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
		u         User
		otpSecret sql.NullString
	)
	err := row.Scan(
		&u.ID, &u.Email, &u.PasswordHash, &u.QuotaBytes, &u.CreatedAt, &otpSecret,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, apperr.NotFound("user not found")
	}
	if err != nil {
		return User{}, fmt.Errorf("load user: %w", err)
	}
	u.OTPSecret = otpSecret.String
	return u, nil
}
