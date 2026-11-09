package maintenance

import (
	"context"
	"time"
)

// A normal pass requests a stop without cancelling an in-flight SQL heartbeat.
// Cancellation can invalidate the pinned pgx session before advisory unlock.
// Parent cancellation and the callback's SQL timeout still bound shutdown.
type uploadHeartbeat struct {
	stop chan struct{}
	done chan struct{}
}

func startUploadHeartbeat(ctx context.Context, interval time.Duration, check func()) *uploadHeartbeat {
	h := &uploadHeartbeat{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(h.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-h.stop:
				return
			case <-ticker.C:
				select {
				case <-ctx.Done():
					return
				case <-h.stop:
					return
				default:
					check()
				}
			}
		}
	}()
	return h
}

func (h *uploadHeartbeat) finish() {
	close(h.stop)
	<-h.done
}
