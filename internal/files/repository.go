package files

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/resource"
)

// Repository is declared by the consumer (the files service). Every method
// that touches an owner-scoped resource takes ownerID and filters in SQL.
type Repository interface {
	VersionByID(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) (File, error)
	Versions(context.Context, uuid.UUID, uuid.UUID, *uuid.UUID, int) ([]Version, error)
	ChangeVersion(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, VersionAction, bool) error
	WithTx(q database.Querier) Repository
	Search(context.Context, uuid.UUID, searchFilters, *searchPosition, int) ([]SearchResult, error)
	ListStarred(context.Context, uuid.UUID, objectCursor, int) ([]StarredItem, error)
	SetStarred(context.Context, uuid.UUID, []StarTarget, bool) error
	ListTrash(context.Context, uuid.UUID, objectCursor, int) ([]TrashItem, error)
	TrashRecord(context.Context, uuid.UUID, uuid.UUID, string) (TrashRecord, error)
	RestoreTrash(ctx context.Context, owner, id uuid.UUID, kind string, dest, root *uuid.UUID) error
	QueueTrashPurge(context.Context, uuid.UUID, []TrashTarget) (int64, error)
	TrashPurgePending(context.Context, uuid.UUID) (bool, error)

	CreateFile(ctx context.Context, f File) (File, error)
	FileByID(ctx context.Context, ownerID, id uuid.UUID) (File, error)
	FileNameTaken(ctx context.Context, owner uuid.UUID, folder *uuid.UUID, name string, except uuid.UUID) (bool, error)
	ListFiles(ctx context.Context, ownerID uuid.UUID, folderID *uuid.UUID, after *Cursor, limit int) ([]File, error)
	RenameFile(ctx context.Context, ownerID, id uuid.UUID, name string) (File, error)
	MoveFile(ctx context.Context, ownerID, id uuid.UUID, folderID *uuid.UUID) (File, error)
	SoftDeleteFile(ctx context.Context, ownerID, id uuid.UUID, at time.Time) (File, error)

	CreateFolder(ctx context.Context, f Folder) (Folder, error)
	FolderByID(ctx context.Context, ownerID, id uuid.UUID) (Folder, error)
	FolderPath(ctx context.Context, ownerID, id uuid.UUID) ([]FolderCrumb, error)
	ListFolders(ctx context.Context, ownerID uuid.UUID, parentID *uuid.UUID, after *FolderCursor, limit int) ([]Folder, error)
	RenameFolder(ctx context.Context, ownerID, id uuid.UUID, name string) (Folder, error)
	MoveFolder(ctx context.Context, ownerID, id uuid.UUID, parentID *uuid.UUID) (Folder, error)
	IsFolderDescendant(ctx context.Context, ownerID, ancestorID, candidateID uuid.UUID) (bool, error)
	SoftDeleteFolderTree(ctx context.Context, ownerID, id uuid.UUID, at time.Time) (folders, files int64, err error)

	QuotaUsage(ctx context.Context, ownerID uuid.UUID) (quota, used int64, err error)
	// LockOwner serializes tree mutations. Acquire it before checking or
	// changing folders or file membership; LockUserQuota locks the same row.
	LockOwner(ctx context.Context, ownerID uuid.UUID) error
	LockUserQuota(ctx context.Context, ownerID uuid.UUID) (int64, error)
	UsedBytes(ctx context.Context, ownerID uuid.UUID) (int64, error)
	FolderOwned(ctx context.Context, ownerID, folderID uuid.UUID) (bool, error)
}

const (
	fileColumns   = `id, owner_id, folder_id, name, size, mime, sha256, storage_key, created_at, deleted_at, starred_at IS NOT NULL,current_version_id,content_generation`
	folderColumns = `id, owner_id, parent_id, name, created_at, deleted_at, lower(name), starred_at IS NOT NULL`
)

