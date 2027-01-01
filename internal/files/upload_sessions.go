package files

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

// UploadSessionIntent augments immutable A02 intent with resumable parameters.
type UploadSessionIntent struct {
	// Resolve a browser collision under the owner lock before reserving quota.
	CheckName          bool
	ConflictFolder     *uuid.UUID
	ReplaceFileID      *uuid.UUID
	ExpectedGeneration *int64
	RequestID          uuid.UUID
	Size, ChunkBytes   int64
	IdleTimeout        time.Duration
}

// UploadSession is an owner-scoped view of durable progress and outcome.
type UploadSession struct {
	ReplaceFileID        *uuid.UUID
	ExpectedGeneration   *int64
	ID, FileID           uuid.UUID
	StorageKey, Name     string
	FolderID             *uuid.UUID
	State                UploadState
	Size, ChunkBytes     int64
	ConfirmedBytes       int64
	PrefixSHA256         []byte
	ExpiresAt, IdleUntil time.Time
	Remaining            time.Duration
	FailureCode          string
	FinalizeError        string
	PublishedName        string
}

// Identity selects the journaled storage namespace for this upload.
func (s UploadSession) Identity() storage.UploadIdentity {
	return storage.UploadIdentity{OperationID: s.ID, Key: s.StorageKey}
}

const sessionSelect = `SELECT o.id,coalesce(o.replace_file_id,o.file_id),o.replace_file_id,o.expected_generation,o.storage_key,o.name,o.folder_id,o.state,o.declared_size,
	o.chunk_bytes,o.confirmed_bytes,o.prefix_sha256,o.expires_at,o.idle_until,
	GREATEST(0,FLOOR(EXTRACT(EPOCH FROM(LEAST(o.expires_at,o.idle_until)-clock_timestamp()))*1000000))::bigint,
	COALESCE(o.failure_code,''),COALESCE(o.finalize_error,''),COALESCE(f.name,'')
	FROM upload_operations o LEFT JOIN files f ON f.id=coalesce(o.replace_file_id,o.file_id) AND f.owner_id=o.owner_id
	WHERE o.owner_id=$1 AND ($3::uuid IS NULL OR o.api_key_id=$3) AND o.session_request_id IS NOT NULL AND NOT pg_is_in_recovery()`

func scanSession(row interface{ Scan(...any) error }) (s UploadSession, err error) {
	var folder uuid.NullUUID
	var remaining int64
	err = row.Scan(&s.ID, &s.FileID, &s.ReplaceFileID, &s.ExpectedGeneration, &s.StorageKey, &s.Name, &folder, &s.State, &s.Size, &s.ChunkBytes, &s.ConfirmedBytes,
		&s.PrefixSHA256, &s.ExpiresAt, &s.IdleUntil, &remaining, &s.FailureCode, &s.FinalizeError, &s.PublishedName)
	if errors.Is(err, sql.ErrNoRows) {
		return s, apperr.NotFound("upload session not found")
	}
	if folder.Valid {
		s.FolderID = &folder.UUID
	}
	s.Remaining = time.Duration(remaining) * time.Microsecond
	return s, err
}

// ReadSession returns a status snapshot from the primary.
func (r *UploadOperations) ReadSession(ctx context.Context, owner, id uuid.UUID) (UploadSession, error) {
	return scanSession(r.db.QueryRowContext(ctx, sessionSelect+` AND o.id=$2`, owner, id, apikey.ID(ctx)))
}

// FindSessionByRequest resolves a lost create response under the owner lock.
func (r *UploadOperations) FindSessionByRequest(ctx context.Context, owner, key uuid.UUID) (s UploadSession, err error) {
	err = r.WithResolutionTx(ctx, owner, key, func(tx *UploadOperationTx) error {
		var e error
		s, e = tx.sessionByRequest(key)
		return e
	})
	if err != nil {
		return UploadSession{}, err
	}
	return s, nil
}

