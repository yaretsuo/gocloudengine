package maintenance

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/database"
)

// FileRef is the minimum metadata needed to hard-delete a file: the object key
// lives on disk, the row lives in Postgres.
type FileRef struct {
	ID         uuid.UUID
	StorageKey string
}

// Store is the maintenance SQL used by the janitor. Keeping these queries in a
// dedicated package avoids leaking retention concerns into the domain services.
type Store interface {
	WithTx(q database.Querier) Store

	// ExpiredFiles locks a batch of trashed files with SKIP LOCKED so several
	// janitor instances can run safely.
	ExpiredFiles(ctx context.Context, cutoff time.Time, limit int) ([]FileRef, error)
	DeleteFile(ctx context.Context, id uuid.UUID) error
	// DeleteEmptyFolders removes expired leaf folders. Callers repeat until it
	// returns fewer than limit rows (bottom-up deletion).
	DeleteEmptyFolders(ctx context.Context, cutoff time.Time, limit int) (int64, error)
	DeleteExpiredShares(ctx context.Context, before time.Time) (int64, error)
}

type PostgresStore struct {
	db database.Querier
}

func NewPostgresStore(db database.Querier) *PostgresStore {
	return &PostgresStore{db: db}
}

func (s *PostgresStore) WithTx(q database.Querier) Store {
	return &PostgresStore{db: q}
}

func (s *PostgresStore) ExpiredFiles(ctx context.Context, cutoff time.Time, limit int) ([]FileRef, error) {
	const query = `
		SELECT id, storage_key
		FROM files
		WHERE deleted_at IS NOT NULL AND deleted_at < $1
		ORDER BY deleted_at
		LIMIT $2
		FOR UPDATE SKIP LOCKED`

	rows, err := s.db.QueryContext(ctx, query, cutoff, limit)
	if err != nil {
		return nil, fmt.Errorf("select expired files: %w", err)
	}
	defer rows.Close()

	files := make([]FileRef, 0, limit)
	for rows.Next() {
		var f FileRef
		if err := rows.Scan(&f.ID, &f.StorageKey); err != nil {
			return nil, fmt.Errorf("scan expired file: %w", err)
		}
		files = append(files, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("select expired files: %w", err)
	}
	return files, nil
}

func (s *PostgresStore) DeleteFile(ctx context.Context, id uuid.UUID) error {
	const query = `DELETE FROM files WHERE id = $1`
	res, err := s.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("delete file row: %w", err)
	}
	if _, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("count deleted file rows: %w", err)
	}
	return nil
}

func (s *PostgresStore) DeleteEmptyFolders(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	const query = `
		WITH victims AS (
			SELECT f.id
			FROM folders f
			WHERE f.deleted_at IS NOT NULL
			  AND f.deleted_at < $1
			  AND NOT EXISTS (SELECT 1 FROM folders child WHERE child.parent_id = f.id)
			ORDER BY f.deleted_at
			LIMIT $2
		)
		DELETE FROM folders f
		USING victims v
		WHERE f.id = v.id`

	res, err := s.db.ExecContext(ctx, query, cutoff, limit)
	if err != nil {
		return 0, fmt.Errorf("delete empty folders: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count deleted folders: %w", err)
	}
	return n, nil
}

func (s *PostgresStore) DeleteExpiredShares(ctx context.Context, before time.Time) (int64, error) {
	const query = `DELETE FROM shares WHERE expires_at < $1`
	res, err := s.db.ExecContext(ctx, query, before)
	if err != nil {
		return 0, fmt.Errorf("delete expired shares: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count deleted shares: %w", err)
	}
	return n, nil
}
