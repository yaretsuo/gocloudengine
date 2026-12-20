package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

const tempDir = ".tmp"

// Local stores objects under <root>/objects using atomic hard-link publication
// writes. All filesystem access goes through os.Root, which refuses paths that
// escape the object root; ValidateKey is an additional guard.
type Local struct {
	root     *os.Root
	faults   *localFaults
	readOnly bool
}

func NewLocal(root string) (*Local, error) {
	objectsPath := filepath.Join(filepath.Clean(root), "objects")
	if err := os.MkdirAll(filepath.Join(objectsPath, tempDir), 0o750); err != nil {
		return nil, fmt.Errorf("create storage root: %w", err)
	}
	if err := syncStorageParents(filepath.Join(objectsPath, tempDir)); err != nil {
		return nil, fmt.Errorf("sync storage initialization: %w", err)
	}
	r, err := os.OpenRoot(objectsPath)
	if err != nil {
		return nil, fmt.Errorf("open storage root: %w", err)
	}
	return &Local{root: r}, nil
}

// OpenLocalReadOnly opens an existing object tree without creating directories
// or syncing/writing the audited volume. It is used by fsck on live/snapshot data.
func OpenLocalReadOnly(root string) (*Local, error) {
	r, err := os.OpenRoot(filepath.Join(filepath.Clean(root), "objects"))
	if err != nil {
		return nil, fmt.Errorf("open read-only storage: %w", err)
	}
	return &Local{root: r, readOnly: true}, nil
}

func (l *Local) Close() error { return l.root.Close() }

func (l *Local) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	if err := ValidateKey(key); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	tmp := filepath.Join(tempDir, uuid.NewString())
	return l.put(ctx, key, tmp, r)
}

// uploadTempDirectory maps every attempt to both the operation and the full key.
// Random attempt names prevent a late writer from linking a reused temp path.
func uploadTempDirectory(id UploadIdentity) (string, error) {
	if id.OperationID == uuid.Nil {
		return "", fmt.Errorf("upload operation ID is required")
	}
	if err := ValidateKey(id.Key); err != nil {
		return "", err
	}
	return filepath.Join(tempDir, "uploads", id.OperationID.String(), strings.ReplaceAll(id.Key, "/", "_")), nil
}

func (l *Local) uploadTemp(id UploadIdentity) (string, error) {
	dir, err := uploadTempDirectory(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, uuid.NewString()), nil
}

func (l *Local) PutUpload(ctx context.Context, id UploadIdentity, r io.Reader) (written int64, err error) {
	if l.readOnly {
		return 0, ErrReadOnly
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	tmp, err := l.uploadTemp(id)
	if err != nil {
		return 0, err
	}
	defer func() {
		// put closes and unlinks only its own attempt before this runs. Remove
		// empty key/operation directories on success AND failure; never recurse.
		err = errors.Join(err, l.removeEmptyUploadDirs(filepath.Dir(tmp)))
	}()
	return l.put(ctx, id.Key, tmp, r)
}

func (l *Local) openTemp(ctx context.Context, tmp string) (*os.File, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Another completed attempt can remove an empty directory between
		// MkdirAll and OpenFile, even through a different Local or process.
		err := l.root.MkdirAll(filepath.Dir(tmp), 0o750)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("create staging directory: %w", err)
		}
		f, err := l.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("create temp object: %w", err)
		}
		return f, nil
	}
}

