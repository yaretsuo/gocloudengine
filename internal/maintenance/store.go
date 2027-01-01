package maintenance

import (
	"context"
	"database/sql"
	"errors"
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
	OwnerID    uuid.UUID
	DeletedAt  time.Time
}

// FileRecord is the metadata compared against the storage backend by fsck.
type FileRecord struct {
	ID         uuid.UUID
	StorageKey string
	Size       int64
	SHA256     []byte
	DeletedAt  *time.Time
}

// Store is the maintenance SQL used by the janitor. Keeping these queries in a
// dedicated package avoids leaking retention concerns into the domain services.
type Store interface {
	HistoryKeys(context.Context, FileRef) ([]string, error)
	DueVersions(context.Context) ([]FileRef, error)
	ClaimVersion(context.Context, FileRef) (bool, error)
	LockedVersion(context.Context, FileRef) (string, error)
	DeleteVersion(context.Context, uuid.UUID, uuid.UUID) error
	WithTx(q database.Querier) Store

	ExpiredFiles(context.Context, time.Time, *VictimCursor, int) ([]FileRef, error)
	ExpiredFolders(context.Context, time.Time, *VictimCursor, int) ([]FileRef, error)
	LockOwner(context.Context, uuid.UUID) error
	ClaimExpiredFile(context.Context, FileRef, time.Time) (bool, error)
	LockedExpiredFile(context.Context, FileRef, time.Time) (string, bool, error)
	DeleteFile(context.Context, uuid.UUID) error
	DeleteEmptyFolder(context.Context, FileRef, time.Time) (bool, error)
	DeleteExpiredShares(ctx context.Context, before time.Time) (int64, error)
	OldestTrash(context.Context, time.Time) (*time.Time, error)
	EarlyPurgePending(context.Context, time.Time) (bool, error)
}

type PostgresStore struct {
	legacy bool
	db     database.Querier
}

func NewPostgresStore(db database.Querier) *PostgresStore {
	return &PostgresStore{db: db}
}

func (s *PostgresStore) WithTx(q database.Querier) Store {
	return &PostgresStore{db: q}
}

type VictimCursor struct {
	DeletedAt time.Time
	ID        uuid.UUID
}

