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
func InitSecrets() error {
	lock, err := lockFile(secretsRoot+"/admin/.init.lock", unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	_, err = os.Stat("/pgdata/PG_VERSION")
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !fresh {
		return err
	}
	for _, spec := range []struct {
		dir string
		uid int
	}{
		{"admin", 70}, {"roles", 70}, {"migration", 65532}, {"runtime", 65532}, {"setup", 65532},
	} {
		path := filepath.Join(secretsRoot, spec.dir, "private")
		if err := ensurePrivateDir(path, spec.uid, fresh); err != nil {
			return err
		}
	}
	if _, err := ensureRandom("admin", "password", 70, fresh); err != nil {
		return err
	}
	for _, role := range []string{"migration", "runtime"} {
		password, err := ensureRandom("roles", role+"_password", 70, fresh)
		if err != nil {
			return err
		}
		dsn := url.URL{Scheme: "postgresql", User: url.UserPassword("gce_"+role, password), Host: "db:5432", Path: "/gocloudengine", RawQuery: "sslmode=disable"}
		if _, err := ensureSecret(role, "dsn", 65532, fresh, dsn.String()); err != nil {
			return err
		}
	}
	if _, err := ensureRandom("runtime", "jwt", 65532, fresh); err != nil {
		return err
	}
	token, err := ensureRandom("setup", "token", 65532, fresh)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(token))
	_, err = ensureSecret("runtime", "setup_hash", 65532, fresh, hex.EncodeToString(digest[:]))
	return err
}

func ensurePrivateDir(path string, uid int, fresh bool) error {
	info, err := os.Lstat(path)
	if fresh && errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(path, 0700); err != nil {
			return err
		}
		return os.Chown(path, uid, uid)
	}
	if err != nil {
		return err
	}
	if fresh && info.IsDir() && info.Mode().Perm() == 0700 && ownedBy(info, 0) {
		return os.Chown(path, uid, uid)
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || !ownedBy(info, uid) {
		return fmt.Errorf("invalid secret directory ownership or permissions: %s", path)
	}
	return nil
}

func ownedBy(info os.FileInfo, uid int) bool {
	st := info.Sys().(*syscall.Stat_t)
	return st.Uid == uint32(uid) && st.Gid == uint32(uid)
}

func ensureRandom(volume, name string, uid int, fresh bool) (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	value, err := ensureSecret(volume, name, uid, fresh, hex.EncodeToString(random[:]))
	if err != nil {
		return "", err
	}
	if _, err := hex.DecodeString(value); err != nil || len(value) != 64 {
		return "", fmt.Errorf("invalid stored secret: %s/%s", volume, name)
	}
	return value, nil
}

func ensureSecret(volume, name string, uid int, fresh bool, value string) (string, error) {
	dir := filepath.Join(secretsRoot, volume, "private")
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ownedBy(info, uid) || info.Size() > 1024 {
			return "", fmt.Errorf("invalid secret file ownership or permissions: %s", path)
		}
		have, err := os.ReadFile(path)
		if err == nil && (name == "dsn" || name == "setup_hash") && string(have) != value {
			return "", fmt.Errorf("inconsistent secret material: %s", path)
		}
		return string(have), err
	}
	if !fresh || !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".secret-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.WriteString(value); err != nil {
		return "", err
	}
	if err := tmp.Chown(uid, uid); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	for _, path := range []string{dir, filepath.Dir(dir)} {
		parent, err := os.Open(path)
		if err != nil {
			return "", err
		}
		err = parent.Sync()
		_ = parent.Close()
		if err != nil {
			return "", err
		}
	}
	return value, nil
}
