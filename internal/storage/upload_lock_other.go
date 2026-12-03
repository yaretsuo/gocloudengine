//go:build !linux

package storage

import (
	"errors"

	"github.com/google/uuid"
)

// CheckUploadFilesystem reports that process-shared upload locking is unavailable.
func (l *Local) CheckUploadFilesystem() error { return errors.ErrUnsupported }

// LockUpload reports that process-shared upload locking is unavailable.
func (l *Local) LockUpload(_ uuid.UUID, _ bool) (func(), error) {
	return nil, errors.ErrUnsupported
}
