package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/google/uuid"
)

func (s *PostgresStore) FileScanEnd(ctx context.Context) (*uuid.UUID, error) {
	var primary bool
	var id uuid.NullUUID
	err := s.db.QueryRowContext(ctx, `SELECT NOT pg_is_in_recovery(),(SELECT id FROM files ORDER BY id DESC LIMIT 1)`).Scan(&primary, &id)
	if err != nil {
		return nil, err
	}
	if !primary {
		return nil, fmt.Errorf("fsck requires primary PostgreSQL")
	}
	if !id.Valid {
		return nil, nil
	}
	return &id.UUID, nil
}
func (s *PostgresStore) FilesPage(ctx context.Context, after *uuid.UUID, end uuid.UUID, limit int) ([]FileRecord, error) {
	if limit < 1 || limit > MaxFsckBatch {
		return nil, fmt.Errorf("invalid fsck batch")
	}
	q := `SELECT id,storage_key,size,sha256,deleted_at FROM files WHERE id<=$1`
	args := []any{end}
	if after != nil {
		args = append(args, *after)
		q += ` AND id>$2`
	}
	args = append(args, limit)
	q += fmt.Sprintf(` ORDER BY id LIMIT $%d`, len(args))
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]FileRecord, 0, limit)
	for rows.Next() {
		rec, err := scanFileRecord(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, rec)
	}
	return result, rows.Err()
}
func (s *PostgresStore) CurrentFile(ctx context.Context, id uuid.UUID) (FileRecord, bool, error) {
	r, err := scanFileRecord(s.db.QueryRowContext(ctx, `SELECT id,storage_key,size,sha256,deleted_at FROM files WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}
func (s *PostgresStore) Referenced(ctx context.Context, keys []string) (map[string]bool, error) {
	if len(keys) > MaxFsckBatch {
		return nil, fmt.Errorf("invalid reference batch")
	}
	result := map[string]bool{}
	if len(keys) == 0 {
		return result, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT storage_key FROM files WHERE storage_key=ANY($1::text[]) UNION SELECT storage_key FROM upload_operations WHERE storage_key=ANY($1::text[])`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		result[key] = true
	}
	return result, rows.Err()
}

type recordScanner interface{ Scan(...any) error }

func scanFileRecord(row recordScanner) (FileRecord, error) {
	var rec FileRecord
	var deleted sql.NullTime
	err := row.Scan(&rec.ID, &rec.StorageKey, &rec.Size, &rec.SHA256, &deleted)
	if deleted.Valid {
		rec.DeletedAt = &deleted.Time
	}
	return rec, err
}
