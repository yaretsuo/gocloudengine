package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

func listenUnixIngress(path string) (*net.UnixListener, *os.File, error) {
	// Hold this advisory lock across the entire application lifetime, even
	// after HTTP shutdown closes the listener. It serializes stale-socket
	// recovery and ensures two instances never take over the same pathname.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, nil, err
	}
	listener, err := bindUnixIngress(path, dir)
	if err != nil {
		_ = dir.Close()
		return nil, nil, err
	}
	return listener, dir, nil
}

func bindUnixIngress(path string, dir *os.File) (*net.UnixListener, error) {
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, fmt.Errorf("lock ingress directory: %w", err)
	}
	info, err := os.Lstat(path)
	switch {
	case err == nil && info.Mode()&os.ModeSocket == 0:
		return nil, fmt.Errorf("ingress path exists and is not a socket")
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
	if err := os.Chmod(path, 0660); err != nil { // #nosec G302 -- the dedicated ingress group needs permission to connect.
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

func unixProxyContext(uid uint32) func(context.Context, net.Conn) context.Context {
	localUID := int64(os.Geteuid())
	return func(ctx context.Context, conn net.Conn) context.Context {
		peer, ok := conn.(*net.UnixConn)
		if !ok {
			return httpx.WithUnixPeer(ctx, false, false)
		}
		raw, err := peer.SyscallConn()
		if err != nil {
			return httpx.WithUnixPeer(ctx, false, false)
		}
		var credentials *unix.Ucred
		if err := raw.Control(func(fd uintptr) {
			credentials, _ = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		}); err == nil && credentials != nil {
			return httpx.WithUnixPeer(ctx, int64(credentials.Uid) == localUID, credentials.Uid == uid)
		}
		return httpx.WithUnixPeer(ctx, false, false)
	}
}
