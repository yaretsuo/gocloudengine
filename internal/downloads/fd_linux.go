package downloads

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

const fdReserve = 256

// Sample current use (including HTTP, DB, upload and maintenance FDs).
// Keep 256 more FDs free at admission. This is not a reservation against
// future unrelated opens. Any later Open failure aborts before headers.
func archiveFDHeadroom() bool {
	var lim unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_NOFILE, &lim) != nil || lim.Cur < maxFiles+fdReserve {
		return false
	}
	dir, err := os.Open("/proc/self/fd")
	if err != nil {
		return false
	}
	defer func() { _ = dir.Close() }()
	remaining := lim.Cur - maxFiles - fdReserve
	for {
		names, err := dir.Readdirnames(256)
		if uint64(len(names)) > remaining {
			return false
		}
		remaining -= uint64(len(names))
		if err != nil {
			return err == io.EOF
		}
	}
}
