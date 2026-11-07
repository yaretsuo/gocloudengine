package storage

import (
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"syscall"
)

func (l *Local) Capacity() (resource.Capacity, error) {
	var s syscall.Statfs_t
	err := syscall.Statfs(l.root.Name(), &s)
	// Some filesystems do not report inode totals. Zero total is unknown,
	// rather than proof that a mounted filesystem has exhausted all inodes.
	return resource.Capacity{Bytes: s.Bavail * uint64(s.Bsize), Inodes: s.Ffree, InodesKnown: s.Files > 0}, err
}
