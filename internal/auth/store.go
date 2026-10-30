package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
)

type RefreshToken struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	FamilyID  uuid.UUID
	TokenHash []byte
	UserAgent string
	ExpiresAt time.Time
	RevokedAt *time.Time
	CreatedAt time.Time
}

type TokenStore interface {
	WithTx(q database.Querier) TokenStore
	Create(ctx context.Context, t RefreshToken) error
	ByHashForUpdate(ctx context.Context, hash []byte) (RefreshToken, error)
	Revoke(ctx context.Context, id uuid.UUID, at time.Time) error
	RevokeFamily(ctx context.Context, familyID uuid.UUID, at time.Time) error
	DeleteExpired(ctx context.Context, before time.Time) (int64, error)
}

type PostgresTokenStore struct {
	db database.Querier
}

func NewPostgresTokenStore(db database.Querier) *PostgresTokenStore {
	return &PostgresTokenStore{db: db}
}

func (s *PostgresTokenStore) WithTx(q database.Querier) TokenStore {
	return &PostgresTokenStore{db: q}
}

func (s *PostgresTokenStore) Create(ctx context.Context, t RefreshToken) error {
	const query = `
		INSERT INTO refresh_tokens (id, user_id, family_id, token_hash, user_agent, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING created_at`
	err := s.db.QueryRowContext(ctx, query,
		t.ID, t.UserID, t.FamilyID, t.TokenHash, t.UserAgent, t.ExpiresAt,
	).Scan(&t.CreatedAt)
	if err != nil {
		return fmt.Errorf("create refresh token: %w", err)
	}
	return nil
}

func (s *PostgresTokenStore) ByHashForUpdate(ctx context.Context, hash []byte) (RefreshToken, error) {
	const query = `
		SELECT id, user_id, family_id, token_hash, user_agent, expires_at, revoked_at, created_at
		FROM refresh_tokens
		WHERE token_hash = $1
		FOR UPDATE`

	var (
		t       RefreshToken
		revoked sql.NullTime
	)
	err := s.db.QueryRowContext(ctx, query, hash).Scan(
		&t.ID, &t.UserID, &t.FamilyID, &t.TokenHash, &t.UserAgent,
		&t.ExpiresAt, &revoked, &t.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return RefreshToken{}, apperr.NotFound("refresh token not found")
	}
	if err != nil {
		return RefreshToken{}, fmt.Errorf("load refresh token: %w", err)
	}
	if revoked.Valid {
		t.RevokedAt = &revoked.Time
	}
	return t, nil
}

func (s *PostgresTokenStore) Revoke(ctx context.Context, id uuid.UUID, at time.Time) error {
	const query = `UPDATE refresh_tokens SET revoked_at = $2 WHERE id = $1 AND revoked_at IS NULL`
	if _, err := s.db.ExecContext(ctx, query, id, at); err != nil {
		return fmt.Errorf("revoke refresh token: %w", err)
	}
	return nil
}

func (s *PostgresTokenStore) RevokeFamily(ctx context.Context, familyID uuid.UUID, at time.Time) error {
	const query = `UPDATE refresh_tokens SET revoked_at = $2 WHERE family_id = $1 AND revoked_at IS NULL`
	if _, err := s.db.ExecContext(ctx, query, familyID, at); err != nil {
		return fmt.Errorf("revoke refresh token family: %w", err)
	}
	return nil
}

func (s *PostgresTokenStore) DeleteExpired(ctx context.Context, before time.Time) (int64, error) {
	// Only delete tokens whose family lifetime is over. Revoked-but-unexpired
	// rows are kept so reuse detection can still revoke the whole family.
	const query = `DELETE FROM refresh_tokens WHERE expires_at < $1`
	res, err := s.db.ExecContext(ctx, query, before)
	if err != nil {
		return 0, fmt.Errorf("delete expired refresh tokens: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count deleted refresh tokens: %w", err)
	}
	return n, nil
}
