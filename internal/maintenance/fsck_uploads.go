package maintenance

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

// UploadStageReport summarizes verified prefixes and bounded error samples.
type UploadStageReport struct {
	Checked, Busy, Problems int
	ProblemIDs              []uuid.UUID
}

type stageRecord struct {
	identity              storage.UploadIdentity
	size, confirmed, part int64
	prefix                []byte
}

// CheckUploadStages inspects the durable prefix of acknowledged sessions. A
// bounded read lock keeps the inode stable during a live scan and gives way to
// active writers. Observations never drive cleanup.
func CheckUploadStages(ctx context.Context, db *sql.DB, store *storage.Local, opt FsckOptions) (report UploadStageReport, err error) {
	var version int
	var primary, dirty bool
	err = db.QueryRowContext(ctx, `SELECT version,dirty,NOT pg_is_in_recovery() FROM schema_migrations`).Scan(&version, &dirty, &primary)
	if err != nil {
		return report, err
	}
	if dirty || !primary {
		return report, errors.New("upload staging inspection requires a clean primary schema")
	}
	if version < 15 {
		return report, nil
	}

	after := uuid.Nil
	for {
		page, err := uploadStagePage(ctx, db, after, opt.BatchSize)
		if err != nil {
			return report, err
		}
		if len(page) == 0 {
			return report, nil
		}
		for _, id := range page {
			err := checkUploadStage(ctx, db, store, id, opt.MetadataOnly)
			switch {
			case errors.Is(err, sql.ErrNoRows), errors.Is(err, storage.ErrUploadBusy):
				report.Busy++
			case errors.Is(err, storage.ErrStageIntegrity), errors.Is(err, fs.ErrNotExist):
				report.Problems++
				if len(report.ProblemIDs) < opt.SampleLimit {
					report.ProblemIDs = append(report.ProblemIDs, id)
				}
			case err != nil:
				return report, err
			default:
				report.Checked++
			}
			after = id
		}
	}
}

func uploadStagePage(ctx context.Context, db *sql.DB, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	rows, err := db.QueryContext(ctx, `SELECT id FROM upload_operations
		WHERE id>$1 AND state='pending' AND session_request_id IS NOT NULL AND confirmed_bytes>0
		ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := make([]uuid.UUID, 0, limit)
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		result = append(result, id)
	}
	return result, rows.Err()
}

func checkUploadStage(ctx context.Context, db *sql.DB, store *storage.Local, id uuid.UUID, metadataOnly bool) error {
	unlock, err := store.LockUpload(id, true)
	if err != nil {
		return err
	}
	defer unlock()
	s := stageRecord{identity: storage.UploadIdentity{OperationID: id}}
	err = db.QueryRowContext(ctx, `SELECT storage_key,declared_size,confirmed_bytes,chunk_bytes,prefix_sha256
		FROM upload_operations WHERE id=$1 AND state='pending' AND session_request_id IS NOT NULL AND confirmed_bytes>0`, id).
		Scan(&s.identity.Key, &s.size, &s.confirmed, &s.part, &s.prefix)
	if err != nil {
		return err
	}
	f, _, n, err := store.OpenUploadStage(ctx, s.identity, s.confirmed == s.size)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if n < s.confirmed || n > s.confirmed+min(s.part, s.size-s.confirmed) {
		return storage.ErrStageIntegrity
	}
	if metadataOnly {
		return nil
	}
	prefix, _, _, err := storage.HashUploadPrefix(ctx, f, s.confirmed, s.part)
	if err != nil {
		return err
	}
	if !bytes.Equal(prefix[:], s.prefix) {
		return storage.ErrStageIntegrity
	}
	return nil
}
