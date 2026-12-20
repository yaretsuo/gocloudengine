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
	defer lock.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(status.Load()))
	})}
	go server.Serve(listener)
	defer server.Close()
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
