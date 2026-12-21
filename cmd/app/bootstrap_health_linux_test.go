package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/config"
)

func TestBootstrapHealthRequiresOwnListenerAndAuthoritativeState(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0700))
	socket := filepath.Join(dir, "setup.sock")
	health := filepath.Join(dir, "state")
	var status atomic.Int32
	status.Store(204)
	listener, lock, err := listenBootstrapUnix(socket)
	require.NoError(t, err)
	defer func() { require.NoError(t, lock.Close()) }()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	})}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	defer func() {
		require.NoError(t, server.Close())
		require.ErrorIs(t, <-served, http.ErrServerClosed)
	}()
	var own atomic.Bool
	tcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if own.Load() {
			w.Header().Set(gatewayProofHeader, gatewayResponseProof("test-proof", r.Header.Get(gatewayChallengeHeader)))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set(gatewayProofHeader, r.Header.Get(gatewayChallengeHeader))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer tcp.Close()
	cfg := config.BootstrapConfig{Local: true, Address: strings.TrimPrefix(tcp.URL, "http://")}
	check := func() error { return checkBootstrapGateway(t.Context(), cfg, socket, health) }
	require.Error(t, check())
	require.NoError(t, writeGatewayHealth(health, gatewayPending+"test-proof"))
	require.Error(t, check(), "foreign listener reflecting the challenge must not satisfy readiness")
	own.Store(true)
	require.NoError(t, check())
	status.Store(503)
	require.Error(t, check())
	status.Store(410)
	require.Error(t, check(), "listener has not drained")
	require.NoError(t, writeGatewayHealth(health, gatewayInactive))
	require.NoError(t, check())
	require.NoError(t, server.Close())
	require.Error(t, check(), "missing authoritative socket")
	cfg.Local = false
	require.NoError(t, check(), "token-only mode needs no App socket")
}

func TestBootstrapHealthStateFileSafety(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	foreign := filepath.Join(dir, "foreign")
	require.NoError(t, os.WriteFile(foreign, []byte(gatewayInactive), 0600))
	require.NoError(t, os.Symlink(foreign, state))
	_, err := readGatewayHealth(state)
	require.Error(t, err)
	require.NoError(t, writeGatewayHealth(state, gatewayPending+"proof"))
	data, err := os.ReadFile(foreign)
	require.NoError(t, err)
	require.Equal(t, gatewayInactive, string(data))
	data, err = readGatewayHealth(state)
	require.NoError(t, err)
	require.Equal(t, gatewayPending+"proof", string(data))
	require.NoError(t, os.Chmod(state, 0644))
	_, err = readGatewayHealth(state)
	require.Error(t, err)
	require.NoError(t, writeGatewayHealth(state, strings.Repeat("x", 257)))
	_, err = readGatewayHealth(state)
	require.Error(t, err)
}
