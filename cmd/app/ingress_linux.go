package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

func listenUnixIngress(path string) (*net.UnixListener, *os.File, error) {
	return listenUnixSocket(path, 0660)
}

func listenBootstrapUnix(path string) (*net.UnixListener, *os.File, error) {
	return listenUnixSocket(path, 0600)
}

func ownedByCurrent(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && currentIdentity(st.Uid, st.Gid)
}

func currentIdentity(uid, gid uint32) bool {
	// Linux IDs are unsigned 32-bit values. Widen both sides so a negative
	// or out-of-range effective ID cannot match by truncation.
	return int64(uid) == int64(os.Geteuid()) && int64(gid) == int64(os.Getegid())
}

func listenUnixSocket(path string, mode os.FileMode) (*net.UnixListener, *os.File, error) {
	// Hold this advisory lock across the entire application lifetime, even
	// after HTTP shutdown closes the listener. It serializes stale-socket
	// recovery and ensures two instances never take over the same pathname.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, nil, err
	}
	if mode == 0600 {
		info, err := os.Lstat(filepath.Dir(path))
		opened, statErr := dir.Stat()
		if err != nil || statErr != nil || !info.IsDir() || !os.SameFile(info, opened) || info.Mode().Perm() != 0700 || !ownedByCurrent(info) {
			_ = dir.Close()
			return nil, nil, errors.New("invalid bootstrap socket directory ownership or permissions")
		}
	}
	listener, err := bindUnixIngress(path, dir, mode)
	if err != nil {
		_ = dir.Close()
		return nil, nil, err
	}
	return listener, dir, nil
}

func bindUnixIngress(path string, dir *os.File, mode os.FileMode) (*net.UnixListener, error) {
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, fmt.Errorf("lock ingress directory: %w", err)
	}
	info, err := os.Lstat(path)
	switch {
	case err == nil && info.Mode()&os.ModeSocket == 0:
		return nil, fmt.Errorf("ingress path exists and is not a socket")
	case err == nil && mode == 0600 && !ownedByCurrent(info):
		return nil, fmt.Errorf("bootstrap socket has unexpected owner")
	case err == nil:
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, mode); err != nil { // #nosec G302 -- the dedicated ingress group may need permission to connect.
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

func unixPeerCredentials(conn net.Conn) *unix.Ucred {
	peer, ok := conn.(*net.UnixConn)
	if !ok {
		return nil
	}
	raw, err := peer.SyscallConn()
	if err != nil {
		return nil
	}
	var credentials *unix.Ucred
	var optErr error
	if err := raw.Control(func(fd uintptr) {
		credentials, optErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil || optErr != nil {
		return nil
	}
	return credentials
}

func unixProxyContext(uid uint32) func(context.Context, net.Conn) context.Context {
	localUID := int64(os.Geteuid())
	return func(ctx context.Context, conn net.Conn) context.Context {
		if credentials := unixPeerCredentials(conn); credentials != nil {
			return httpx.WithUnixPeer(ctx, int64(credentials.Uid) == localUID, credentials.Uid == uid)
		}
		return httpx.WithUnixPeer(ctx, false, false)
	}
}