// ListSessions returns a bounded page of open sessions to the owner.
func (r *UploadOperations) ListSessions(ctx context.Context, owner uuid.UUID, limit int) ([]UploadSession, error) {
	rows, err := r.db.QueryContext(ctx, sessionSelect+` AND o.state='pending' AND LEAST(o.expires_at,o.idle_until)>clock_timestamp()
		ORDER BY o.created_at,o.id LIMIT $2`, owner, limit, apikey.ID(ctx))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	sessions := []UploadSession{}
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, s)
	}
	return sessions, rows.Err()
}

// UploadNameConflict describes only an active file in the requested directory.
// The suggested name is advisory. Publication allocates it again under lock.
type UploadNameConflict struct {
	FileID     uuid.UUID `json:"file_id"`
	Generation int64     `json:"generation"`
	Name       string    `json:"name"`
	Suggestion string    `json:"suggestion"`
	Ambiguous  bool      `json:"ambiguous,omitempty"`
}

func (c *UploadNameConflict) Error() string { return "a file with this name already exists" }

func (t *UploadOperationTx) checkUploadName(in UploadIntent) error {
	folder := in.Session.ConflictFolder
	var match UploadNameConflict
	// Upgraded accounts can have legacy duplicates. Never pick an
	// arbitrary replacement target from multiple matching files.
	err := t.tx.QueryRowContext(t.ctx, `SELECT id,content_generation,name,count(*) OVER () > 1
		FROM (SELECT id,content_generation,name FROM files WHERE `+fileNameScope(folder)+`
		AND lower(name)=lower($3) LIMIT 2) matches`, t.ownerID, nullUUID(folder), in.Name).
		Scan(&match.FileID, &match.Generation, &match.Name, &match.Ambiguous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if target := in.Session.ReplaceFileID; target != nil {
		if err != nil || match.Ambiguous || match.FileID != *target || !sameOptional(&match.Generation, in.Session.ExpectedGeneration) {
			return apperr.New(409, "version_conflict", "file changed, choose the upload again")
		}
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	match.Suggestion, err = NewPostgresRepository(t.tx).availableFileName(t.ctx, t.ownerID, folder, in.Name)
	if err != nil {
		return err
	}
	return &match
}

// StartSession holds the owner lock while resolving the caller's idempotency
// key and admitting a new operation. Session and T1 reservations commit together.
func (r *UploadOperations) StartSession(ctx context.Context, owner, id uuid.UUID, in UploadIntent, maxBytes int64) (s UploadSession, err error) {
	err = r.WithTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		if e := tx.requireAdmission(); e != nil {
			return e
		}
		found, e := tx.sessionByRequest(in.Session.RequestID)
		if !apperr.IsNotFound(e) {
			s = found
			if e != nil {
				return e
			}
			return s.matchIntent(in)
		}
		if apikey.ID(ctx) != nil {
			var used bool
			if err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM upload_operations WHERE owner_id=$1 AND session_request_id=$2)`, owner, in.Session.RequestID).Scan(&used); err != nil {
				return err
			}
			if used {
				return apperr.Conflict("upload request ID already used")
			}
		}
		if maxBytes > 0 && in.Session.Size > maxBytes {
			return apperr.PayloadTooLarge("file exceeds the maximum upload size")
		}
		if in.Session.CheckName {
			if e := tx.checkUploadName(in); e != nil {
				return e
			}
		}
		if e := r.admitUpload(tx, in); e != nil {
			return e
		}
		s, e = tx.session()
		return e
	})
	if err != nil {
		return UploadSession{}, err
	}
	return s, nil
}

// ResolveSessionStart checks committed intent after an uncertain T1.
func (r *UploadOperations) ResolveSessionStart(ctx context.Context, owner, id uuid.UUID, in UploadIntent) (s UploadSession, err error) {
	err = r.WithResolutionTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		if e := tx.requireAdmission(); e != nil {
			return e
		}
		var e error
		s, e = tx.sessionByRequest(in.Session.RequestID)
		if e != nil {
			return e
		}
		return s.matchIntent(in)
	})
	if err != nil {
		return UploadSession{}, err
	}
	return s, nil
}

func sameOptional[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func (s UploadSession) matchIntent(in UploadIntent) error {
	if s.Name != in.Name || s.Size != in.Session.Size || !sameOptional(s.FolderID, in.FolderID) ||
		!sameOptional(s.ReplaceFileID, in.Session.ReplaceFileID) || !sameOptional(s.ExpectedGeneration, in.Session.ExpectedGeneration) {
		return apperr.Conflict("upload request ID already belongs to a different file")
	}
	return nil
}

func (t *UploadOperationTx) sessionByRequest(key uuid.UUID) (UploadSession, error) {
	return scanSession(t.tx.QueryRowContext(t.ctx, sessionSelect+` AND o.session_request_id=$2`, t.ownerID, key, apikey.ID(t.ctx)))
}

func (t *UploadOperationTx) session() (UploadSession, error) {
	return scanSession(t.tx.QueryRowContext(t.ctx, sessionSelect+` AND o.id=$2`, t.ownerID, t.id, apikey.ID(t.ctx)))
}

// ConfirmSession waits for any conflicting COMMIT on the primary.
func (r *UploadOperations) ConfirmSession(ctx context.Context, owner, id uuid.UUID) (UploadSession, error) {
	return r.sessionTransaction(ctx, owner, id, false)
}

// CancelSession aborts an open resumable session or returns its terminal result.
func (r *UploadOperations) CancelSession(ctx context.Context, owner, id uuid.UUID) (UploadSession, error) {
	return r.sessionTransaction(ctx, owner, id, true)
}

func (r *UploadOperations) sessionTransaction(ctx context.Context, owner, id uuid.UUID, cancel bool) (s UploadSession, err error) {
	err = r.WithResolutionTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		var e error
		s, e = tx.session()
		if e == nil && !cancel && s.State == UploadPending {
			e = tx.requireAdmission()
		}
		if e != nil || !cancel || s.State != UploadPending {
			return e
		}
		if _, e = tx.Resolve("cancelled"); e != nil {
			return e
		}
		s, e = tx.session()
		return e
	})
	if err != nil {
		return UploadSession{}, err
	}
	return s, nil
}

// AcknowledgePart occurs after fsync and while holding the storage lock. A
// concurrent cancel or expiry wins if it serialized first.
func (r *UploadOperations) AcknowledgePart(ctx context.Context, owner, id uuid.UUID, from, to int64, hash []byte) (s UploadSession, err error) {
	err = r.WithTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		if e := tx.requireAdmission(); e != nil {
			return e
		}
		result, e := tx.tx.ExecContext(ctx, `UPDATE upload_operations SET confirmed_bytes=$4,prefix_sha256=$5,
			idle_until=LEAST(expires_at,clock_timestamp()+idle_timeout_us*interval '1 microsecond'),updated_at=clock_timestamp()
			WHERE owner_id=$1 AND id=$2 AND session_request_id IS NOT NULL AND state='pending'
			AND LEAST(expires_at,idle_until)>clock_timestamp() AND confirmed_bytes=$3 AND ($6::uuid IS NULL OR api_key_id=$6)
			AND $4>confirmed_bytes AND $4-confirmed_bytes=LEAST(chunk_bytes,declared_size-confirmed_bytes)`,
			owner, id, from, to, hash, apikey.ID(ctx))
		if e != nil {
			return e
		}
		n, e := result.RowsAffected()
		if e != nil {
			return e
		}
		if n != 1 {
			return apperr.Conflict("upload session can no longer accept this part")
		}
		s, e = tx.session()
		return e
	})
	if err != nil {
		return UploadSession{}, err
	}
	return s, nil
}

// SetFinalizeError records verification status for a still-pending session.
func (r *UploadOperations) SetFinalizeError(ctx context.Context, owner, id uuid.UUID, code string) error {
	return r.WithTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		_, err := tx.tx.ExecContext(ctx, `UPDATE upload_operations SET finalize_error=NULLIF($3,'')
			WHERE owner_id=$1 AND id=$2 AND session_request_id IS NOT NULL AND state='pending' AND ($4::uuid IS NULL OR api_key_id=$4)`, owner, id, code, apikey.ID(ctx))
		return err
	})
}

// AbortConflict resolves a pending replacement whose expected generation is stale.
func (r *UploadOperations) AbortConflict(ctx context.Context, owner, id uuid.UUID) error {
	return r.WithResolutionTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		_, err := tx.Resolve("version_conflict")
		return err
	})
}
