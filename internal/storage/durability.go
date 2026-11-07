package storage

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Hooks are immutable after construction and used only by same-package fault
// tests. A hook failure replaces that syscall's result, never authorizes delete.
type localFaults struct {
	fileSync func(*os.File) error
	dirSync  func(string) error
	mkdir    func(string) error
}

func (l *Local) syncFile(f *os.File) error {
	if l.faults != nil && l.faults.fileSync != nil {
		if err := l.faults.fileSync(f); err != nil {
			return err
		}
	}
	return f.Sync()
}
func (l *Local) syncDirectory(name string) error {
	if l.faults != nil && l.faults.dirSync != nil {
		if err := l.faults.dirSync(name); err != nil {
			return err
		}
	}
	return syncDir(l.root, name)
}
func (l *Local) syncExistingAncestor(name string) error {
	for {
		err := l.syncDirectory(name)
		if !errors.Is(err, fs.ErrNotExist) || name == "." {
			return err
		}
		name = filepath.Dir(name)
	}
}

// Initialization may create multiple ancestors. Sync their chain once, bottom
// up, stopping at a filesystem root/mount boundary. Put only syncs 3 blob dirs.
func syncStorageParents(name string) error {
	name, err := filepath.EvalSymlinks(name)
	if err != nil {
		return err
	}
	name, err = filepath.Abs(name)
	if err != nil {
		return err
	}
	for {
		d, err := os.Open(name)
		if err != nil {
			return err
		}
		info, statErr := d.Stat()
		syncErr := d.Sync()
		closeErr := d.Close()
		if err := errors.Join(statErr, syncErr, closeErr); err != nil {
			return err
		}
		parent := filepath.Dir(name)
		if parent == name {
			return nil
		}
		pi, err := os.Stat(parent)
		if err != nil {
			return err
		}
		if !sameDevice(info, pi) {
			return nil
		}
		name = parent
	}
}
