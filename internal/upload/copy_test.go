package upload

import (
	"context"
	"crypto/sha256"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

func copyTestPolicy() Policy {
	return Policy{MaxUploadBytes: 1 << 30, MinBytesPerSecond: 128 << 10, AllowedPauses: 2 * time.Minute,
		IdleTimeout: time.Minute, PublishMargin: 2 * time.Minute, FinalizeMargin: 15 * time.Second,
		SafetyMargin: time.Minute, AdmissionTimeout: 10 * time.Second, ResolutionTimeout: 5 * time.Second}
}

func TestCopyBudget(t *testing.T) {
	policy := copyTestPolicy()
	b, err := policy.Budgets()
	require.NoError(t, err)
	p := Pipeline{policy: policy, receiver: &Receiver{budgets: b}}
	require.Equal(t, 265*time.Second, p.copyBudget(0))
	require.Equal(t, 265*time.Second+7630*time.Nanosecond, p.copyBudget(1))
	require.Equal(t, 273*time.Second, p.copyBudget(1<<20))
	require.Equal(t, 8457*time.Second, p.copyBudget(1<<30))
	p.policy.IdleTimeout = 2 * time.Minute
	require.Equal(t, time.Minute, p.copyIdle())
	p.policy = testPolicy()
	require.Equal(t, time.Minute, p.copyBudget(0))
	p.receiver.budgets, err = p.policy.Budgets()
	require.NoError(t, err)
	require.Equal(t, p.receiver.budgets.Operation, p.copyBudget(1))
}

type copyTestJournal struct{ journalStub }

func (j *copyTestJournal) ConfirmPendingUpload(ctx context.Context, owner, id uuid.UUID) (files.PendingConfirmation, error) {
	c, err := j.journalStub.ConfirmPendingUpload(ctx, owner, id)
	c.AvailableBytes = 1
	c.Operation.ReservedBytes = &c.AvailableBytes
	return c, err
}

type copyTestStore struct {
	PipelineStorage
	put func(context.Context, io.Reader) (int64, error)
}

// This in-memory test store has no filesystem namespace.
func (copyTestStore) LockUpload(uuid.UUID, bool) (func(), error) { return func() {}, nil }

func (s copyTestStore) PutUpload(ctx context.Context, _ storage.UploadIdentity, r io.Reader) (int64, error) {
	return s.put(ctx, r)
}

type blockedCopyReader struct {
	reading, resume, closing, finish chan struct{}
}

func (r *blockedCopyReader) Read([]byte) (int, error) {
	close(r.reading)
	<-r.resume
	return 0, io.ErrUnexpectedEOF
}
func (r *blockedCopyReader) Close() error {
	close(r.closing)
	<-r.finish
	return nil
}

func TestCopySnapshotConsumesBudgetBeforeT1(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		budget, err := resource.NewUploadBudget(resource.Defaults(), 0, func() (resource.Capacity, error) {
			return resource.Capacity{}, nil
		})
		require.NoError(t, err)
		journal := &copyTestJournal{}
		exec := &unavailableExecutor{}
		p, err := NewPipeline(journal, exec, copyTestStore{}, copyTestPolicy())
		require.NoError(t, err)
		p = p.WithResources(budget)
		reader := &blockedCopyReader{closing: make(chan struct{}), finish: make(chan struct{})}
		close(reader.finish)
		owner := uuid.New()
		_, err = p.Upload(t.Context(), files.UploadInput{OwnerID: owner, OpenCopySource: func(ctx context.Context) (files.File, io.ReadCloser, error) {
			active, _ := budget.Snapshot()
			require.Equal(t, 1, active)
			// Simulate Open returning after the small file budget has elapsed.
			time.Sleep(p.copyBudget(0) + time.Second)
			require.NoError(t, ctx.Err()) // only the policy ceiling is known here
			return files.File{OwnerID: owner, SHA256: make([]byte, sha256.Size), Name: "empty"}, reader, nil
		}})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Zero(t, journal.creates)
		require.True(t, exec.deadline.IsZero())
		select {
		case <-reader.closing:
		default:
			t.Fatal("snapshot reader not closed")
		}
		active, _ := budget.Snapshot()
		require.Zero(t, active)
	})
}

