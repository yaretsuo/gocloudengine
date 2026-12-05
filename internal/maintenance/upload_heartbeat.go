package maintenance

import (
	"context"
	"time"
)

// Pass cancellation or finish stops new heartbeats. finish joins the current
// callback, which can finish its SQL check before the advisory unlock.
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
