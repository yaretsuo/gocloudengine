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
