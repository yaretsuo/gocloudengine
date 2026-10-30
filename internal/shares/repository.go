package shares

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

// Repository is declared by the consumer (the shares service). Owner scoping for
// shares always goes through the parent file row: shares have no owner_id.
type Repository interface {
	WithTx(q database.Querier) Repository

	Create(ctx context.Context, s Share) (Share, error)
	ByTokenHash(ctx context.Context, hash []byte, now time.Time) (Target, error)
	DeleteForOwner(ctx context.Context, ownerID, id uuid.UUID) (bool, error)
	DeleteExpired(ctx context.Context, before time.Time) (int64, error)
}

const (
	shareColumns   = `s.id, s.file_id, s.expires_at, s.created_at`
	shareReturning = `id, file_id, expires_at, created_at`
)

type PostgresRepository struct {
	db database.Querier
}

func NewPostgresRepository(db database.Querier) *PostgresRepository {
	return &PostgresRepository{db: db}
}

func (r *PostgresRepository) WithTx(q database.Querier) Repository {
	return &PostgresRepository{db: q}
}

func (r *PostgresRepository) Create(ctx context.Context, s Share) (Share, error) {
	const query = `
		INSERT INTO shares (id, file_id, token_hash, expires_at)
		VALUES ($1, $2, $3, $4)
		RETURNING ` + shareReturning

	var created Share
	err := r.db.QueryRowContext(ctx, query, s.ID, s.FileID, s.TokenHash, s.ExpiresAt).Scan(
		&created.ID, &created.FileID, &created.ExpiresAt, &created.CreatedAt,
	)
	if err != nil {
		return Share{}, fmt.Errorf("create share: %w", err)
	}
	created.TokenHash = s.TokenHash
	return created, nil
}

// ByTokenHash resolves an active link. Expired links, links to soft-deleted
// files and unknown tokens are indistinguishable to the caller (404).
func (r *PostgresRepository) ByTokenHash(ctx context.Context, hash []byte, now time.Time) (Target, error) {
	const query = `
		SELECT ` + shareColumns + `, f.owner_id
		FROM shares s
		JOIN files f ON f.id = s.file_id
		WHERE s.token_hash = $1
		  AND s.expires_at > $2
		  AND f.deleted_at IS NULL`

	var t Target
	err := r.db.QueryRowContext(ctx, query, hash, now).Scan(
		&t.Share.ID, &t.Share.FileID, &t.Share.ExpiresAt, &t.Share.CreatedAt, &t.OwnerID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Target{}, apperr.NotFound("share not found")
	}
	if err != nil {
		return Target{}, fmt.Errorf("resolve share token: %w", err)
	}
	t.Share.TokenHash = hash
	return t, nil
}

// DeleteForOwner revokes a share. Revocation remains possible after the file was
// soft-deleted so the owner can always kill their links.
func (r *PostgresRepository) DeleteForOwner(ctx context.Context, ownerID, id uuid.UUID) (bool, error) {
	const query = `
		DELETE FROM shares s
		USING files f
		WHERE s.id = $1
		  AND f.id = s.file_id
		  AND f.owner_id = $2`

	res, err := r.db.ExecContext(ctx, query, id, ownerID)
	if err != nil {
		return false, fmt.Errorf("delete share: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("count deleted shares: %w", err)
	}
	return n > 0, nil
}

func (r *PostgresRepository) DeleteExpired(ctx context.Context, before time.Time) (int64, error) {
	const query = `DELETE FROM shares WHERE expires_at < $1`
	res, err := r.db.ExecContext(ctx, query, before)
	if err != nil {
		return 0, fmt.Errorf("delete expired shares: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count deleted shares: %w", err)
	}
	return n, nil
}