func (s *PostgresStore) ExpiredFiles(ctx context.Context, cutoff time.Time, after *VictimCursor, limit int) ([]FileRef, error) {
	return s.expired(ctx, cutoff, after, limit, false)
}
func (s *PostgresStore) ExpiredFolders(ctx context.Context, cutoff time.Time, after *VictimCursor, limit int) ([]FileRef, error) {
	return s.expired(ctx, cutoff, after, limit, true)
}
func (s *PostgresStore) expired(ctx context.Context, cutoff time.Time, after *VictimCursor, limit int, folders bool) ([]FileRef, error) {
	if limit < 1 || limit > 1000 {
		return nil, fmt.Errorf("invalid maintenance batch")
	}
	table := "files"
	if folders {
		table = "folders"
	}
	filter := ""
	if folders {
		filter += ` AND NOT EXISTS(SELECT 1 FROM folders child WHERE child.parent_id=f.id) AND NOT EXISTS(SELECT 1 FROM files ref WHERE ref.folder_id=f.id)`
	}
	args := []any{cutoff}
	if after != nil {
		filter += ` AND (f.deleted_at,f.id)>($2,$3)`
		args = append(args, after.DeletedAt, after.ID)
	}
	args = append(args, limit)
	order := fmt.Sprintf(` ORDER BY deleted_at,id LIMIT $%d`, len(args))
	from := `SELECT f.id,f.owner_id,f.deleted_at FROM ` + table + ` f WHERE f.deleted_at IS NOT NULL AND `
	// Each disjoint branch uses its own partial index and returns at most limit rows.
	q := `(` + from + `f.deleted_at<$1` + filter + order + `)
	    UNION ALL
	    (` + from + `f.deleted_at>=$1 AND f.purge_started` + filter + order + `)` + order
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]FileRef, 0, limit)
	for rows.Next() {
		var f FileRef
		if err := rows.Scan(&f.ID, &f.OwnerID, &f.DeletedAt); err != nil {
			return nil, err
		}
		result = append(result, f)
	}
	return result, rows.Err()
}
func (s *PostgresStore) LockOwner(ctx context.Context, id uuid.UUID) error {
	return s.db.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 FOR UPDATE NOWAIT`, id).Scan(&id)
}

// ClaimExpiredFile commits the restoration fence before the caller starts
// durable unlink. It must run under the same owner lock as the purge.
func (s *PostgresStore) ClaimExpiredFile(ctx context.Context, f FileRef, cutoff time.Time) (bool, error) {
	const query = `
	WITH victim AS MATERIALIZED (
	    SELECT id,trash_root_id,purge_started FROM files
	    WHERE id=$1 AND owner_id=$2 AND deleted_at=$3 AND (deleted_at<$4 OR purge_started)
	    FOR UPDATE
	), standalone AS (
	    UPDATE files SET purge_started=true
	    WHERE id IN (SELECT id FROM victim WHERE trash_root_id IS NULL AND NOT purge_started)
	), tree AS (
	    UPDATE folders SET purge_started=true
	    WHERE id IN (SELECT trash_root_id FROM victim) AND owner_id=$2
	      AND deleted_at=$3 AND deleted_at<$4 AND NOT purge_started
	)
	SELECT EXISTS(SELECT 1 FROM victim)`
	var claimed bool
	err := s.db.QueryRowContext(ctx, query, f.ID, f.OwnerID, f.DeletedAt, cutoff).Scan(&claimed)
	return claimed, err
}

func (s *PostgresStore) LockedExpiredFile(ctx context.Context, f FileRef, cutoff time.Time) (string, bool, error) {
	var key string
	err := s.db.QueryRowContext(ctx, `SELECT storage_key FROM files f WHERE id=$1 AND owner_id=$2 AND deleted_at=$3
	AND (f.purge_started OR (f.deleted_at<$4 AND EXISTS (SELECT 1 FROM folders root WHERE root.id=f.trash_root_id
	  AND root.owner_id=f.owner_id AND root.deleted_at=f.deleted_at AND root.purge_started)))
	FOR UPDATE`, f.ID, f.OwnerID, f.DeletedAt, cutoff).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return key, err == nil, err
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

func (s *PostgresStore) DeleteEmptyFolder(ctx context.Context, f FileRef, cutoff time.Time) (bool, error) {
	const query = `
	WITH victim AS (
	    DELETE FROM folders f WHERE f.id=$1 AND f.owner_id=$2 AND f.deleted_at=$3 AND (f.deleted_at<$4 OR f.purge_started)
	      AND NOT EXISTS(SELECT 1 FROM folders child WHERE child.parent_id=f.id)
	      AND NOT EXISTS(SELECT 1 FROM files ref WHERE ref.folder_id=f.id)
	    RETURNING trash_root_id
	), tree AS (
	    UPDATE folders SET purge_started=true
	    WHERE id IN (SELECT trash_root_id FROM victim) AND id<>$1 AND owner_id=$2
	      AND deleted_at=$3 AND deleted_at<$4 AND NOT purge_started
	)
	SELECT EXISTS(SELECT 1 FROM victim)`
	var removed bool
	err := s.db.QueryRowContext(ctx, query, f.ID, f.OwnerID, f.DeletedAt, cutoff).Scan(&removed)
	return removed, err
}

func (s *PostgresStore) DeleteExpiredShares(ctx context.Context, before time.Time) (int64, error) {
	const query = `DELETE FROM shares WHERE id=ANY(ARRAY(SELECT id FROM shares WHERE expires_at<$1 LIMIT 1000 FOR UPDATE SKIP LOCKED))`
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

func (s *PostgresStore) OldestTrash(ctx context.Context, cutoff time.Time) (*time.Time, error) {
	var oldest sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT LEAST((SELECT min(deleted_at) FROM files WHERE deleted_at<$1),(SELECT min(deleted_at) FROM folders WHERE deleted_at<$1))`, cutoff).Scan(&oldest)
	if !oldest.Valid {
		return nil, err
	}
	return &oldest.Time, err
}

// EarlyPurgePending uses the queue indexes to check for work due before retention ends.
func (s *PostgresStore) EarlyPurgePending(ctx context.Context, cutoff time.Time) (bool, error) {
	var pending bool
	err := s.db.QueryRowContext(ctx, `SELECT
	    EXISTS(SELECT 1 FROM file_versions WHERE archived_at IS NOT NULL AND cleanup_next_at<=now()) OR
        EXISTS(SELECT 1 FROM files WHERE deleted_at>=$1 AND purge_started) OR
	    EXISTS(SELECT 1 FROM folders WHERE deleted_at>=$1 AND purge_started)`, cutoff).Scan(&pending)
	return pending, err
}