type PostgresRepository struct {
	db         database.Querier
	maxFolders int64
}

func (r *PostgresRepository) WithFolderLimit(n int64) *PostgresRepository {
	clone := *r
	clone.maxFolders = n
	return &clone
}

func NewPostgresRepository(db database.Querier) *PostgresRepository {
	return &PostgresRepository{db: db}
}

func (r *PostgresRepository) WithTx(q database.Querier) Repository {
	return &PostgresRepository{db: q, maxFolders: r.maxFolders}
}

func (r *PostgresRepository) CreateFile(ctx context.Context, f File) (File, error) {
	query := `INSERT INTO files (owner_id, folder_id, name, size, mime, sha256, storage_key)
		SELECT $1, $2, $3, $4, $5, $6, $7 FROM users WHERE id=$1 AND deletion_started_at IS NULL FOR UPDATE
		RETURNING ` + fileColumns
	return scanFile(r.db.QueryRowContext(ctx, query,
		f.OwnerID, nullUUID(f.FolderID), f.Name, f.Size, f.MIME, f.SHA256, f.StorageKey,
	))
}

func (r *PostgresRepository) FileByID(ctx context.Context, ownerID, id uuid.UUID) (File, error) {
	query := `SELECT ` + fileColumns + ` FROM files
		WHERE owner_id = $1 AND id = $2 AND deleted_at IS NULL
        AND EXISTS (SELECT 1 FROM users WHERE id=$1 AND deletion_started_at IS NULL)`
	return scanFile(r.db.QueryRowContext(ctx, query, ownerID, id))
}

func (r *PostgresRepository) ListFiles(ctx context.Context, ownerID uuid.UUID, folderID *uuid.UUID, after *Cursor, limit int) ([]File, error) {
	query := `SELECT ` + fileColumns + ` FROM files
		WHERE owner_id = $1
		  AND deleted_at IS NULL
		  AND folder_id IS NOT DISTINCT FROM $2
		  AND ($3::timestamptz IS NULL OR (created_at, id) < ($3::timestamptz, $4::uuid))
		ORDER BY created_at DESC, id DESC
		LIMIT $5`

	var (
		afterTS any
		afterID uuid.NullUUID
	)
	if after != nil {
		afterTS = after.CreatedAt
		afterID = uuid.NullUUID{UUID: after.ID, Valid: true}
	}

	rows, err := r.db.QueryContext(ctx, query, ownerID, nullUUID(folderID), afterTS, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list files: %w", err)
	}
	defer rows.Close()

	files := make([]File, 0, limit)
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list files: %w", err)
	}
	return files, nil
}

func (r *PostgresRepository) RenameFile(ctx context.Context, ownerID, id uuid.UUID, name string) (File, error) {
	query := `UPDATE files SET name = $3, modified_at = CASE WHEN name <> $3 THEN statement_timestamp() ELSE modified_at END
		WHERE owner_id = $1 AND id = $2 AND deleted_at IS NULL
		RETURNING ` + fileColumns
	return scanFile(r.db.QueryRowContext(ctx, query, ownerID, id, name))
}

func (r *PostgresRepository) MoveFile(ctx context.Context, ownerID, id uuid.UUID, folderID *uuid.UUID) (File, error) {
	query := `UPDATE files SET folder_id = $3
		WHERE owner_id = $1 AND id = $2 AND deleted_at IS NULL
		RETURNING ` + fileColumns
	return scanFile(r.db.QueryRowContext(ctx, query, ownerID, id, nullUUID(folderID)))
}

func (r *PostgresRepository) SoftDeleteFile(ctx context.Context, ownerID, id uuid.UUID, at time.Time) (File, error) {
	query := `WITH RECURSIVE object AS (
		SELECT name,folder_id AS parent_id FROM files WHERE owner_id=$1 AND id=$2 AND deleted_at IS NULL
	), ` + trashSnapshot + `
	UPDATE files SET deleted_at=$3,trash_path=(SELECT path FROM snapshot)
	WHERE owner_id=$1 AND id=$2 AND deleted_at IS NULL
	RETURNING ` + fileColumns
	return scanFile(r.db.QueryRowContext(ctx, query, ownerID, id, at))
}