func (l *Local) put(ctx context.Context, key, tmp string, r io.Reader) (int64, error) {
	if l.readOnly {
		return 0, ErrReadOnly
	}
	f, err := l.openTemp(ctx, tmp)
	if err != nil {
		return 0, err
	}

	defer func() {
		_ = f.Close()
		_ = l.root.Remove(tmp) // Only this attempt's staging name; never final.
	}()

	written, err := io.Copy(f, &ctxReader{ctx: ctx, r: r})
	if err != nil {
		return 0, fmt.Errorf("write object: %w", err)
	}
	if err := f.Chmod(0o640); err != nil {
		return 0, fmt.Errorf("chmod object: %w", err)
	}
	if err := l.syncFile(f); err != nil {
		return 0, fmt.Errorf("sync object: %w", err)
	}
	if err := f.Close(); err != nil {
		return 0, fmt.Errorf("close object: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := l.publish(tmp, key); err != nil {
		return 0, err
	}
	// Link has succeeded. Any subsequent failure is NOT proof of absence.
	if err := l.syncDirectoryChain(filepath.Dir(filepath.FromSlash(key))); err != nil {
		return written, fmt.Errorf("%w: sync published directory: %w", ErrPublicationUncertain, err)
	}
	// Both names may survive a process crash between publish and unlink. The
	// explicit operation cleanup handles either or both names idempotently.
	if err := l.root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return written, fmt.Errorf("%w: unlink published staging object: %w", ErrPublicationUncertain, err)
	}
	if err := l.syncExistingAncestor(filepath.Dir(tmp)); err != nil {
		return written, fmt.Errorf("%w: sync staging unlink: %w", ErrPublicationUncertain, err)
	}
	return written, nil
}

// removeEmptyUploadDirs only touches the managed key directory and its parent
// operation directory. ENOTEMPTY/EEXIST means another attempt/identity remains;
// ENOENT means another cleanup already succeeded. Unexpected errors are returned
// so callers can report them and retry, including after successful publication.
func (l *Local) removeEmptyUploadDirs(dir string) error {
	for _, name := range []string{dir, filepath.Dir(dir)} {
		info, err := l.root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect staging directory: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("staging path is not a directory: %s", name)
		}
		err = l.root.Remove(name)
		if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, fs.ErrExist) {
			return nil
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove empty staging directory: %w", err)
		}
		if err := l.syncExistingAncestor(filepath.Dir(name)); err != nil {
			return fmt.Errorf("sync staging directory removal: %w", err)
		}
	}
	return nil
}

func (l *Local) publish(tmp, key string) error {
	dest := filepath.FromSlash(key)
	if dir := filepath.Dir(dest); dir != "." {
		if l.faults != nil && l.faults.mkdir != nil {
			if err := l.faults.mkdir(dir); err != nil {
				return err
			}
		}
		if err := l.root.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create object directory: %w", err)
		}
	}
	// Atomic create-if-absent, including across processes. There is no
	// check-then-rename window or overwriting fallback on unsupported filesystems.
	if err := l.root.Link(tmp, dest); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("publish object: %w", ErrAlreadyExists)
		}
		return fmt.Errorf("publish object: %w", err)
	}
	return nil
}

// DeleteUpload removes only this identity's managed attempts and final key.
// The storage lock fences resumable and production multipart writers.
func (l *Local) DeleteUpload(ctx context.Context, id UploadIdentity) error {
	return l.deleteUpload(ctx, id, true)
}

// DeleteCommittedUploadStage is authorized only by an account-deletion ticket
// for a committed upload whose file references have been purged. The final
// key must already be absent; this method never removes a committed blob.
func (l *Local) DeleteCommittedUploadStage(ctx context.Context, id UploadIdentity) error {
	return l.deleteUpload(ctx, id, false)
}

