//go:build linux

// Package deployment supports the Docker Compose installation lifecycle.
package deployment

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func lockFile(path string, how int) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), how); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// LockWriters prevents OCI writers from starting while backup or restore holds
// the exclusive storage lock. A restore that stopped after writing fails closed.
func LockWriters(root string) (*os.File, error) {
	file, err := lockFile(filepath.Join(root, ".gce-deploy.lock"), unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		return nil, fmt.Errorf("lock deployment storage: %w", err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".gce-restore-incomplete")); !errors.Is(err, os.ErrNotExist) {
		_ = file.Close()
		return nil, errors.New("deployment is offline after an incomplete restore")
	}
	return file, nil
}
