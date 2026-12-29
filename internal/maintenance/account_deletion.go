package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

const (
	deletionInterval    = 2 * time.Second
	deletionBatch       = 32
	deletionUploadBatch = 4
)

type accountDeletion struct {
	db      *sql.DB
	journal *files.UploadOperations
	blobs   *storage.Local
}

// WithAccountDeletion attaches the bounded cleanup to the existing janitor.
// The journal can resolve uploads even when client upload admission is disabled.
func (s *Service) WithAccountDeletion(db *sql.DB, journal *files.UploadOperations, blobs *storage.Local) *Service {
	s.deletion = &accountDeletion{db: db, journal: journal, blobs: blobs}
	return s
}

type deletionUpload struct {
	id    uuid.UUID
	state files.UploadState
}

type deletionWork struct {
	owner          uuid.UUID
	uploads        []deletionUpload
	files, folders []FileRef
}

// Claim one due owner and durable purge fences, in a short transaction with
// owner-first ordering. No filesystem operation occurs in this transaction.
// The retry time is a bounded lease: a crash only delays the next attempt.
func (d *accountDeletion) claim(ctx context.Context) (work deletionWork, err error) {
	err = database.NewTransactor(d.db).WithTxOptions(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted}, func(ctx context.Context, q database.Querier) (resultErr error) {
		var cursor, fileCursor, folderCursor uuid.NullUUID
		err := q.QueryRowContext(ctx, `SELECT id,deletion_upload_cursor,deletion_file_cursor,deletion_folder_cursor FROM users
            WHERE deletion_next_at<=clock_timestamp() AND NOT pg_is_in_recovery()
            ORDER BY deletion_next_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&work.owner, &cursor, &fileCursor, &folderCursor)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `UPDATE users SET deletion_next_at=clock_timestamp()+interval '30 seconds' WHERE id=$1`, work.owner); err != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, `SELECT id,state FROM upload_operations WHERE owner_id=$1
            AND (state='pending' OR (state='aborted' AND NOT account_cleanup_confirmed)
                OR (state='committed' AND NOT account_cleanup_confirmed AND NOT EXISTS(SELECT 1 FROM file_versions WHERE upload_operation_id=upload_operations.id)))
            AND ($2::uuid IS NULL OR id>$2) ORDER BY id LIMIT $3`, work.owner, cursor, deletionUploadBatch)
		if err != nil {
			return err
		}
		defer func() {
			resultErr = errors.Join(resultErr, rows.Close())
		}()
		for rows.Next() {
			var op deletionUpload
			if err := rows.Scan(&op.id, &op.state); err != nil {
				return err
			}
			work.uploads = append(work.uploads, op)
		}
		// Exhaustion closes Rows before the next query; Err reports any
		// iteration failure, and the deferred Close also covers early exits.
		if err := rows.Err(); err != nil {
			return err
		}
		// Both existing trash and live rows enter the same durable purge path.
		work.files, err = deletionFence(ctx, q, work.owner, fileCursor, false)
		if err != nil {
			return err
		}
		work.folders, err = deletionFence(ctx, q, work.owner, folderCursor, true)
		if err != nil {
			return err
		}
		// Persist traversal in the claiming transaction. A crash may defer a
		// victim to the next sweep, never skip the completion predicates.
		_, err = q.ExecContext(ctx, `UPDATE users SET deletion_file_cursor=$2,deletion_folder_cursor=$3 WHERE id=$1`, work.owner, lastVictim(work.files), lastVictim(work.folders))
		return err
	})
	if err != nil {
		return deletionWork{}, err
	}
	return work, nil
}

func lastVictim(rows []FileRef) *uuid.UUID {
	if len(rows) == 0 {
		return nil
	}
	return &rows[len(rows)-1].ID
}

func deletionFence(ctx context.Context, q database.Querier, owner uuid.UUID, cursor uuid.NullUUID, folder bool) (result []FileRef, resultErr error) {
	table, filter := "files", ""
	if folder {
		table = "folders"
		filter = ` AND NOT EXISTS(SELECT 1 FROM folders child WHERE child.parent_id=f.id)
            AND NOT EXISTS(SELECT 1 FROM files ref WHERE ref.folder_id=f.id)`
	}
	rows, err := q.QueryContext(ctx, `WITH victims AS (SELECT f.id FROM `+table+` f WHERE owner_id=$1 AND ($2::uuid IS NULL OR f.id>$2)`+filter+` ORDER BY id LIMIT $3),
        fenced AS (UPDATE `+table+` f SET deleted_at=COALESCE(f.deleted_at,clock_timestamp()),purge_started=true
        FROM victims v WHERE f.id=v.id AND f.owner_id=$1 RETURNING f.id,f.owner_id,f.deleted_at)
        SELECT id,owner_id,deleted_at FROM fenced ORDER BY id`, owner, cursor, deletionBatch)
	if err != nil {
		return nil, err
	}
	defer func() {
		resultErr = errors.Join(resultErr, rows.Close())
	}()
	for rows.Next() {
		var f FileRef
		if err := rows.Scan(&f.ID, &f.OwnerID, &f.DeletedAt); err != nil {
			return nil, err
		}
		result = append(result, f)
	}
	return result, rows.Err()
}

func (d *accountDeletion) resolveUpload(ctx context.Context, owner uuid.UUID, op deletionUpload) error {
	if op.state == files.UploadPending {
		state, err := d.journal.ExpireUpload(ctx, owner, op.id)
		if err != nil {
			return err
		}
		if state != files.UploadAborted {
			return nil
		}
	}
	if op.state == files.UploadCommitted {
		identity, err := d.journal.PrepareCommittedAccountCleanup(ctx, owner, op.id)
		if err != nil {
			return err
		}
		if err := d.blobs.DeleteCommittedUploadStage(ctx, identity); err != nil {
			return err
		}
		if err := d.blobs.VerifyAccountUploadCleanup(ctx, identity); err != nil {
			return err
		}
		return d.journal.RecordCommittedAccountCleanup(ctx, owner, identity)
	}
	ticket, err := d.journal.PrepareUploadCleanup(ctx, owner, op.id)
	if err != nil {
		return err
	}
	// The ticket must have been acquired after deletion admission. Never
	// infer permission from a selected candidate, cursor or unknown commit.
	if !ticket.AccountDeletion {
		return files.ErrUploadCleanupDenied
	}
	err = deleteConfirmedUpload(ctx, d.blobs, ticket)
	code := ""
	if err != nil {
		code = "storage"
	}
	bookErr := d.journal.RecordUploadCleanup(ctx, ticket, code)
	return errors.Join(err, bookErr)
}

// finish rechecks all durable invariants under the owner lock. The upload
// cursor only provides fair traversal; it is never evidence of completion.
func (d *accountDeletion) finish(ctx context.Context, work deletionWork, code string, cursor *uuid.UUID) error {
	return database.NewTransactor(d.db).WithTxOptions(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted}, func(ctx context.Context, q database.Querier) error {
		var deleting bool
		if err := q.QueryRowContext(ctx, `SELECT deletion_started_at IS NOT NULL AND deleted_at IS NULL FROM users WHERE id=$1 FOR UPDATE`, work.owner).Scan(&deleting); err != nil {
			return err
		}
		if !deleting {
			return nil
		}
		var complete bool
		if err := q.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM files WHERE owner_id=$1)
            AND NOT EXISTS(SELECT 1 FROM folders WHERE owner_id=$1)
            AND NOT EXISTS(SELECT 1 FROM upload_operations WHERE owner_id=$1 AND (
                state='pending' OR (state IN ('aborted','committed') AND NOT account_cleanup_confirmed)
                OR COALESCE(reserved_bytes,0)<>0 OR disk_reserved_bytes IS NOT NULL))
            AND NOT EXISTS(SELECT 1 FROM refresh_tokens WHERE user_id=$1 AND revoked_at IS NULL)
            AND NOT EXISTS(SELECT 1 FROM admin_confirmations WHERE admin_id=$1)`, work.owner).Scan(&complete); err != nil {
			return err
		}
		if complete && code == "" {
			_, err := q.ExecContext(ctx, `UPDATE users SET deleted_at=GREATEST(clock_timestamp(),deletion_started_at),email=NULL,quota_bytes=0,
                deletion_next_at=NULL,deletion_upload_cursor=NULL,deletion_file_cursor=NULL,deletion_folder_cursor=NULL,deletion_error_code=NULL WHERE id=$1`, work.owner)
			return err
		}
		_, err := q.ExecContext(ctx, `UPDATE users SET deletion_next_at=clock_timestamp()+CASE WHEN $2='' THEN interval '2 seconds' ELSE interval '15 seconds' END,
            deletion_error_code=NULLIF($2,''),deletion_upload_cursor=$3 WHERE id=$1`, work.owner, code, cursor)
		return err
	})
}

