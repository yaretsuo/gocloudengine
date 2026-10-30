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
	ErrNotFound   = errors.New("storage object not found")
	ErrInvalidKey = errors.New("invalid storage key")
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
	// memory and must not publish a partial object.
	Put(ctx context.Context, key string, r io.Reader) (written int64, err error)
	// Open returns a seekable reader and the object size.
	Open(ctx context.Context, key string) (io.ReadSeekCloser, int64, error)
	// Stat returns object metadata without opening the content.
	Stat(ctx context.Context, key string) (ObjectInfo, error)
	// Delete removes an object. Deleting a missing object is not an error.
	Delete(ctx context.Context, key string) error
	// Walk visits every stored object with its size.
	Walk(ctx context.Context, fn func(key string, size int64) error) error
	// CleanupTemp removes abandoned staging files older than olderThan.
	CleanupTemp(ctx context.Context, olderThan time.Time) (int64, error)
	// Health verifies that the backend is usable.
	Health(ctx context.Context) error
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
