package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnixIngressRecoversAndLocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ingress.sock")
	addr := &net.UnixAddr{Name: path, Net: "unix"}
	stale, err := net.ListenUnix("unix", addr)
	require.NoError(t, err)
	stale.SetUnlinkOnClose(false)
	require.NoError(t, stale.Close())

	listener, lock, err := listenUnixIngress(path)
	require.NoError(t, err)
	defer func() { require.NoError(t, lock.Close()) }()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0660), info.Mode().Perm())
	require.NoError(t, listener.Close())
	_, _, err = listenUnixIngress(path)
	require.ErrorContains(t, err, "lock ingress directory")
}

func TestUnixIngressRefusesExistingNonSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ingress.sock")
	require.NoError(t, os.WriteFile(path, []byte("keep"), 0600))
	_, _, err := listenUnixIngress(path)
	require.ErrorContains(t, err, "ingress path exists")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "keep", string(data))
}

func TestBootstrapSocketPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "setup.sock")
	require.NoError(t, os.Chmod(dir, 0755))
	_, _, err := listenBootstrapUnix(path)
	require.ErrorContains(t, err, "directory ownership or permissions")
	require.NoError(t, os.Chmod(dir, 0700))
	listener, lock, err := listenBootstrapUnix(path)
	require.NoError(t, err)
	defer func() { require.NoError(t, lock.Close()) }()
	defer func() { require.NoError(t, listener.Close()) }()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	transport := bootstrapTransport(path)
	require.NoError(t, os.Chmod(path, 0666))
	_, err = transport.DialContext(t.Context(), "tcp", "unused")
	require.ErrorContains(t, err, "invalid bootstrap socket")
	require.NoError(t, os.Chmod(path, 0600))
	conn, err := transport.DialContext(t.Context(), "tcp", "unused")
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}

func TestBootstrapSocketStaleRecovery(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0700))
	path := filepath.Join(dir, "setup.sock")
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	require.NoError(t, err)
	stale.SetUnlinkOnClose(false)
	require.NoError(t, stale.Close())
	listener, lock, err := listenBootstrapUnix(path)
	require.NoError(t, err)
	defer func() { require.NoError(t, lock.Close()) }()
	defer func() { require.NoError(t, listener.Close()) }()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	_, _, err = listenBootstrapUnix(path)
	require.ErrorContains(t, err, "lock ingress directory")
}