func (l *Local) deleteUpload(ctx context.Context, id UploadIdentity, removeObject bool) error {
	if l.readOnly {
		return ErrReadOnly
	}
	dir, err := uploadTempDirectory(id)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	unlock, err := l.LockUpload(id.OperationID, false)
	if err != nil {
		return err
	}
	defer unlock()
	if !removeObject {
		if _, err := l.root.Lstat(filepath.FromSlash(id.Key)); err == nil {
			return ErrStageIntegrity
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	// A restored/malformed namespace must not redirect identity cleanup into
	// another key's shard. The storage root is exclusively managed by the app;
	// hostile concurrent filesystem mutation is outside that trust contract.
	prefix := ""
	for _, part := range strings.Split(dir, string(filepath.Separator)) {
		prefix = filepath.Join(prefix, part)
		info, e := l.root.Lstat(prefix)
		if errors.Is(e, fs.ErrNotExist) {
			break
		}
		if e != nil {
			return e
		}
		if !info.IsDir() {
			return fmt.Errorf("managed staging component is not a directory: %s", prefix)
		}
	}
	var errs []error
	d, err := l.root.Open(dir)
	if err == nil {
		defer d.Close()
		for {
			entries, readErr := d.ReadDir(128)
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return errors.Join(append(errs, err)...)
				}
				attempt, parseErr := uuid.Parse(entry.Name())
				if parseErr != nil || attempt.String() != entry.Name() || !entry.Type().IsRegular() {
					continue
				}
				if err := l.root.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
					if len(errs) < 8 {
						errs = append(errs, err)
					}
				}
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				if len(errs) < 8 {
					errs = append(errs, readErr)
				}
				break
			}
		}
		if err := l.syncExistingAncestor(dir); err != nil && len(errs) < 8 {
			errs = append(errs, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	if removeObject {
		if err := l.Delete(ctx, id.Key); err != nil {
			errs = append(errs, err)
		}
	}
	if err := l.removeEmptyUploadDirs(dir); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (l *Local) Open(ctx context.Context, key string) (io.ReadSeekCloser, int64, error) {
	if err := ValidateKey(key); err != nil {
		return nil, 0, err
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	f, err := l.root.Open(filepath.FromSlash(key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, 0, ErrNotFound
		}
		return nil, 0, fmt.Errorf("open object: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("stat object: %w", err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, ErrNotFound
	}
	return f, info.Size(), nil
}

func (l *Local) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	if err := ValidateKey(key); err != nil {
		return ObjectInfo{}, err
	}
	if err := ctx.Err(); err != nil {
		return ObjectInfo{}, err
	}
	info, err := l.root.Stat(filepath.FromSlash(key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ObjectInfo{}, ErrNotFound
		}
		return ObjectInfo{}, fmt.Errorf("stat object: %w", err)
	}
	if !info.Mode().IsRegular() {
		return ObjectInfo{}, ErrNotFound
	}
	return ObjectInfo{Key: key, Size: info.Size(), ModTime: info.ModTime()}, nil
}

func (l *Local) Delete(ctx context.Context, key string) error {
	if l.readOnly {
		return ErrReadOnly
	}
	if err := ValidateKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := l.root.Remove(filepath.FromSlash(key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove object: %w", err)
	}
	// Retain shard directories (at most 256+65536 for canonical keys). This
	// avoids racing a publisher's parent chain. Missing deletion retries still
	// sync the nearest existing ancestor before metadata may be removed.
	if err := l.syncExistingAncestor(filepath.Dir(filepath.FromSlash(key))); err != nil {
		return fmt.Errorf("sync object deletion: %w", err)
	}
	return nil
}

// CleanupTemp is retained for compatibility. Age does not authorize deleting
// managed or legacy/untracked staging. Only aborted operation cleanup deletes.
func (l *Local) CleanupTemp(ctx context.Context, _ time.Time) (int64, error) {
	return 0, ctx.Err()
}

func (l *Local) Health(ctx context.Context) error {
	if l.readOnly {
		return ErrReadOnly
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	name := filepath.Join(tempDir, "health-"+uuid.NewString())
	if err := l.root.WriteFile(name, []byte("ok"), 0o600); err != nil {
		return fmt.Errorf("storage not writable: %w", err)
	}
	return l.root.Remove(name)
}

func syncDir(root *os.Root, dir string) error {
	d, err := root.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// ctxReader makes long copies abort promptly when the request context is
// cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// VerifyAccountUploadCleanup requires an exclusive operation lock and checks
// both the immutable object key and the managed staging namespace. Unknown
// staging entries are never removed by this verification.
func (l *Local) VerifyAccountUploadCleanup(ctx context.Context, id UploadIdentity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := uploadTempDirectory(id)
	if err != nil {
		return err
	}
	unlock, err := l.LockUpload(id.OperationID, false)
	if err != nil {
		return err
	}
	defer unlock()
	for _, name := range []string{filepath.FromSlash(id.Key), filepath.Dir(dir)} {
		if _, err := l.root.Lstat(name); err == nil {
			return ErrStageIntegrity
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
