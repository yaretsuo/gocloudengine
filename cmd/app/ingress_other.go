//go:build !linux

package main

import (
	"context"
	"errors"
	"net"
	"os"
)

func listenUnixIngress(_ string) (*net.UnixListener, *os.File, error) {
	return nil, nil, errors.New("Unix ingress requires Linux")
}

func unixProxyContext(_ uint32) func(context.Context, net.Conn) context.Context { return nil }

func listenBootstrapUnix(path string) (*net.UnixListener, *os.File, error) {
	return listenUnixIngress(path)
}

func runBootstrapGateway([]string) error { return errors.New("bootstrap gateway requires Linux") }

func runBootstrapHealthcheck([]string) error { return errors.New("bootstrap gateway requires Linux") }
