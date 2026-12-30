package files

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"mime"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type UploadState string

const (
	UploadPending   UploadState = "pending"
	UploadCommitted UploadState = "committed"
	UploadAborted   UploadState = "aborted"
)

var (
	ErrUploadTerminal      = errors.New("upload operation has a terminal outcome")
	ErrUploadExpired       = errors.New("upload operation has expired")
	ErrUploadNotExpired    = errors.New("upload operation has not expired")
	ErrUploadCleanupDenied = errors.New("upload cleanup requires confirmed aborted state")
	ErrUploadReferenced    = errors.New("upload object is referenced by files")
)

type UploadIntent struct {
	FileID           uuid.UUID
	StorageKey       string
	Name             string
	FolderID         *uuid.UUID
	TTL              time.Duration
	ExactReservation bool  // Trusted, known-length input, including zero bytes.
	ReserveBytes     int64 // Requested upper bound, never Content-Length.
	Session          *UploadSessionIntent
}

type UploadOperation struct {
	APIKeyID            *uuid.UUID
	ReplaceFileID       *uuid.UUID
	ExpectedGeneration  *int64
	ID, OwnerID, FileID uuid.UUID
	StorageKey, Name    string
	FolderID            *uuid.UUID
	State               UploadState
	CreatedAt           time.Time
	ExpiresAt           time.Time
	Expired             bool   // Sampled from clock_timestamp() after row locking.
	ReservedBytes       *int64 // NULL only for trusted legacy/lower-level fixtures.
}

// UploadedContent describes an already completed storage write. This repository
// cannot attest that the blob exists; the future upload flow must establish it.
type UploadedContent struct {
	Size   int64
	MIME   string
	SHA256 []byte
}

// UploadOperations implements the journal protocol. Production constructs it
// with a capacity budget; tests can exercise its lower-level unlimited form.
type UploadOperations struct {
	db       *sql.DB
	capacity int64
	rechecks []time.Duration
	maxFiles int64
	disk     *uploadDiskLimits
}

type uploadDiskLimits struct {
	limits resource.Limits
	probe  resource.Probe
}

// WithDiskLimits shares durable admission across multipart and resumable uploads.
func (r *UploadOperations) WithDiskLimits(limits resource.Limits, probe resource.Probe) *UploadOperations {
	clone := *r
	clone.disk = &uploadDiskLimits{limits: limits, probe: probe}
	return &clone
}

func (r *UploadOperations) WithFileLimit(n int64) *UploadOperations {
	clone := *r
	clone.maxFiles = n
	return &clone
}

func NewUploadOperations(db *sql.DB) *UploadOperations { return &UploadOperations{db: db} }

// Production requires an operator budget. The session-wide journal is never
// truncated to meet it. This threshold can overshoot by one admitted row/page
// allocation, so operators must leave measured disk/index headroom.
func NewCapacityBoundUploadOperations(db *sql.DB, bytes int64) (*UploadOperations, error) {
	if db == nil || bytes <= 0 {
		return nil, fmt.Errorf("upload journal capacity is required")
	}
	return &UploadOperations{db: db, capacity: bytes}, nil
}

