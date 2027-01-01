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
	"github.com/yaretsuo/gocloudengine/internal/resource"
)

// Repository is declared by the consumer (the shares service). Owner scoping for
// shares always goes through the parent file row: shares have no owner_id.
type Repository interface {
	WithTx(q database.Querier) Repository

	Create(ctx context.Context, s Share) (Share, error)
	ListActive(context.Context, uuid.UUID, time.Time, *uuid.UUID, int) ([]ActiveShare, error)
	ByTokenHash(ctx context.Context, hash []byte, now time.Time) (Target, error)
	DeleteForOwner(ctx context.Context, ownerID, id uuid.UUID) (bool, error)
	DeleteExpired(ctx context.Context, before time.Time) (int64, error)
}

const (
	shareColumns   = `s.id, s.file_id, s.expires_at, s.created_at`
	shareReturning = `id, file_id, expires_at, created_at`
)

type PostgresRepository struct {
	db        database.Querier
	maxShares int64
}

func (r *PostgresRepository) WithCountLimit(n int64) *PostgresRepository {
	clone := *r
	clone.maxShares = n
	return &clone
}

func NewPostgresRepository(db database.Querier) *PostgresRepository {
	return &PostgresRepository{db: db}
}

func (r *PostgresRepository) WithTx(q database.Querier) Repository {
	return &PostgresRepository{db: q, maxShares: r.maxShares}
}

func rollbackShareTransaction(tx *sql.Tx, resultErr *error) {
	// A committed transaction (or one canceled by database/sql) is already
	// finished. Other rollback errors must accompany the operation error.
	// A rollback result never resolves an unknown COMMIT outcome.
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		*resultErr = errors.Join(*resultErr, fmt.Errorf("rollback share transaction: %w", err))
	}
}

// Create records a share while serializing admission against owner mutations.
func (r *PostgresRepository) Create(ctx context.Context, s Share) (result Share, resultErr error) {
	if db, ok := r.db.(*sql.DB); ok {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			return Share{}, err
		}
		defer rollbackShareTransaction(tx, &resultErr)
		bound := &PostgresRepository{db: tx, maxShares: r.maxShares}
		created, err := bound.Create(ctx, s)
		if err != nil {
			return Share{}, err
		}
		if err := tx.Commit(); err != nil {
			return Share{}, err
		}
		return created, nil
	}
	var owner uuid.UUID
	err := r.db.QueryRowContext(ctx, `SELECT owner_id FROM files WHERE id=$1 AND deleted_at IS NULL`, s.FileID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return Share{}, apperr.NotFound("file not found")
	}
	if err != nil {
		return Share{}, err
	}
	// Same owner-first serialization as file/folder mutations and uploads.
	if err := r.db.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 AND deletion_started_at IS NULL FOR UPDATE`, owner).Scan(&owner); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Share{}, apperr.NotFound("file not found")
		}
		return Share{}, err
	}
	var live bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM files WHERE id=$1 AND owner_id=$2 AND deleted_at IS NULL AND (content_generation=$3 OR $3=0))`, s.FileID, owner, s.Generation).Scan(&live); err != nil {
		return Share{}, err
	}
	if !live {
		return Share{}, apperr.NotFound("file not found")
	}
	if r.maxShares > 0 {
		var n int64
		if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM shares s JOIN files f ON f.id=s.file_id WHERE f.owner_id=$1`, owner).Scan(&n); err != nil {
			return Share{}, err
		}
		if n >= r.maxShares {
			return Share{}, resource.Denied("shares")
		}
	}
	const query = `
		INSERT INTO shares (id, file_id, token_hash, expires_at)
		VALUES ($1, $2, $3, $4)
		RETURNING ` + shareReturning

	var created Share
	err = r.db.QueryRowContext(ctx, query, s.ID, s.FileID, s.TokenHash, s.ExpiresAt).Scan(
		&created.ID, &created.FileID, &created.ExpiresAt, &created.CreatedAt,
	)
	if err != nil {
		return Share{}, fmt.Errorf("create share: %w", err)
	}
	created.TokenHash = s.TokenHash
	return created, nil
}

// ByTokenHash resolves an active link to a live file of an unblocked owner.
func (r *PostgresRepository) ByTokenHash(ctx context.Context, hash []byte, now time.Time) (Target, error) {
	const query = `
		SELECT ` + shareColumns + `, f.owner_id,f.content_generation
		FROM shares s
		JOIN files f ON f.id = s.file_id
		JOIN users u ON u.id = f.owner_id
		WHERE s.token_hash = $1
		  AND s.expires_at > $2
		  AND f.deleted_at IS NULL
		  AND u.blocked_at IS NULL`

	var t Target
	err := r.db.QueryRowContext(ctx, query, hash, now).Scan(
		&t.Share.ID, &t.Share.FileID, &t.Share.ExpiresAt, &t.Share.CreatedAt, &t.OwnerID, &t.Share.Generation,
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
func (r *PostgresRepository) DeleteForOwner(ctx context.Context, ownerID, id uuid.UUID) (removed bool, resultErr error) {
	if db, ok := r.db.(*sql.DB); ok {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			return false, err
		}
		defer rollbackShareTransaction(tx, &resultErr)
		removed, err := (&PostgresRepository{db: tx, maxShares: r.maxShares}).DeleteForOwner(ctx, ownerID, id)
		if err != nil {
			return false, err
		}
		return removed, tx.Commit()
	}
	if err := r.db.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 AND deletion_started_at IS NULL FOR UPDATE`, ownerID).Scan(&ownerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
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
