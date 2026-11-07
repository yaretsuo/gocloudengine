//go:build !linux

package storage

import (
	"errors"
	"github.com/yaretsuo/gocloudengine/internal/resource"
)

func (l *Local) Capacity() (resource.Capacity, error) {
	return resource.Capacity{}, errors.ErrUnsupported
}
