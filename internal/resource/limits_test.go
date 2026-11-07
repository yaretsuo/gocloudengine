package resource

import (
	"context"
	"errors"
	"math"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUploadBudgetsAndDiskInodes(t *testing.T) {
	for _, kind := range []string{"uploads_global", "uploads_user", "staging", "disk", "inodes"} {
		t.Run(kind, func(t *testing.T) {
			l := Defaults()
			l.Uploads = 2
			l.UploadsPerUser = 2
			l.StagingBytes = 200
			l.MinFreeBytes = 10
			l.MinFreeInodes = 10
			capacity := Capacity{Bytes: 1000, Inodes: 100, InodesKnown: true}
			switch kind {
			case "uploads_global":
				l.Uploads = 1
				l.UploadsPerUser = 1
			case "uploads_user":
				l.UploadsPerUser = 1
			case "staging":
				l.StagingBytes = 100
			case "disk":
				capacity.Bytes = 109
			case "inodes":
				capacity.Inodes = 17
			}
			b, err := NewUploadBudget(l, 100, func() (Capacity, error) { return capacity, nil })
			require.NoError(t, err)
			if kind != "disk" && kind != "inodes" {
				release, err := b.Acquire(t.Context(), "one")
				require.NoError(t, err)
				defer release()
			}
			owner := "two"
			if kind == "uploads_user" {
				owner = "one"
			}
			_, err = b.Acquire(t.Context(), owner)
			require.ErrorContains(t, err, "resource_"+kind)
		})
	}
}

func TestUploadBudgetCancellationDoesNotReleaseLiveWriter(t *testing.T) {
	l := Defaults()
	l.Uploads = 1
	l.UploadsPerUser = 1
	l.StagingBytes = 100
	l.MinFreeBytes = 0
	l.MinFreeInodes = 0
	b, err := NewUploadBudget(l, 100, func() (Capacity, error) { return Capacity{Bytes: 1 << 30}, nil })
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = b.Acquire(ctx, "owner")
	require.ErrorIs(t, err, context.Canceled)
	ctx, cancel = context.WithCancel(t.Context())
	release, err := b.Acquire(ctx, "owner")
	require.NoError(t, err)
	cancel()
	_, err = b.Acquire(t.Context(), "other")
	require.ErrorContains(t, err, "uploads_global")
	active, bytes := b.Snapshot()
	require.Equal(t, 1, active)
	require.EqualValues(t, 100, bytes)
	release()
	release()
	active, bytes = b.Snapshot()
	require.Zero(t, active)
	require.Zero(t, bytes)
	_, err = b.Acquire(t.Context(), "other")
	require.NoError(t, err)
}

func TestArgonQueueOverflowCancellationAndRunningWork(t *testing.T) {
	p, err := NewPool(1, 1)
	require.NoError(t, err)
	started, release := make(chan struct{}), make(chan struct{})
	activeCtx, cancelActive := context.WithCancel(t.Context())
	defer cancelActive()
	activeDone := make(chan error, 1)
	go func() { activeDone <- p.Do(activeCtx, func() error { close(started); <-release; return nil }) }()
	<-started
	queuedCtx, cancelQueued := context.WithCancel(t.Context())
	defer cancelQueued()
	queuedDone := make(chan error, 1)
	var calls atomic.Int32
	go func() { queuedDone <- p.Do(queuedCtx, func() error { calls.Add(1); return nil }) }()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for len(p.admitted) != 2 {
		select {
		case <-deadline.C:
			t.Fatal("waiter did not enter bounded queue")
		default:
			runtime.Gosched()
		}
	}
	require.ErrorContains(t, p.Do(t.Context(), func() error { t.Error("overflow work started"); return nil }), "argon_queue")
	cancelQueued()
	require.ErrorIs(t, <-queuedDone, context.Canceled)
	require.Zero(t, calls.Load())
	cancelActive()
	select {
	case <-activeDone:
		t.Fatal("context interrupted running Argon work")
	default:
	}
	close(release)
	require.NoError(t, <-activeDone)
	require.NoError(t, p.Do(t.Context(), func() error { return nil }))
}

func TestResourceConfigurationOverflow(t *testing.T) {
	l := Defaults()
	l.MinFreeBytes = math.MaxInt64
	require.Error(t, l.Validate(1<<30))
	l = Defaults()
	l.MinFreeInodes = math.MaxInt64
	require.Error(t, l.Validate(1<<30))
	l = Defaults()
	l.ArgonQueue = -1
	require.Error(t, l.Validate(1<<30))
	l = Defaults()
	l.StagingBytes = 1
	require.Error(t, l.Validate(1<<30))
	_, err := NewPool(0, 1)
	require.Error(t, err)
	l = Defaults()
	b, err := NewUploadBudget(l, 1<<30, func() (Capacity, error) { return Capacity{}, errors.New("probe failure") })
	require.NoError(t, err)
	_, err = b.Acquire(t.Context(), "owner")
	require.ErrorContains(t, err, "resource_disk")
}

func TestUnavailableInodeStatisticsDoNotPretendExhaustion(t *testing.T) {
	l := Defaults()
	b, err := NewUploadBudget(l, 1<<30, func() (Capacity, error) { return Capacity{Bytes: 16 << 30, InodesKnown: false}, nil })
	require.NoError(t, err)
	release, err := b.Acquire(t.Context(), "owner")
	require.NoError(t, err)
	defer release()
	require.NoError(t, b.CheckWrite())
}

// B3 already guards staging + disk reserves by subtraction. Exercise the exact
// int64 boundary to preserve that protection while B5 bounds upload size.
func TestReservationArithmeticAtInt64Boundary(t *testing.T) {
	limits := Defaults()
	limits.Uploads = 2
	limits.UploadsPerUser = 2
	limits.StagingBytes = 2 << 40
	limits.MinFreeBytes = math.MaxInt64 - limits.StagingBytes
	require.NoError(t, limits.Validate(1<<40))
	budget, err := NewUploadBudget(limits, 1<<40, func() (Capacity, error) { return Capacity{Bytes: math.MaxInt64, InodesKnown: false}, nil })
	require.NoError(t, err)
	one, err := budget.Acquire(t.Context(), "owner")
	require.NoError(t, err)
	defer one()
	two, err := budget.Acquire(t.Context(), "owner")
	require.NoError(t, err)
	defer two()
	active, bytes := budget.Snapshot()
	require.Equal(t, 2, active)
	require.EqualValues(t, 2<<40, bytes)
	limits.MinFreeBytes++
	require.Error(t, limits.Validate(1<<40))
}