func (r *PostgresRepository) QuotaUsage(ctx context.Context, ownerID uuid.UUID) (int64, int64, error) {
	// Trashed files keep consuming quota until the janitor removes their rows;
	// otherwise delete/upload cycles could grow disk usage without bound.
	const query = `
		SELECT u.quota_bytes, COALESCE(SUM(f.size), 0)
		FROM users u
		LEFT JOIN file_versions f ON f.owner_id = u.id
		WHERE u.id = $1
		GROUP BY u.id`

	var quota, used int64
	err := r.db.QueryRowContext(ctx, query, ownerID).Scan(&quota, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, apperr.NotFound("user not found")
	}
	if err != nil {
		return 0, 0, fmt.Errorf("load quota usage: %w", err)
	}
	return quota, used, nil
}

func (r *PostgresRepository) LockUserQuota(ctx context.Context, ownerID uuid.UUID) (int64, error) {
	const query = `SELECT quota_bytes FROM users WHERE id = $1 FOR UPDATE`
	var quota int64
	err := r.db.QueryRowContext(ctx, query, ownerID).Scan(&quota)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, apperr.NotFound("user not found")
	}
	if err != nil {
		return 0, fmt.Errorf("lock user quota: %w", err)
	}
	return quota, nil
}

func (r *PostgresRepository) UsedBytes(ctx context.Context, ownerID uuid.UUID) (int64, error) {
	// Count trashed files too: quota is returned only when the janitor
	// physically deletes the row and its object.
	const query = `
		SELECT COALESCE(SUM(size), 0)
		FROM file_versions
		WHERE owner_id = $1`
	var used int64
	if err := r.db.QueryRowContext(ctx, query, ownerID).Scan(&used); err != nil {
		return 0, fmt.Errorf("sum used bytes: %w", err)
	}
	return used, nil
}

func (r *PostgresRepository) FolderOwned(ctx context.Context, ownerID, folderID uuid.UUID) (bool, error) {
	const query = `
		SELECT EXISTS (
			SELECT 1 FROM folders
			WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL
		)`
	var owned bool
	if err := r.db.QueryRowContext(ctx, query, folderID, ownerID).Scan(&owned); err != nil {
		return false, fmt.Errorf("check folder ownership: %w", err)
	}
	return owned, nil
}

