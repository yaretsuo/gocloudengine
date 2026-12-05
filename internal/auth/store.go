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
	ID              uuid.UUID
	UserID          uuid.UUID
	FamilyID        uuid.UUID
	TokenHash       []byte
	UserAgent       string
	ExpiresAt       time.Time
	RevokedAt       *time.Time
	CreatedAt       time.Time
	FamilyExpiresAt time.Time
	SecurityVersion int64
	MFA             bool
}

type TokenStore interface {
	WithTx(q database.Querier) TokenStore
	Create(ctx context.Context, t RefreshToken) error
	ByHashForUpdate(ctx context.Context, hash []byte) (RefreshToken, error)
	Revoke(ctx context.Context, id uuid.UUID, at time.Time) error
	RevokeFamily(ctx context.Context, familyID uuid.UUID, at time.Time) error
	RevokeUser(ctx context.Context, userID uuid.UUID, at time.Time) error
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
		INSERT INTO refresh_tokens (id, user_id, family_id, token_hash, user_agent, expires_at,family_expires_at,security_version,mfa)
		SELECT $1, $2, $3, $4, $5, $6,$7,$8,$9 WHERE $7>clock_timestamp()
		RETURNING created_at`
	err := s.db.QueryRowContext(ctx, query,
		t.ID, t.UserID, t.FamilyID, t.TokenHash, t.UserAgent, t.ExpiresAt, t.FamilyExpiresAt, t.SecurityVersion, t.MFA,
	).Scan(&t.CreatedAt)
	if err != nil {
		return fmt.Errorf("create refresh token: %w", err)
	}
	return nil
}

func (s *PostgresTokenStore) ByHashForUpdate(ctx context.Context, hash []byte) (RefreshToken, error) {
	// Nonlocking identity hint, then the SAME owner lock for every family token.
	// Read the presented token in a new statement after waiting for that lock.
	var owner uuid.UUID
	err := s.db.QueryRowContext(ctx, `SELECT user_id FROM refresh_tokens WHERE token_hash=$1`, hash).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return RefreshToken{}, apperr.NotFound("refresh token not found")
	}
	if err != nil {
		return RefreshToken{}, err
	}
	if err := s.lockOwner(ctx, owner); err != nil {
		return RefreshToken{}, err
	}
	const query = `
		SELECT id, user_id, family_id, token_hash, user_agent, expires_at, revoked_at, created_at,family_expires_at,security_version,mfa
		FROM refresh_tokens
		WHERE token_hash = $1
		FOR UPDATE`

	var (
		t       RefreshToken
		revoked sql.NullTime
	)
	err = s.db.QueryRowContext(ctx, query, hash).Scan(
		&t.ID, &t.UserID, &t.FamilyID, &t.TokenHash, &t.UserAgent,
		&t.ExpiresAt, &revoked, &t.CreatedAt, &t.FamilyExpiresAt, &t.SecurityVersion, &t.MFA,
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
	if db, ok := s.db.(*sql.DB); ok {
		return database.NewTransactor(db).WithTx(ctx, func(ctx context.Context, q database.Querier) error {
			if _, err := q.ExecContext(ctx, `SET TRANSACTION ISOLATION LEVEL READ COMMITTED`); err != nil {
				return err
			}
			return s.WithTx(q).RevokeFamily(ctx, familyID, at)
		})
	}
	var owner uuid.UUID
	err := s.db.QueryRowContext(ctx, `SELECT user_id FROM refresh_tokens WHERE family_id=$1 LIMIT 1`, familyID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.lockOwner(ctx, owner); err != nil {
		return err
	}
	_, err = s.RevokeFamilyForUser(ctx, owner, familyID, at)
	return err
}

// RevokeFamilyForUser updates the family's unrevoked rows after the caller
// locks its owner. The affected row count lets administrative callers report a missing family.
func (s *PostgresTokenStore) RevokeFamilyForUser(ctx context.Context, owner, familyID uuid.UUID, at time.Time) (int64, error) {
	const query = `UPDATE refresh_tokens SET revoked_at=$3 WHERE user_id=$1 AND family_id=$2 AND revoked_at IS NULL`
	result, err := s.db.ExecContext(ctx, query, owner, familyID, at)
	if err != nil {
		return 0, fmt.Errorf("revoke refresh token family: %w", err)
	}
	return result.RowsAffected()
}

func (s *PostgresTokenStore) lockOwner(ctx context.Context, id uuid.UUID) error {
	return s.db.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 FOR UPDATE`, id).Scan(&id)
}
func (s *PostgresTokenStore) RevokeUser(ctx context.Context, id uuid.UUID, at time.Time) error {
	if err := s.lockOwner(ctx, id); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE refresh_tokens SET revoked_at=$2 WHERE user_id=$1 AND revoked_at IS NULL`, id, at)
	return err
}

func (s *PostgresTokenStore) DeleteExpired(ctx context.Context, before time.Time) (int64, error) {
	// Keep EVERY used hash until the absolute family deadline, even when its
	// own expires_at is past. A live descendant must remain revocable by reuse.
	// Keep the caller cutoff sargable; the separate DB-clock predicate still
	// prevents an ahead-of-time caller from deleting a live family.
	const query = `DELETE FROM refresh_tokens WHERE id=ANY(ARRAY(SELECT id FROM refresh_tokens WHERE family_expires_at<$1 AND family_expires_at<clock_timestamp() LIMIT 1000 FOR UPDATE SKIP LOCKED))`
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
