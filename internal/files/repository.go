package files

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

// Repository is declared by the consumer (the files service). Every method
// that touches an owner-scoped resource takes ownerID and filters in SQL.
type Repository interface {
	WithTx(q database.Querier) Repository

	CreateFile(ctx context.Context, f File) (File, error)
	FileByID(ctx context.Context, ownerID, id uuid.UUID) (File, error)
	ListFiles(ctx context.Context, ownerID uuid.UUID, folderID *uuid.UUID, after *Cursor, limit int) ([]File, error)
	RenameFile(ctx context.Context, ownerID, id uuid.UUID, name string) (File, error)
	MoveFile(ctx context.Context, ownerID, id uuid.UUID, folderID *uuid.UUID) (File, error)
	SoftDeleteFile(ctx context.Context, ownerID, id uuid.UUID, at time.Time) (File, error)

	QuotaUsage(ctx context.Context, ownerID uuid.UUID) (quota, used int64, err error)
	LockUserQuota(ctx context.Context, ownerID uuid.UUID) (int64, error)
	UsedBytes(ctx context.Context, ownerID uuid.UUID) (int64, error)
	FolderOwned(ctx context.Context, ownerID, folderID uuid.UUID) (bool, error)
}

const fileColumns = `id, owner_id, folder_id, name, size, mime, sha256, storage_key, created_at, deleted_at`

type PostgresRepository struct {
	db database.Querier
}

func NewPostgresRepository(db database.Querier) *PostgresRepository {
	return &PostgresRepository{db: db}
}

func (r *PostgresRepository) WithTx(q database.Querier) Repository {
	return &PostgresRepository{db: q}
}

func (r *PostgresRepository) CreateFile(ctx context.Context, f File) (File, error) {
	query := `INSERT INTO files (owner_id, folder_id, name, size, mime, sha256, storage_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING ` + fileColumns
	return scanFile(r.db.QueryRowContext(ctx, query,
		f.OwnerID, nullUUID(f.FolderID), f.Name, f.Size, f.MIME, f.SHA256, f.StorageKey,
	))
}

func (r *PostgresRepository) FileByID(ctx context.Context, ownerID, id uuid.UUID) (File, error) {
	query := `SELECT ` + fileColumns + ` FROM files
		WHERE owner_id = $1 AND id = $2 AND deleted_at IS NULL`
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
	query := `UPDATE files SET name = $3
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
	query := `UPDATE files SET deleted_at = $3
		WHERE owner_id = $1 AND id = $2 AND deleted_at IS NULL
		RETURNING ` + fileColumns
	return scanFile(r.db.QueryRowContext(ctx, query, ownerID, id, at))
}

func (r *PostgresRepository) QuotaUsage(ctx context.Context, ownerID uuid.UUID) (int64, int64, error) {
	const query = `
		SELECT u.quota_bytes, COALESCE(SUM(f.size) FILTER (WHERE f.deleted_at IS NULL), 0)
		FROM users u
		LEFT JOIN files f ON f.owner_id = u.id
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
	const query = `
		SELECT COALESCE(SUM(size), 0)
		FROM files
		WHERE owner_id = $1 AND deleted_at IS NULL`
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
		&f.SHA256, &f.StorageKey, &f.CreatedAt, &deletedAt,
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

func nullUUID(id *uuid.UUID) uuid.NullUUID {
	if id == nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: *id, Valid: true}
}