func (s *Service) runAccountDeletion(ctx context.Context) error {
	if s.deletion == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	work, err := s.deletion.claim(ctx)
	if err != nil || work.owner == uuid.Nil {
		return err
	}
	var errs []error
	code := ""
	var cursor *uuid.UUID
	for _, op := range work.uploads {
		if ctx.Err() != nil {
			break
		}
		if err := s.deletion.resolveUpload(ctx, work.owner, op); err != nil {
			errs = append(errs, err)
			code = "upload_cleanup"
		}
		id := op.id
		cursor = &id
	}
	for _, victims := range []struct {
		rows   []FileRef
		folder bool
	}{{work.files, false}, {work.folders, true}} {
		for _, victim := range victims.rows {
			if ctx.Err() != nil {
				break
			}
			if _, err := s.purgeVictim(ctx, victim, s.now().Add(-s.retention), victims.folder); err != nil {
				errs = append(errs, err)
				code = "storage"
			}
		}
	}
	if len(work.uploads) == 0 {
		cursor = nil
	}
	// A canceled pass leaves the lease and fences intact for recovery.
	if ctx.Err() != nil {
		return errors.Join(append(errs, ctx.Err())...)
	}
	return errors.Join(append(errs, s.deletion.finish(ctx, work, code, cursor))...)
}
