package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestManagedShutdownInterruptsAndJoinsHandlersAndJobs(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	jobReady, jobDone, handlerReady, handlerDone := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	job := func(ctx context.Context) { close(jobReady); <-ctx.Done(); close(jobDone) }
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(handlerReady)
		<-r.Context().Done()
		time.Sleep(30 * time.Millisecond)
		close(handlerDone)
	})
	done := make(chan error, 1)
	go func() {
		done <- serveManaged(ctx, listener, handler, nil, []func(context.Context){job}, func() {}, 30*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		client := http.Client{Timeout: time.Second}
		r, e := client.Get("http://" + listener.Addr().String())
		if e == nil {
			r.Body.Close()
		}
	}()
	select {
	case <-handlerReady:
	case <-time.After(3 * time.Second):
		t.Fatal("handler not started")
	}
	<-jobReady
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown did not join")
	}
	select {
	case <-jobDone:
	default:
		t.Fatal("job outlived application")
	}
	select {
	case <-handlerDone:
	default:
		t.Fatal("handler outlived application")
	}
	<-clientDone
}
