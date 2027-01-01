package upload

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

func (p *Pipeline) copyIdle() time.Duration {
	return min(time.Minute, p.policy.IdleTimeout)
}

// Known-size local input has no multipart framing. Allow one idle interval
// plus admission and publication margins. Never exceed the validated upload
// ceiling, including when adding margins would overflow time.Duration.
func (p *Pipeline) copyBudget(size int64) time.Duration {
	policy := p.policy
	ceiling := p.receiver.budgets.Operation
	var transfer time.Duration
	if size > 0 {
		var err error
		transfer, err = transferTime(size, policy.MinBytesPerSecond)
		if err != nil {
			return ceiling
		}
	}
	total, err := durationSum(transfer, policy.AdmissionTimeout, p.copyIdle(),
		policy.PublishMargin, policy.FinalizeMargin, policy.SafetyMargin)
	if err != nil {
		return ceiling
	}
	return min(ceiling, max(time.Minute, total))
}

// Only the synchronous writer accesses the reader and timer. The callback
// signals cancellation only. A blocked syscall retains its reader and slot.
type copyStream struct {
	io.Reader
	idle    time.Duration
	expires time.Time
	timer   *time.Timer
	done    chan struct{}
}

func (p *Pipeline) putCopy(ctx context.Context, owner uuid.UUID, id storage.UploadIdentity, body io.Reader) (int64, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stream := &copyStream{Reader: body, idle: p.copyIdle(), done: make(chan struct{})}
	stream.expires = time.Now().Add(stream.idle)
	stream.timer = time.AfterFunc(stream.idle, func() {
		cancel(ErrIdleTimeout)
		close(stream.done)
	})
	defer stream.stop()
	size, err := p.receiver.putUpload(ctx, owner, id, stream)
	stream.stop()
	if errors.Is(context.Cause(ctx), ErrIdleTimeout) {
		return 0, ErrIdleTimeout
	}
	return size, err
}

// Join an already fired callback before returning or reusing its timer.
func (s *copyStream) stop() {
	if s.timer != nil {
		if !s.timer.Stop() {
			<-s.done
		}
		s.timer = nil
	}
}

func (s *copyStream) Read(buf []byte) (int, error) {
	if s.timer == nil {
		return 0, io.EOF
	}
	if !time.Now().Before(s.expires) {
		return 0, ErrIdleTimeout
	}
	n, err := s.Reader.Read(buf)
	now := time.Now()
	if !now.Before(s.expires) {
		return 0, ErrIdleTimeout
	}
	if err != nil {
		// EOF ends streaming. fsync and publication retain the hard budget.
		s.stop()
	} else if n > 0 {
		if !s.timer.Stop() {
			<-s.done
			s.timer = nil
			return 0, ErrIdleTimeout
		}
		s.expires = now.Add(s.idle)
		s.timer.Reset(s.idle)
	}
	return n, err
}
