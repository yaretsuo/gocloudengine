package maintenance

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUploadHeartbeatFinishJoinsWithoutCancellingQuery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	resume := func() { once.Do(func() { close(release) }) }
	defer resume()
	result := make(chan error, 1)
	h := startUploadHeartbeat(ctx, time.Millisecond, func() {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		result <- ctx.Err()
	})
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("heartbeat did not enter the controlled query")
	}
	joined := make(chan struct{})
	go func() { h.finish(); close(joined) }()
	select {
	case <-h.stop: // Stop request has happened; no scheduling/sleep assumption.
	case <-ctx.Done():
		t.Fatal("heartbeat stop was not requested")
	}
	require.NoError(t, ctx.Err())
	select {
	case <-joined:
		t.Fatal("heartbeat was not joined")
	default:
	}
	resume()
	select {
	case <-joined:
	case <-ctx.Done():
		t.Fatal("heartbeat did not join after query completion")
	}
	require.NoError(t, <-result)
}

func TestUploadHeartbeatParentCancellationStillInterruptsQuery(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	h := startUploadHeartbeat(ctx, time.Millisecond, func() {
		close(entered)
		<-ctx.Done()
	})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("heartbeat did not enter the controlled query")
	}
	cancel()
	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
		t.Fatal("parent cancellation did not stop heartbeat")
	}
	h.finish()
	require.ErrorIs(t, ctx.Err(), context.Canceled)
}
