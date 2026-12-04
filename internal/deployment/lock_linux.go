//go:build linux

// Package deployment supports the Docker Compose installation lifecycle.
package deployment

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func lockFile(root *os.Root, name string, how int) (*os.File, error) {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), how); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

// LockWriters prevents OCI writers from starting while backup or restore holds
// the exclusive storage lock. A restore that stopped after writing fails closed.
func LockWriters(root string) (*os.File, error) {
	storage, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open deployment storage: %w", err)
	}
	file, err := lockFile(storage, ".gce-deploy.lock", unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		return nil, fmt.Errorf("lock deployment storage: %w", errors.Join(err, storage.Close()))
	}
	_, markerErr := storage.Lstat(".gce-restore-incomplete")
	err = storage.Close()
	if !errors.Is(markerErr, os.ErrNotExist) {
		err = errors.Join(err, errors.New("deployment is offline after an incomplete restore"))
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}