func (r *PostgresRepository) CreateFolder(ctx context.Context, f Folder) (Folder, error) {
	// Trash counts until retention physically removes the metadata; moves do
	// not add rows. Pool calls open a transaction; bound calls keep its owner lock.
	if db, ok := r.db.(*sql.DB); ok {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			return Folder{}, err
		}
		defer tx.Rollback()
		bound := &PostgresRepository{db: tx, maxFolders: r.maxFolders}
		created, err := bound.CreateFolder(ctx, f)
		if err != nil {
			return Folder{}, err
		}
		if err := tx.Commit(); err != nil {
			return Folder{}, err
		}
		return created, nil
	}
	if err := r.LockOwner(ctx, f.OwnerID); err != nil {
		return Folder{}, err
	}
	if r.maxFolders > 0 {
		var n int64
		if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM folders WHERE owner_id=$1`, f.OwnerID).Scan(&n); err != nil {
			return Folder{}, err
		}
		if n >= r.maxFolders {
			return Folder{}, resource.Denied("folders")
		}
	}
	query := `INSERT INTO folders (owner_id, parent_id, name)
		VALUES ($1, $2, $3)
		RETURNING ` + folderColumns
	folder, err := scanFolder(r.db.QueryRowContext(ctx, query, f.OwnerID, nullUUID(f.ParentID), f.Name))
	if err != nil {
		return Folder{}, mapFolderConflict(err)
	}
	return folder, nil
}

func (r *PostgresRepository) FolderByID(ctx context.Context, ownerID, id uuid.UUID) (Folder, error) {
	query := `SELECT ` + folderColumns + ` FROM folders
		WHERE owner_id = $1 AND id = $2 AND deleted_at IS NULL`
	return scanFolder(r.db.QueryRowContext(ctx, query, ownerID, id))
}

func (r *PostgresRepository) ListFolders(ctx context.Context, ownerID uuid.UUID, parentID *uuid.UUID, after *FolderCursor, limit int) ([]Folder, error) {
	// Match the existing partial unique index exactly. lower(name) is unique
	// within this owner/parent scope, so it is a deterministic key on its own.
	query := `SELECT ` + folderColumns + ` FROM folders
 WHERE owner_id=$1 AND deleted_at IS NULL
 AND COALESCE(parent_id,'00000000-0000-0000-0000-000000000000'::uuid)=$2`
	scope := uuid.Nil
	if parentID != nil {
		scope = *parentID
		query += ` AND parent_id=$2`
	} else {
		query += ` AND parent_id IS NULL`
	}
	args := []any{ownerID, scope}
	if after != nil {
		args = append(args, after.Name)
		query += ` AND lower(name)>$3`
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY lower(name) LIMIT $%d`, len(args))

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list folders: %w", err)
	}
	defer rows.Close()

	folders := make([]Folder, 0)
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list folders: %w", err)
	}
	return folders, nil
}

func (r *PostgresRepository) RenameFolder(ctx context.Context, ownerID, id uuid.UUID, name string) (Folder, error) {
	query := `UPDATE folders SET name = $3, modified_at = CASE WHEN name <> $3 THEN statement_timestamp() ELSE modified_at END
		WHERE owner_id = $1 AND id = $2 AND deleted_at IS NULL
		RETURNING ` + folderColumns
	folder, err := scanFolder(r.db.QueryRowContext(ctx, query, ownerID, id, name))
	if err != nil {
		return Folder{}, mapFolderConflict(err)
	}
	return folder, nil
}

func (r *PostgresRepository) MoveFolder(ctx context.Context, ownerID, id uuid.UUID, parentID *uuid.UUID) (Folder, error) {
	query := `UPDATE folders SET parent_id = $3
		WHERE owner_id = $1 AND id = $2 AND deleted_at IS NULL
		RETURNING ` + folderColumns
	folder, err := scanFolder(r.db.QueryRowContext(ctx, query, ownerID, id, nullUUID(parentID)))
	if err != nil {
		return Folder{}, mapFolderConflict(err)
	}
	return folder, nil
}

// IsFolderDescendant reports whether candidateID is ancestorID itself or lives
// anywhere below it. Used to reject moves that would create a cycle.
func (r *PostgresRepository) IsFolderDescendant(ctx context.Context, ownerID, ancestorID, candidateID uuid.UUID) (bool, error) {
	const query = `
		WITH RECURSIVE descendants AS (
			SELECT id FROM folders
			WHERE owner_id = $1 AND id = $2 AND deleted_at IS NULL
			UNION ALL
			SELECT f.id FROM folders f
			JOIN descendants d ON f.parent_id = d.id
			WHERE f.owner_id = $1 AND f.deleted_at IS NULL
		)
		SELECT EXISTS (SELECT 1 FROM descendants WHERE id = $3)`

	var found bool
	if err := r.db.QueryRowContext(ctx, query, ownerID, ancestorID, candidateID).Scan(&found); err != nil {
		return false, fmt.Errorf("check folder descendants: %w", err)
	}
	return found, nil
}

