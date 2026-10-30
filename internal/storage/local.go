package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
)

const tempDir = ".tmp"

// Local stores objects under <root>/objects using atomic temp-file + rename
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
	f, err := l.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, fmt.Errorf("create temp object: %w", err)
	}

	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = l.root.Remove(tmp)
		}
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

	dest := filepath.FromSlash(key)
	if dir := filepath.Dir(dest); dir != "." {
		if err := l.root.MkdirAll(dir, 0o750); err != nil {
			return 0, fmt.Errorf("create object directory: %w", err)
		}
	}
	if err := l.root.Rename(tmp, dest); err != nil {
		return 0, fmt.Errorf("publish object: %w", err)
	}
	ok = true
	_ = syncDir(l.root, filepath.Dir(dest))
	return written, nil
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
