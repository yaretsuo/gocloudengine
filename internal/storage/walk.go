package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
)

// Walk streams unsorted directory batches. fs.WalkDir reads/sorts entire large
// directories, which can otherwise dominate a bounded metadata scan's memory.
func (l *Local) Walk(ctx context.Context, fn func(string, int64) error) error {
	var visit func(string, int) error
	visit = func(name string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > 64 {
			return fmt.Errorf("storage directory depth exceeds 64")
		}
		d, err := l.root.Open(name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer d.Close()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, readErr := d.ReadDir(128)
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				path := filepath.Join(name, entry.Name())
				if path == tempDir {
					continue
				}
				if entry.IsDir() {
					if err := visit(path, depth+1); err != nil {
						return err
					}
					continue
				}
				if !entry.Type().IsRegular() {
					continue
				}
				info, err := entry.Info()
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					return err
				}
				if err := fn(filepath.ToSlash(path), info.Size()); err != nil {
					return err
				}
			}
			if readErr == io.EOF {
				return nil
			}
			if readErr != nil {
				return readErr
			}
		}
	}
	if err := visit(".", 0); err != nil {
		return fmt.Errorf("walk storage: %w", err)
	}
	return nil
}