// SoftDeleteFolderTree marks the folder subtree and all its files as deleted.
// Objects stay on disk for the retention janitor.
func (r *PostgresRepository) SoftDeleteFolderTree(ctx context.Context, ownerID, id uuid.UUID, at time.Time) (int64, int64, error) {
	const query = `
		WITH RECURSIVE object AS (
			SELECT name,parent_id FROM folders WHERE owner_id=$1 AND id=$2 AND deleted_at IS NULL
		), ` + trashSnapshot + `,
		subtree AS (
			SELECT id FROM folders
			WHERE owner_id = $1 AND id = $2 AND deleted_at IS NULL
			UNION ALL
			SELECT f.id FROM folders f
			JOIN subtree s ON f.parent_id = s.id
			WHERE f.owner_id = $1 AND f.deleted_at IS NULL
		),
		deleted_files AS (
			UPDATE files SET deleted_at=$3,trash_root_id=$2
			WHERE owner_id = $1 AND deleted_at IS NULL
			  AND folder_id IN (SELECT id FROM subtree)
			RETURNING 1
		),
		deleted_folders AS (
			UPDATE folders SET deleted_at=$3,trash_root_id=$2,
			  trash_path=CASE WHEN id=$2 THEN (SELECT path FROM snapshot) END
			WHERE owner_id = $1 AND deleted_at IS NULL
			  AND id IN (SELECT id FROM subtree)
			RETURNING 1
		)
		SELECT (SELECT count(*) FROM deleted_folders), (SELECT count(*) FROM deleted_files)`

	var folders, files int64
	if err := r.db.QueryRowContext(ctx, query, ownerID, id, at).Scan(&folders, &files); err != nil {
		return 0, 0, fmt.Errorf("soft delete folder tree: %w", err)
	}
	return folders, files, nil
}

func (r *PostgresRepository) LockOwner(ctx context.Context, ownerID uuid.UUID) error {
	const query = `SELECT 1 FROM users WHERE id = $1 AND deletion_started_at IS NULL FOR UPDATE`
	var one int
	err := r.db.QueryRowContext(ctx, query, ownerID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return apperr.NotFound("user not found")
	}
	if err != nil {
		return fmt.Errorf("lock owner: %w", err)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanFile(row rowScanner) (File, error) {
	var (
		f         File
		folderID  uuid.NullUUID
		deletedAt sql.NullTime
	)
	err := row.Scan(
		&f.ID, &f.OwnerID, &folderID, &f.Name, &f.Size, &f.MIME,
		&f.SHA256, &f.StorageKey, &f.CreatedAt, &deletedAt, &f.Starred, &f.VersionID, &f.Generation,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return File{}, apperr.NotFound("file not found")
	}
	if err != nil {
		return File{}, fmt.Errorf("scan file: %w", err)
	}
	if folderID.Valid {
		id := folderID.UUID
		f.FolderID = &id
	}
	if deletedAt.Valid {
		t := deletedAt.Time
		f.DeletedAt = &t
	}
	return f, nil
}

func scanFolder(row rowScanner) (Folder, error) {
	var (
		f         Folder
		parentID  uuid.NullUUID
		deletedAt sql.NullTime
	)
	err := row.Scan(&f.ID, &f.OwnerID, &parentID, &f.Name, &f.CreatedAt, &deletedAt, &f.sortName, &f.Starred)
	if errors.Is(err, sql.ErrNoRows) {
		return Folder{}, apperr.NotFound("folder not found")
	}
	if err != nil {
		return Folder{}, fmt.Errorf("scan folder: %w", err)
	}
	if parentID.Valid {
		id := parentID.UUID
		f.ParentID = &id
	}
	if deletedAt.Valid {
		t := deletedAt.Time
		f.DeletedAt = &t
	}
	return f, nil
}

func mapFolderConflict(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return apperr.Conflict("folder with this name already exists")
	}
	return err
}

func nullUUID(id *uuid.UUID) uuid.NullUUID {
	if id == nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: *id, Valid: true}
}