// ConfirmAbortedUpload is a read-only authorization check on the primary DB.
// Identity never comes from a cleanup caller. WithTx locks users then the
// operation and must return a successful COMMIT before identity is exposed.
// It does not abort, finalize, resolve unknown writes, or delete any objects.
func (r *UploadOperations) ConfirmAbortedUpload(ctx context.Context, ownerID, operationID uuid.UUID) (storage.UploadIdentity, error) {
	var identity storage.UploadIdentity
	err := r.WithTx(ctx, ownerID, operationID, func(tx *UploadOperationTx) error {
		op, err := tx.Lock()
		if err != nil {
			return err
		}
		if op.State != UploadAborted {
			return ErrUploadCleanupDenied
		}
		var referenced bool
		// Include trash, legacy rows, and inconsistent identities. Never repair a
		// metadata inconsistency by deleting bytes.
		err = tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM file_versions
			WHERE upload_operation_id=$1 OR storage_key=$2 OR id=$3)`, op.ID, op.StorageKey, op.FileID).Scan(&referenced)
		if err != nil {
			return fmt.Errorf("check upload references: %w", err)
		}
		if referenced {
			return ErrUploadReferenced
		}
		identity = storage.UploadIdentity{OperationID: op.ID, Key: op.StorageKey}
		return nil
	})
	if err != nil {
		return storage.UploadIdentity{}, err
	}
	return identity, nil
}

// WithTx scopes a READ COMMITTED transaction to one owner and operation. It
// locks users first; Lock/Create/Finalize/Abort then access upload_operations.
// Methods must be called sequentially within fn, with this context. No storage
// I/O belongs in fn. A method failure poisons the transaction even if fn ignores
// it, so a failed final state update cannot leave a committed files INSERT.
// Errors from COMMIT never imply that the operation rolled back.
func (r *UploadOperations) WithTx(ctx context.Context, ownerID, operationID uuid.UUID, fn func(*UploadOperationTx) error) error {
	return r.withTx(ctx, ownerID, operationID, false, fn)
}

// WithResolutionTx leases a separate connection. An unresolved T2 retains its
// own connection/locks; resolution must wait for it, not reuse that transaction.
func (r *UploadOperations) WithResolutionTx(ctx context.Context, ownerID, operationID uuid.UUID, fn func(*UploadOperationTx) error) error {
	return r.withTx(ctx, ownerID, operationID, true, fn)
}

func (r *UploadOperations) withTx(ctx context.Context, ownerID, operationID uuid.UUID, resolution bool, fn func(*UploadOperationTx) error) error {
	if ownerID == uuid.Nil || operationID == uuid.Nil {
		return apperr.Validation("owner and operation IDs are required")
	}
	options := &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	var tx *sql.Tx
	var err error
	if resolution {
		conn, e := r.db.Conn(ctx)
		if e != nil {
			return fmt.Errorf("connect upload resolver: %w", e)
		}
		defer conn.Close()
		tx, err = conn.BeginTx(ctx, options)
	} else {
		tx, err = r.db.BeginTx(ctx, options)
	}
	if err != nil {
		return fmt.Errorf("begin upload transaction: %w", err)
	}
	defer tx.Rollback() // Also rolls back on panic; no ownership escapes fn.
	quota, err := NewPostgresRepository(tx).LockUserQuota(ctx, ownerID)
	if err != nil {
		return err
	}
	if err := apikey.Check(ctx, tx, ownerID, apikey.ID(ctx)); err != nil {
		return err
	}
	var primary, deleting bool
	if err := tx.QueryRowContext(ctx, `SELECT NOT pg_is_in_recovery(), deletion_started_at IS NOT NULL FROM users WHERE id=$1`, ownerID).Scan(&primary, &deleting); err != nil {
		return err
	}
	if !primary {
		return fmt.Errorf("upload transaction requires PostgreSQL primary")
	}
	bound := &UploadOperationTx{tx: tx, ctx: ctx, ownerID: ownerID, id: operationID, quota: quota, maxFiles: r.maxFiles, deleting: deleting}
	if err := fn(bound); err != nil {
		return err
	}
	if bound.err != nil {
		return bound.err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit upload transaction: %w", err)
	}
	return nil
}

// UploadOperationTx is bound to a single transaction, owner and operation ID.
// Callers cannot switch operations or supply identity again during finalization.
type UploadOperationTx struct {
	tx           *sql.Tx
	ctx          context.Context
	ownerID      uuid.UUID
	id           uuid.UUID
	quota        int64
	err          error
	reserved     *int64
	diskReserved *int64
	maxFiles     int64
	deleting     bool
}

func (t *UploadOperationTx) remember(err *error) {
	if *err != nil && t.err == nil {
		t.err = *err
	}
}

func (t *UploadOperationTx) requireAdmission() error {
	if t.deleting {
		return apperr.Conflict("account deletion is in progress or complete")
	}
	return nil
}

func (t *UploadOperationTx) Create(in UploadIntent) (op UploadOperation, err error) {
	defer t.remember(&err)
	if err := t.requireAdmission(); err != nil {
		return op, err
	}
	if t.err != nil {
		return op, t.err
	}
	if in.FileID == uuid.Nil || in.TTL < time.Microsecond {
		return op, apperr.Validation("file ID and upload TTL of at least one microsecond are required")
	}
	if err := storage.ValidateKey(in.StorageKey); err != nil {
		return op, err
	}
	name, err := SanitizeName(in.Name)
	if err != nil {
		return op, err
	}
	// Legacy files have no operation row, so journal UNIQUE constraints alone
	// cannot detect a collision with their identities. Future publication must
	// additionally enforce no-overwrite in storage.
	var collision bool
	err = t.tx.QueryRowContext(t.ctx, `SELECT EXISTS (SELECT 1 FROM file_versions WHERE id=$1 OR storage_key=$2)`, in.FileID, in.StorageKey).Scan(&collision)
	if err != nil {
		return op, fmt.Errorf("check upload identity: %w", err)
	}
	if collision {
		return op, apperr.Conflict("upload file ID or storage key is already in use")
	}
	// Timestamp is sampled once, after the owner lock. No Go/DB clock mixing.
	var requestID, size, chunk, idle, prefix, target, generation any
	if in.Session != nil {
		requestID, size, chunk, idle = in.Session.RequestID, in.Session.Size, in.Session.ChunkBytes, in.Session.IdleTimeout.Microseconds()
		prefix = make([]byte, 32)
		target, generation = in.Session.ReplaceFileID, in.Session.ExpectedGeneration
	}
	var keyExpiry *time.Time
	if p, ok := apikey.From(t.ctx); ok {
		keyExpiry = &p.ExpiresAt
	}
	_, err = t.tx.ExecContext(t.ctx, `WITH admission AS MATERIALIZED (SELECT clock_timestamp() AS ts)
		INSERT INTO upload_operations (id, owner_id, file_id, storage_key, name, folder_id, created_at, updated_at, expires_at,reserved_bytes,
		    disk_reserved_bytes,session_request_id,declared_size,chunk_bytes,idle_timeout_us,idle_until,prefix_sha256,replace_file_id,expected_generation,api_key_id)
		SELECT $1,$2,$3,$4,$5,$6,ts,ts,LEAST(ts + $7::bigint * interval '1 microsecond',$18::timestamptz),$8,
		    $9,$10,$11,$12,$13,CASE WHEN $13::bigint IS NOT NULL THEN LEAST(ts + LEAST($7::bigint,$13::bigint) * interval '1 microsecond',$18::timestamptz) END,$14,$15,$16,$17
		FROM admission`,
		t.id, t.ownerID, in.FileID, in.StorageKey, name, nullUUID(in.FolderID), in.TTL.Microseconds(), t.reserved,
		t.diskReserved, requestID, size, chunk, idle, prefix, target, generation, apikey.ID(t.ctx), keyExpiry)
	if err != nil {
		return op, fmt.Errorf("create upload operation: %w", err)
	}
	return t.Lock()
}

func (t *UploadOperationTx) Lock() (op UploadOperation, err error) {
	defer t.remember(&err)
	if t.err != nil {
		return op, t.err
	}
	var folder uuid.NullUUID
	err = t.tx.QueryRowContext(t.ctx, `SELECT id, owner_id, file_id, storage_key, name, folder_id, state, created_at, expires_at,reserved_bytes,replace_file_id,expected_generation,api_key_id
		FROM upload_operations WHERE id=$1 AND owner_id=$2 AND ($3::uuid IS NULL OR api_key_id=$3) FOR UPDATE`, t.id, t.ownerID, apikey.ID(t.ctx)).Scan(
		&op.ID, &op.OwnerID, &op.FileID, &op.StorageKey, &op.Name, &folder, &op.State, &op.CreatedAt, &op.ExpiresAt, &op.ReservedBytes, &op.ReplaceFileID, &op.ExpectedGeneration, &op.APIKeyID)
	if errors.Is(err, sql.ErrNoRows) {
		return op, apperr.NotFound("upload operation not found")
	}
	if err != nil {
		return op, fmt.Errorf("lock upload operation: %w", err)
	}
	if folder.Valid {
		op.FolderID = &folder.UUID
	}
	// Separate statement after BOTH locks: now() and a timestamp sampled in
	// the locking statement could predate a long lock wait.
	err = t.tx.QueryRowContext(t.ctx, `SELECT LEAST(expires_at,idle_until) <= clock_timestamp() FROM upload_operations WHERE id=$1`, t.id).Scan(&op.Expired)
	return op, err
}

func (t *UploadOperationTx) Finalize(content UploadedContent) (f File, err error) {
	defer t.remember(&err)
	op, err := t.Lock()
	if err != nil {
		return f, err
	}
	switch op.State {
	case UploadCommitted:
		// Never resurrect a purged/soft-deleted file, or insert a second row.
		return t.committedFile(op)
	case UploadAborted:
		return f, ErrUploadTerminal
	}
	if err := t.requireAdmission(); err != nil {
		return f, err
	}
	if op.Expired {
		return f, ErrUploadExpired
	}
	if err := apikey.Check(t.ctx, t.tx, t.ownerID, op.APIKeyID); err != nil {
		return f, err
	}
	if content.Size < 0 || content.MIME == "" || len(content.SHA256) != 32 {
		return f, apperr.Validation("invalid upload result")
	}
	if _, _, err := mime.ParseMediaType(content.MIME); err != nil {
		return f, apperr.Validation("invalid upload MIME")
	}
	repo := NewPostgresRepository(t.tx)
	used, err := repo.UsedBytes(t.ctx, t.ownerID)
	if err != nil {
		return f, err
	}
	if content.Size > math.MaxInt64-used {
		return f, apperr.QuotaExceeded("account usage would exceed the supported byte count")
	}
	if t.quota != resource.UnlimitedQuota && content.Size > t.quota-used {
		return f, apperr.QuotaExceeded("storage quota exceeded")
	}
	if op.ReservedBytes != nil && content.Size > *op.ReservedBytes {
		return f, apperr.QuotaExceeded("upload exceeds its reservation")
	}
	if op.ReplaceFileID != nil {
		f, err = t.replace(op, content)
	} else {
		if t.maxFiles > 0 {
			var n int64
			if err := t.tx.QueryRowContext(t.ctx, `SELECT count(*) FROM files WHERE owner_id=$1`, t.ownerID).Scan(&n); err != nil {
				return f, err
			}
			if n >= t.maxFiles {
				return f, resource.Denied("files")
			}
		}
		if op.FolderID != nil {
			owned, err := repo.FolderOwned(t.ctx, t.ownerID, *op.FolderID)
			if err != nil {
				return f, err
			}
			if !owned {
				return f, apperr.NotFound("folder not found")
			}
		}
		// Keep the journal intent immutable. T2 resolves the visible name alongside
		// the file row, so retry and unknown COMMIT recovery still use the same ID.
		var name string
		name, err = repo.availableFileName(t.ctx, t.ownerID, op.FolderID, op.Name)
		if err != nil {
			return f, err
		}
		f, err = scanFile(t.tx.QueryRowContext(t.ctx, `INSERT INTO files
		(id, owner_id, folder_id, name, size, mime, sha256, storage_key, upload_operation_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING `+fileColumns,
			op.FileID, t.ownerID, nullUUID(op.FolderID), name, content.Size, content.MIME, content.SHA256, op.StorageKey, t.id))
	}
	if err != nil {
		return File{}, err
	}
	result, err := t.tx.ExecContext(t.ctx, `UPDATE upload_operations SET state='committed',
		size=$3, mime=$4, sha256=$5, reserved_bytes=0, disk_reserved_bytes=NULL, finalize_error=NULL,
		updated_at=clock_timestamp(), completed_at=clock_timestamp()
		WHERE id=$1 AND owner_id=$2 AND state='pending' AND LEAST(expires_at,idle_until) > clock_timestamp()`,
		t.id, t.ownerID, content.Size, content.MIME, content.SHA256)
	if err != nil {
		return File{}, fmt.Errorf("commit upload state: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return File{}, err
	}
	if n != 1 {
		return File{}, ErrUploadExpired // WithTx must roll back the INSERT too.
	}
	return f, nil
}

// Abort changes pending to aborted. expiredOnly is for future recovery; explicit
// cancellation can abort before expiry. It never authorizes storage deletion
// until the caller has independently confirmed this transaction's COMMIT.
func (t *UploadOperationTx) Abort(code string, expiredOnly bool) (op UploadOperation, err error) {
	defer t.remember(&err)
	op, err = t.Lock()
	if err != nil {
		return op, err
	}
	if op.State == UploadAborted {
		return op, nil
	}
	if op.State == UploadCommitted {
		return op, ErrUploadTerminal
	}
	if code == "" {
		return op, apperr.Validation("abort reason code is required")
	}
	if expiredOnly && !op.Expired {
		return op, ErrUploadNotExpired
	}
	result, err := t.tx.ExecContext(t.ctx, `UPDATE upload_operations SET state='aborted', failure_code=$3,
		reserved_bytes=0, updated_at=clock_timestamp(), completed_at=clock_timestamp(), cleanup_next_at=clock_timestamp()
		WHERE id=$1 AND owner_id=$2 AND state='pending' AND (NOT $4::boolean OR LEAST(expires_at,idle_until) <= clock_timestamp())`,
		t.id, t.ownerID, code, expiredOnly)
	if err != nil {
		return op, fmt.Errorf("abort upload operation: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return op, err
	}
	if n != 1 {
		return op, ErrUploadNotExpired
	}
	return t.Lock()
}

// Pending replacements reserve one history slot in addition to the complete
// incoming byte length. Fenced rows count until durable removal. Two spare
// per-file slots allow janitor lag without an unbounded purge backlog.
func (t *UploadOperationTx) admitReplacement(id uuid.UUID, generation int64) error {
	var actual int64
	err := t.tx.QueryRowContext(t.ctx, `SELECT content_generation FROM files WHERE owner_id=$1 AND id=$2 AND deleted_at IS NULL FOR UPDATE`, t.ownerID, id).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		return apperr.NotFound("file not found")
	}
	if err != nil {
		return err
	}
	if actual != generation {
		return apperr.Conflict("file changed, refresh version history")
	}
	var account, local int
	err = t.tx.QueryRowContext(t.ctx, `SELECT count(*),count(*) FILTER(WHERE file_id=$2) FROM (
 SELECT file_id FROM file_versions WHERE owner_id=$1 AND archived_at IS NOT NULL
 UNION ALL SELECT replace_file_id FROM upload_operations WHERE owner_id=$1 AND replace_file_id IS NOT NULL AND state='pending'
 ) slots`, t.ownerID, id).Scan(&account, &local)
	if err != nil {
		return err
	}
	if account >= 10000 || local >= 12 {
		return resource.Denied("versions")
	}
	return nil
}

func (t *UploadOperationTx) replace(op UploadOperation, content UploadedContent) (File, error) {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO file_versions(id,owner_id,file_id,storage_key,upload_operation_id,size,mime,sha256,archived_at,cleanup_next_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,clock_timestamp(),clock_timestamp()+interval '30 days')`, op.FileID, t.ownerID, op.ReplaceFileID, op.StorageKey, op.ID, content.Size, content.MIME, content.SHA256)
	if err != nil {
		return File{}, err
	}
	f, err := scanFile(t.tx.QueryRowContext(t.ctx, `UPDATE files SET current_version_id=$3
 WHERE owner_id=$1 AND id=$2 AND deleted_at IS NULL AND content_generation=$4 RETURNING `+fileColumns, t.ownerID, op.ReplaceFileID, op.FileID, op.ExpectedGeneration))
	if apperr.IsNotFound(err) {
		return File{}, apperr.New(409, "version_conflict", "file changed, refresh version history")
	}
	return f, err
}
