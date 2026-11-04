package upload

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

type unavailableExecutor struct {
	requestValue any
	deadline     time.Time
}

func (*unavailableExecutor) WithTx(context.Context, uuid.UUID, uuid.UUID, func(*files.UploadOperationTx) error) error {
	return io.ErrUnexpectedEOF
}

func (e *unavailableExecutor) WithResolutionTx(ctx context.Context, _, _ uuid.UUID, _ func(*files.UploadOperationTx) error) error {
	e.requestValue = ctx.Value(requestKey{})
	e.deadline, _ = ctx.Deadline()
	<-ctx.Done()
	return ctx.Err()
}

type requestKey struct{}
type noBlobRead struct{ t *testing.T }

func (b noBlobRead) Open(context.Context, string) (io.ReadSeekCloser, int64, error) {
	b.t.Error("unknown SQL outcome must not access storage")
	return nil, 0, errors.New("unexpected storage access")
}

func TestResolutionHasIndependentBoundedContext(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(map[bool]string{false: "resolve", true: "cancel"}[cancel], func(t *testing.T) {
			executor := &unavailableExecutor{}
			f, err := NewFinalizer(executor, noBlobRead{t}, CompletionPolicy{MaxUploadBytes: 1024, FinalizeTimeout: time.Second, ResolutionTimeout: 20 * time.Millisecond})
			require.NoError(t, err)
			ctx, stop := context.WithCancel(context.WithValue(t.Context(), requestKey{}, "request-id"))
			stop()
			started := time.Now()
			var result Completion
			if cancel {
				result, err = f.Cancel(ctx, uuid.New(), uuid.New())
			} else {
				result, err = f.Resolve(ctx, uuid.New(), uuid.New())
			}
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.Empty(t, result.State)
			require.Nil(t, result.File)
			require.Equal(t, "request-id", executor.requestValue)
			require.True(t, executor.deadline.After(started))
			require.WithinDuration(t, started.Add(20*time.Millisecond), executor.deadline, 100*time.Millisecond)
		})
	}
}

func TestFinalizeDatabaseUnavailableKeepsUnknown(t *testing.T) {
	executor := &unavailableExecutor{}
	f, err := NewFinalizer(executor, noBlobRead{t}, CompletionPolicy{MaxUploadBytes: 1024, FinalizeTimeout: time.Second, ResolutionTimeout: time.Millisecond})
	require.NoError(t, err)
	result, err := f.Finalize(t.Context(), uuid.New(), uuid.New(), files.UploadedContent{})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, result.State)
}
