package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/google/uuid"
)

var (
	ErrReadOnly             = errors.New("storage is read-only")
	ErrNotFound             = errors.New("storage object not found")
	ErrInvalidKey           = errors.New("invalid storage key")
	ErrAlreadyExists        = errors.New("storage object already exists")
	ErrPublicationUncertain = errors.New("storage publication outcome uncertain")
)

// ObjectInfo describes a stored object without opening it.
type ObjectInfo struct {
	Key     string
	Size    int64
	ModTime time.Time
}

// Storage stores immutable byte blobs addressed by an opaque, server-generated
// key. Implementations must never interpret the key as a user-supplied path.
type Storage interface {
	// Put streams r into a new object. It must not buffer the whole input in
	// memory, publish a partial object, or replace an existing object.
	// Local nil means file data/mode and the final directory-entry chain were
	// fsynced on a filesystem honoring fsync (see docs/B6_IMPLEMENTATION.md).
	// An error can follow publication; NEVER infer permission to delete the key.
	Put(ctx context.Context, key string, r io.Reader) (written int64, err error)
	// Open returns an independent seekable stream and its immutable size. ctx
	// bounds acquisition only: cancelling it after success MUST NOT invalidate
	// the stream. The caller owns it and MUST Close on every successful Open,
	// after the last Read/Seek (including HEAD, Range and error responses).
	// It remains usable until Close; callers must not concurrently Read/Seek.
	// Cancellation cannot interrupt an already-blocked local filesystem read.
	// Network adapters must implement seeking (e.g. ranged reopens/spooling)
	// and bounded I/O/Close without tying reader lifetime to acquisition ctx.
	// This is not a streaming-only object-store interface.
	Open(ctx context.Context, key string) (io.ReadSeekCloser, int64, error)
	// Stat returns object metadata without opening the content.
	Stat(ctx context.Context, key string) (ObjectInfo, error)
	// Delete removes an object. Deleting a missing object is not an error.
	Delete(ctx context.Context, key string) error
	// Walk visits every stored object with its size.
	Walk(ctx context.Context, fn func(key string, size int64) error) error
	// CleanupTemp is a compatibility no-op: age cannot authorize deleting
	// either managed or legacy staging. Use confirmed-aborted DeleteUpload.
	CleanupTemp(ctx context.Context, olderThan time.Time) (int64, error)
	// Health verifies that the backend is usable.
	Health(ctx context.Context) error
}

// UploadIdentity is immutable journal identity, not a client-supplied path.
type UploadIdentity struct {
	OperationID uuid.UUID
	Key         string
}

// UploadStorage stores journaled uploads behind the production rollout gate.
// DeleteUpload requires confirmed aborted state
// and absence of files references; storage itself cannot authorize deletion.
type UploadStorage interface {
	PutUpload(context.Context, UploadIdentity, io.Reader) (int64, error)
	DeleteUpload(context.Context, UploadIdentity) error
}

var keyPattern = regexp.MustCompile(
	`^[0-9a-f]{2}/[0-9a-f]{2}/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`,
)

// NewKey returns a fresh random storage key. The key is sharded by the first
// two UUID bytes to keep directories small.
func NewKey() string {
	id := uuid.NewString()
	return fmt.Sprintf("%s/%s/%s", id[0:2], id[2:4], id)
}

// ValidateKey rejects anything that is not a canonical key produced by NewKey.
func ValidateKey(key string) error {
	if !keyPattern.MatchString(key) {
		return fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	return nil
}
