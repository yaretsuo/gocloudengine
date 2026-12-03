//go:build linux

package storage

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// CheckUploadFilesystem verifies that staging shares the publication device
// and can participate in the upload lock protocol.
func (l *Local) CheckUploadFilesystem() error {
	root, err := l.root.Stat(".")
	if err != nil {
		return err
	}
	staging, err := l.root.Stat(tempDir)
	if err != nil {
		return err
	}
	if !sameDevice(root, staging) {
		return errors.New("upload staging and objects must share a filesystem")
	}
	unlock, err := l.LockUpload(uuid.New(), false)
	if err != nil {
		return err
	}
	unlock()
	return nil
}

// LockUpload takes a process-shared open-file-description lock. A fixed inode
// and a one-byte range per ID avoid a lock file per operation. The reserved
// byte is never written. The lock goes away even on SIGKILL.
func (l *Local) LockUpload(id uuid.UUID, readOnly bool) (func(), error) {
	flags, kind := os.O_RDWR|os.O_CREATE, int16(unix.F_WRLCK)
	if readOnly {
		flags, kind = os.O_RDONLY, unix.F_RDLCK
	} else if l.readOnly {
		return nil, ErrReadOnly
	}
	f, err := l.root.OpenFile(filepath.Join(tempDir, "upload-locks"), flags, 0o600)
	if err != nil {
		return nil, err
	}
	// Leave room for offset + length and for native signed off_t.
	offset := int64(binary.BigEndian.Uint64(id[:8]) >> 2)
	lock := unix.Flock_t{Type: kind, Whence: io.SeekStart, Start: offset, Len: 1}
	if err := unix.FcntlFlock(f.Fd(), unix.F_OFD_SETLK, &lock); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
			return nil, ErrUploadBusy
		}
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}
