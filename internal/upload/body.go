package upload

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

var ErrIdleTimeout = errors.New("upload body idle timeout")

// deadlineBody uses connection/stream deadlines, not a goroutine blocked in
// Read. Context cancellation actively interrupts an in-progress network read.
type deadlineBody struct {
	io.ReadCloser
	controller  *http.ResponseController
	ctx         context.Context
	cancel      context.CancelCauseFunc
	idle        time.Duration
	mu          sync.Mutex
	hard        time.Time
	failure     error
	eof         bool
	closed      bool
	requestHard time.Time
	stop        func() bool
	interrupted chan struct{}
	closeOnce   sync.Once
	closeErr    error
}

func newDeadlineBody(ctx context.Context, cancel context.CancelCauseFunc, w http.ResponseWriter, r *http.Request, hard time.Time, idle time.Duration) (*deadlineBody, error) {
	b := &deadlineBody{ReadCloser: r.Body, controller: http.NewResponseController(w), ctx: ctx, cancel: cancel, hard: hard, requestHard: hard, idle: idle, interrupted: make(chan struct{})}
	if err := b.controller.SetReadDeadline(minTime(hard, time.Now().Add(idle))); err != nil {
		return nil, err
	} // Fail closed if unsupported.
	b.stop = context.AfterFunc(ctx, func() {
		b.mu.Lock()
		if !b.eof && !b.closed {
			_ = b.controller.SetReadDeadline(time.Now())
		}
		b.mu.Unlock()
		close(b.interrupted)
	})
	return b, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// Parsing ends before admission; switching to the data phase never moves the
// absolute request deadline. Progress only refreshes idle, never hard time.
func (b *deadlineBody) phaseDeadline(hard time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hard = minTime(b.requestHard, hard)
	return b.armLocked(minTime(b.hard, time.Now().Add(b.idle)))
}

// There is no body read during bounded SQL admission. An idle/parsing timer
// left armed here can irreversibly close an HTTP/2 body pipe. Keep only the
// original request hard deadline, without extending SQL or request budgets.
func (b *deadlineBody) admissionDeadline() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hard = b.requestHard
	return b.armLocked(b.requestHard)
}

func (b *deadlineBody) armLocked(deadline time.Time) error {
	if b.eof || b.closed {
		return nil
	}
	if b.ctx.Err() != nil {
		if b.failure != nil {
			return b.failure
		}
		return context.Cause(b.ctx)
	}
	return b.controller.SetReadDeadline(deadline)
}

func (b *deadlineBody) cause() error {
	b.mu.Lock()
	failure := b.failure
	b.mu.Unlock()
	if failure != nil {
		return failure
	}
	return context.Cause(b.ctx)
}
func (b *deadlineBody) fail(err error) error {
	b.mu.Lock()
	if b.failure == nil {
		b.failure = err
	}
	failure := b.failure
	b.mu.Unlock()
	b.cancel(failure)
	return failure
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, b.cause()
	}
	b.mu.Lock()
	if b.eof {
		b.mu.Unlock()
		return 0, io.EOF
	}
	hard := b.hard
	if !time.Now().Before(hard) {
		b.mu.Unlock()
		return 0, b.fail(context.DeadlineExceeded)
	}
	readDeadline := minTime(hard, time.Now().Add(b.idle))
	err := b.armLocked(readDeadline)
	b.mu.Unlock()
	if err != nil {
		return 0, err
	}
	if b.ctx.Err() != nil {
		return 0, b.cause()
	}
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		// HTTP/1 starts a background disconnect read at raw body EOF. Neither
		// the old idle timer nor later cancellation/Close may expire that read.
		b.mu.Lock()
		b.eof = true
		clearErr := b.controller.SetReadDeadline(time.Time{})
		b.mu.Unlock()
		if clearErr != nil {
			return n, clearErr
		}
		return n, err
	}
	if err != nil {
		var timeout interface{ Timeout() bool }
		// net/http can cancel Request.Context before delivering the network
		// timeout to us. Preserve the actual deadline cause in that case.
		if errors.As(err, &timeout) && timeout.Timeout() && !time.Now().Before(readDeadline) {
			if !time.Now().Before(hard) {
				return n, b.fail(context.DeadlineExceeded)
			} else {
				return n, b.fail(ErrIdleTimeout)
			}
		}
		if b.ctx.Err() != nil {
			return n, b.cause()
		}
	}
	return n, err
}

func (b *deadlineBody) Close() error {
	b.closeOnce.Do(func() {
		if !b.stop() {
			<-b.interrupted
		}
		// net/http may Close again after StageHTTP returns. Do not wait a
		// second time on an AfterFunc that was stopped by the first Close.
		b.mu.Lock()
		b.closed = true
		if !b.eof {
			_ = b.controller.SetReadDeadline(time.Now())
		}
		b.mu.Unlock()
		b.closeErr = b.ReadCloser.Close()
	})
	return b.closeErr
}
