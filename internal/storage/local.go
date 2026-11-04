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
	root *os.Root
}

func NewLocal(root string) (*Local, error) {
	objectsPath := filepath.Join(filepath.Clean(root), "objects")
	if err := os.MkdirAll(filepath.Join(objectsPath, tempDir), 0o750); err != nil {
		return nil, fmt.Errorf("create storage root: %w", err)
	}
	r, err := os.OpenRoot(objectsPath)
	if err != nil {
		return nil, fmt.Errorf("open storage root: %w", err)
	}
	return &Local{root: r}, nil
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
	if err := f.Sync(); err != nil {
		return 0, fmt.Errorf("sync object: %w", err)
	}
	if err := f.Close(); err != nil {
		return 0, fmt.Errorf("close object: %w", err)
	}
	if err := l.root.Chmod(tmp, 0o640); err != nil {
		return 0, fmt.Errorf("chmod object: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := l.publish(tmp, key); err != nil {
		return 0, err
	}
	// Both names may survive a process crash between publish and unlink. The
	// explicit operation cleanup handles either or both names idempotently.
	if err := l.root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("unlink published staging object: %w", err)
	}
	_ = syncDir(l.root, filepath.Dir(filepath.FromSlash(key)))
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
	}
	return nil
}

func (l *Local) publish(tmp, key string) error {
	dest := filepath.FromSlash(key)
	if dir := filepath.Dir(dest); dir != "." {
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
// It does not remove journal tombstones or fence a paused writer: callers may
// explicitly invoke it again if that writer publishes after this pass.
func (l *Local) DeleteUpload(ctx context.Context, id UploadIdentity) error {
	dir, err := uploadTempDirectory(id)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var errs []error
	d, err := l.root.Open(dir)
	if err == nil {
		entries, readErr := d.ReadDir(-1)
		_ = d.Close()
		if readErr != nil {
			errs = append(errs, readErr)
		} else {
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return errors.Join(append(errs, err)...)
				}
				attempt, parseErr := uuid.Parse(entry.Name())
				if parseErr != nil || attempt.String() != entry.Name() || !entry.Type().IsRegular() {
					continue
				}
				if err := l.root.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
					errs = append(errs, err)
				}
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	if err := l.Delete(ctx, id.Key); err != nil {
		errs = append(errs, err)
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
	if err := ValidateKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := l.root.Remove(filepath.FromSlash(key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove object: %w", err)
	}
	// Best-effort cleanup of now-empty shard directories.
	for dir := filepath.Dir(filepath.FromSlash(key)); dir != "."; dir = filepath.Dir(dir) {
		if err := l.root.Remove(dir); err != nil {
			break
		}
	}
	return nil
}

func (l *Local) Walk(ctx context.Context, fn func(key string, size int64) error) error {
	err := fs.WalkDir(l.root.FS(), ".", func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if p == tempDir {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return fn(filepath.ToSlash(p), info.Size())
	})
	if err != nil {
		return fmt.Errorf("walk storage: %w", err)
	}
	return nil
}

func (l *Local) CleanupTemp(ctx context.Context, olderThan time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	dir, err := l.root.Open(tempDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("open temp directory: %w", err)
	}
	defer dir.Close()

	entries, err := dir.ReadDir(-1)
	if err != nil {
		return 0, fmt.Errorf("read temp directory: %w", err)
	}

	var removed int64
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if !entry.Type().IsRegular() {
			// In particular, never enter .tmp/uploads: journaled attempts must
			// only be removed by confirmed-aborted cleanup, irrespective of age.
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return removed, fmt.Errorf("stat temp file: %w", err)
		}
		if !info.ModTime().Before(olderThan) {
			continue
		}
		if err := l.root.Remove(filepath.Join(tempDir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, fmt.Errorf("remove temp file: %w", err)
		}
		removed++
	}
	return removed, nil
}

func (l *Local) Health(ctx context.Context) error {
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
