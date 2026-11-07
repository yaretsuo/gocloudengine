//go:build !linux

package storage

import "io/fs"

// Other systems must support directory Sync or initialization/writes fail closed.
// No power-loss guarantee is claimed there without platform-specific testing.
func sameDevice(a, b fs.FileInfo) bool { return true }
