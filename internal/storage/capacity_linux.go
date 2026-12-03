package storage

import (
	"errors"
	"math"
	"syscall"

	"github.com/yaretsuo/gocloudengine/internal/resource"
)

func (l *Local) Capacity() (resource.Capacity, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(l.root.Name(), &s); err != nil {
		return resource.Capacity{}, err
	}
	if s.Bsize <= 0 || s.Bavail > math.MaxUint64/uint64(s.Bsize) {
		return resource.Capacity{}, errors.New("invalid filesystem capacity")
	}
	// Some filesystems do not report inode totals. Zero total is unknown,
	// rather than proof that a mounted filesystem has exhausted all inodes.
	return resource.Capacity{Bytes: s.Bavail * uint64(s.Bsize), Inodes: s.Ffree, InodesKnown: s.Files > 0}, nil
}