// Model a local read and Close that do not return on cancellation. Virtual
// time lets us hold the syscall beyond the actual production deadlines.
func TestCopyCancellationKeepsSlotThroughClose(t *testing.T) {
	for _, mode := range []string{"idle", "disconnect", "parent_deadline", "operation_deadline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				policy := copyTestPolicy()
				if mode == "operation_deadline" {
					// Force the validated policy ceiling to expire before idle.
					policy = testPolicy()
					policy.IdleTimeout = time.Minute
				}
				l := resource.Defaults()
				l.Uploads, l.UploadsPerUser = 1, 1
				budget, err := resource.NewUploadBudget(l, 0, func() (resource.Capacity, error) { return resource.Capacity{Bytes: 1 << 32}, nil })
				require.NoError(t, err)
				streamCtx := make(chan context.Context, 1)
				store := copyTestStore{put: func(ctx context.Context, r io.Reader) (int64, error) {
					streamCtx <- ctx
					return io.Copy(io.Discard, r)
				}}
				exec := &unavailableExecutor{}
				pipeline, err := NewPipeline(&copyTestJournal{}, exec, store, policy)
				require.NoError(t, err)
				pipeline = pipeline.WithResources(budget)
				owner := uuid.New()
				reader := &blockedCopyReader{make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})}
				input := files.UploadInput{OwnerID: owner, OpenCopySource: func(context.Context) (files.File, io.ReadCloser, error) {
					time.Sleep(10 * time.Millisecond)
					return files.File{OwnerID: owner, Size: 1, SHA256: make([]byte, sha256.Size), Name: "copy"}, reader, nil
				}}
				started := time.Now()
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				if mode == "parent_deadline" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
					defer cancel()
				}
				result := make(chan error, 1)
				go func() { _, err := pipeline.Upload(ctx, input); result <- err }()
				<-reader.reading
				stream := <-streamCtx
				deadline, ok := stream.Deadline()
				require.True(t, ok)
				if mode == "parent_deadline" {
					require.Equal(t, started.Add(10*time.Second), deadline)
				} else {
					require.Equal(t, started.Add(pipeline.copyBudget(1)-policy.FinalizeMargin-policy.SafetyMargin), deadline)
				}
				if mode == "disconnect" {
					stop()
				}
				<-stream.Done()
				switch mode {
				case "idle":
					require.ErrorIs(t, context.Cause(stream), ErrIdleTimeout)
				case "disconnect":
					require.ErrorIs(t, stream.Err(), context.Canceled)
				default:
					require.ErrorIs(t, stream.Err(), context.DeadlineExceeded)
					time.Sleep(time.Second) // also exceed the finalization reserve
				}
				assertHeld := func() {
					active, _ := budget.Snapshot()
					require.Equal(t, 1, active)
					_, err := budget.Acquire(t.Context(), uuid.NewString())
					require.Error(t, err)
				}
				assertHeld()
				select {
				case <-reader.closing:
					t.Fatal("reader closed during Read")
				default:
				}
				resumed := time.Now()
				close(reader.resume)
				<-reader.closing
				require.Equal(t, resumed.Add(policy.ResolutionTimeout), exec.deadline)
				require.Equal(t, exec.deadline, time.Now())
				assertHeld()
				close(reader.finish)
				require.Error(t, <-result)
				active, _ := budget.Snapshot()
				require.Zero(t, active)
			})
		})
	}
}

type copyReadFunc func([]byte) (int, error)

func (fn copyReadFunc) Read(b []byte) (int, error) { return fn(b) }

func TestCopyProgressAndEOF(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := Pipeline{policy: copyTestPolicy(), receiver: &Receiver{policy: copyTestPolicy(), journal: &journalStub{op: files.UploadOperation{State: files.UploadPending}, ttl: time.Hour}}}
		p.receiver.blobs = copyTestStore{put: func(ctx context.Context, r io.Reader) (int64, error) {
			n, err := io.Copy(io.Discard, r)
			require.NoError(t, err)
			time.Sleep(2 * time.Minute) // simulated publication after EOF
			require.NoError(t, ctx.Err())
			return n, nil
		}}
		reads := 0
		n, err := p.putCopy(t.Context(), uuid.Nil, storage.UploadIdentity{}, copyReadFunc(func(buf []byte) (int, error) {
			time.Sleep(45 * time.Second)
			reads++
			if reads == 3 {
				return 0, io.EOF
			}
			buf[0] = 1
			return 1, nil
		}))
		require.NoError(t, err)
		require.EqualValues(t, 2, n)
		p.receiver.blobs = copyTestStore{put: func(_ context.Context, r io.Reader) (int64, error) { return io.Copy(io.Discard, r) }}
		_, err = p.putCopy(t.Context(), uuid.Nil, storage.UploadIdentity{}, copyReadFunc(func([]byte) (int, error) {
			time.Sleep(31 * time.Second)
			return 0, nil
		}))
		require.ErrorIs(t, err, ErrIdleTimeout)
	})
}
