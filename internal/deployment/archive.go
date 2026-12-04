package deployment

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

// Unpack restores the outer bundle or the storage tree into a directory opened
// with os.Root. Only the regular files, directories and hard links produced by
// our backups are allowed. The old RC1 tar may include a root and .keep entry.
func Unpack(input io.Reader, destination string, bundle bool) (err error) {
	root, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	reader := tar.NewReader(input)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := archivePath(header.Name)
		if bundle {
			if (name != "database.dump" && name != "storage.tar" && name != "SHA256SUMS") ||
				header.Typeflag != tar.TypeReg || (name == "SHA256SUMS" && header.Size > 1024) {
				return errors.New("unexpected backup bundle entry")
			}
		} else {
			if (name == "." && header.Typeflag == tar.TypeDir) ||
				(name == ".keep" && header.Typeflag == tar.TypeReg && header.Size == 0) {
				continue
			}
			if !storagePath(name) || (name == "objects" && header.Typeflag != tar.TypeDir) {
				return errors.New("unexpected storage archive path")
			}
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0700)
		case tar.TypeReg:
			err = unpackFile(root, name, reader)
		case tar.TypeLink:
			target := archivePath(header.Linkname)
			if !storagePath(target) {
				return errors.New("unexpected storage hard link")
			}
			info, err := root.Lstat(target)
			if err != nil || !info.Mode().IsRegular() {
				return errors.New("storage hard link target is not a restored file")
			}
			if err := root.Link(target, name); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported tar entry type %d", header.Typeflag)
		}
		if err != nil {
			return err
		}
	}
}

func archivePath(name string) string {
	return strings.TrimPrefix(strings.TrimSuffix(name, "/"), "./")
}

func storagePath(name string) bool {
	return fs.ValidPath(name) && (name == "objects" || strings.HasPrefix(name, "objects/"))
}

func unpackFile(root *os.Root, name string, reader io.Reader) error {
	if err := root.MkdirAll(path.Dir(name), 0700); err != nil {
		return err
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(file, reader)
	return errors.Join(copyErr, file.Close())
}
