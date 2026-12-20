//go:build linux

package deployment

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

const secretsRoot = "/run/gce"

// InitSecrets is a network-disabled, one-shot operation. It serializes
// concurrent initializers and refuses to replace credentials for existing data.
func InitSecrets() (err error) {
	root, err := os.OpenRoot(secretsRoot)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	lock, err := lockFile(root, "admin/.init.lock", unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	_, err = os.Stat("/pgdata/PG_VERSION")
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !fresh {
		return err
	}
	for _, spec := range []struct {
		dir string
		uid uint16
	}{
		{"admin", 70}, {"roles", 70}, {"migration", 65532}, {"runtime", 65532}, {"setup", 65532},
	} {
		path := filepath.Join(spec.dir, "private")
		if err := ensurePrivateDir(root, path, spec.uid, fresh); err != nil {
			return err
		}
	}
	// This volume contains only the transient bootstrap socket. It can be
	// initialized when upgrading an existing database with older volumes.
	if err := ensurePrivateDir(root, "bootstrap/private", 65532, true); err != nil {
		return err
	}
	if _, err := ensureRandom(root, "admin", "password", 70, fresh); err != nil {
		return err
	}
	for _, role := range []string{"migration", "runtime"} {
		password, err := ensureRandom(root, "roles", role+"_password", 70, fresh)
		if err != nil {
			return err
		}
		dsn := url.URL{Scheme: "postgresql", User: url.UserPassword("gce_"+role, password), Host: "db:5432", Path: "/gocloudengine", RawQuery: "sslmode=disable"}
		if _, err := ensureSecret(root, role, "dsn", 65532, fresh, dsn.String()); err != nil {
			return err
		}
	}
	if _, err := ensureRandom(root, "runtime", "jwt", 65532, fresh); err != nil {
		return err
	}
	token, err := ensureRandom(root, "setup", "token", 65532, fresh)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(token))
	_, err = ensureSecret(root, "runtime", "setup_hash", 65532, fresh, hex.EncodeToString(digest[:]))
	return err
}

func ensurePrivateDir(root *os.Root, path string, uid uint16, fresh bool) error {
	info, err := root.Lstat(path)
	if fresh && errors.Is(err, os.ErrNotExist) {
		if err := root.Mkdir(path, 0700); err != nil {
			return err
		}
		return root.Lchown(path, int(uid), int(uid))
	}
	if err != nil {
		return err
	}
	if fresh && info.IsDir() && info.Mode().Perm() == 0700 && ownedBy(info, 0) {
		return root.Lchown(path, int(uid), int(uid))
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || !ownedBy(info, uid) {
		return fmt.Errorf("invalid secret directory ownership or permissions: %s", path)
	}
	return nil
}

func ownedBy(info os.FileInfo, uid uint16) bool {
	st := info.Sys().(*syscall.Stat_t)
	return st.Uid == uint32(uid) && st.Gid == uint32(uid)
}

func ensureRandom(root *os.Root, volume, name string, uid uint16, fresh bool) (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	value, err := ensureSecret(root, volume, name, uid, fresh, hex.EncodeToString(random[:]))
	if err != nil {
		return "", err
	}
	if _, err := hex.DecodeString(value); err != nil || len(value) != 64 {
		return "", fmt.Errorf("invalid stored secret: %s/%s", volume, name)
	}
	return value, nil
}

func ensureSecret(root *os.Root, volume, name string, uid uint16, fresh bool, value string) (_ string, err error) {
	dir := filepath.Join(volume, "private")
	path := filepath.Join(dir, name)
	info, err := root.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ownedBy(info, uid) || info.Size() > 1024 {
			return "", fmt.Errorf("invalid secret file ownership or permissions: %s", path)
		}
		have, err := root.ReadFile(path)
		if err == nil && (name == "dsn" || name == "setup_hash") && string(have) != value {
			return "", fmt.Errorf("inconsistent secret material: %s", path)
		}
		return string(have), err
	}
	if !fresh || !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Join(root.Name(), dir), ".secret-")
	if err != nil {
		return "", err
	}
	tempName := filepath.Join(dir, filepath.Base(tmp.Name()))
	defer func() {
		if removeErr := root.Remove(tempName); !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()
	if err := errors.Join(writeSecret(tmp, value, uid), tmp.Close()); err != nil {
		return "", err
	}
	if err := root.Rename(tempName, path); err != nil {
		return "", err
	}
	for _, path := range []string{dir, filepath.Dir(dir)} {
		parent, err := root.Open(path)
		if err != nil {
			return "", err
		}
		if err := errors.Join(parent.Sync(), parent.Close()); err != nil {
			return "", err
		}
	}
	return value, nil
}

func writeSecret(file *os.File, value string, uid uint16) error {
	if _, err := file.WriteString(value); err != nil {
		return err
	}
	if err := file.Chown(int(uid), int(uid)); err != nil {
		return err
	}
	return file.Sync()
}
