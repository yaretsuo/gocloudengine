package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"golang.org/x/time/rate"
)

var ErrUploadPassRunning = errors.New("upload reconciliation pass already running")

type UploadReconcileRepository interface {
	DueUploads(context.Context, files.UploadState, files.UploadCandidate, time.Time, int) ([]files.UploadCandidate, error)
	ExpireUpload(context.Context, uuid.UUID, uuid.UUID) (files.UploadState, error)
	DeferExpiredUpload(context.Context, uuid.UUID, uuid.UUID) error
	PrepareUploadCleanup(context.Context, uuid.UUID, uuid.UUID) (files.CleanupTicket, error)
	RecordUploadCleanup(context.Context, files.CleanupTicket, string) error
	DeferUploadCleanup(context.Context, uuid.UUID, uuid.UUID, string) error
	UploadJournalStats(context.Context, time.Duration) (files.UploadJournalStats, error)
}

type UploadCleanupStorage interface {
	Stat(context.Context, string) (storage.ObjectInfo, error)
	DeleteUpload(context.Context, storage.UploadIdentity) error
}

// UploadReconcilePolicy bounds work. Production activates the worker behind the upload
// rollout gate; confirmed-aborted cleanup never collects untracked objects.
// Batch is a TOTAL task budget across expiry and aborted cleanup, not per queue.
type UploadReconcilePolicy struct {
	Batch, Concurrency                                                    int
	RatePerSecond                                                         float64
	PassTimeout, SQLTimeout, IOTimeout, Heartbeat, Interval, OverdueAfter time.Duration
}

type UploadReconcileMetrics struct {
	Leading                                                                                               bool
	Journal                                                                                               files.UploadJournalStats
	SampledAt                                                                                             time.Time
	Passes, PassErrors, Skipped, Attempts, Errors, Expired, Cleanups, ReappearedObjects, LeadershipLosses uint64
	SQLCalls, IOCalls                                                                                     uint64
	SQLLatency, IOLatency, PassLatency                                                                    time.Duration
}

type uploadQueue struct {
	after  files.UploadCandidate
	cutoff time.Time
}
type uploadJob struct {
	candidate files.UploadCandidate
	state     files.UploadState
	started   chan error // Buffered acknowledgement; cancellation cannot block a worker.
}

type UploadReconciler struct {
	db      *sql.DB
	repo    UploadReconcileRepository
	blobs   UploadCleanupStorage
	policy  UploadReconcilePolicy
	log     *slog.Logger
	limiter *rate.Limiter
	running atomic.Bool
	queues  [2]uploadQueue // accessed only by the single active pass
	first   int
	mu      sync.Mutex
	metrics UploadReconcileMetrics
}

func NewUploadReconciler(db *sql.DB, repo UploadReconcileRepository, blobs UploadCleanupStorage, p UploadReconcilePolicy, log *slog.Logger) (*UploadReconciler, error) {
	if db == nil || repo == nil || blobs == nil {
		return nil, fmt.Errorf("invalid upload reconciliation policy/dependencies")
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &UploadReconciler{db: db, repo: repo, blobs: blobs, policy: p, log: log, limiter: rate.NewLimiter(rate.Limit(p.RatePerSecond), 1)}, nil
}

func (r *UploadReconciler) Metrics() UploadReconcileMetrics {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.metrics
}

func (p UploadReconcilePolicy) Validate() error {
	if p.Batch < 2 || p.Concurrency < 1 || p.Concurrency > p.Batch || p.RatePerSecond <= 0 || math.IsNaN(p.RatePerSecond) || math.IsInf(p.RatePerSecond, 0) || p.PassTimeout <= 0 || p.SQLTimeout <= 0 || p.IOTimeout <= 0 || p.Heartbeat <= 0 || p.Heartbeat >= p.PassTimeout || p.Interval <= 0 || p.OverdueAfter <= 0 {
		return fmt.Errorf("invalid upload reconciliation limits")
	}
	return nil
}

// Run is serial, with a delay AFTER each completed pass. A slow pass cannot
// accumulate overlapping ticker work. Separate instances coordinate via PG.
func (r *UploadReconciler) Run(ctx context.Context) {
	var infrastructureFailures int64
	for ctx.Err() == nil {
		before := r.Metrics().Attempts
		err := r.RunOnce(ctx)
		delay := r.policy.Interval
		if err != nil && r.Metrics().Attempts == before {
			delay = files.UploadErrorDelay(infrastructureFailures)
			infrastructureFailures++
		} else {
			infrastructureFailures = 0
		}
		if err != nil && ctx.Err() == nil {
			r.log.Error("upload reconciliation failed", "error", err)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (r *UploadReconciler) sql(ctx context.Context, fn func(context.Context) error) error {
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, r.policy.SQLTimeout)
	defer cancel()
	err := fn(ctx)
	r.mu.Lock()
	r.metrics.SQLCalls++
	r.metrics.SQLLatency += time.Since(started)
	r.mu.Unlock()
	return err
}

// next uses keyset traversal with a fixed DB-time cycle boundary. A failed
// bookkeeping row is visited once per cycle; continuous arrivals cannot extend
// that cycle. The next cycle begins from the oldest due record. No OFFSET/full
// journal materialization and no row locks are used in selection.
func (r *UploadReconciler) next(ctx context.Context, index int, now time.Time) ([]files.UploadCandidate, error) {
	q := &r.queues[index]
	state := files.UploadPending
	if index == 1 {
		state = files.UploadAborted
	}
	if q.cutoff.IsZero() {
		q.cutoff = now
	}
	var rows []files.UploadCandidate
	read := func(ctx context.Context) error {
		var err error
		rows, err = r.repo.DueUploads(ctx, state, q.after, q.cutoff, r.policy.Batch)
		return err
	}
	if err := r.sql(ctx, read); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		q.after = files.UploadCandidate{}
		q.cutoff = now
		if err := r.sql(ctx, read); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

func (r *UploadReconciler) RunOnce(parent context.Context) (err error) {
	if !r.running.CompareAndSwap(false, true) {
		return ErrUploadPassRunning
	}
	defer r.running.Store(false)
	started := time.Now()
	defer func() {
		r.mu.Lock()
		r.metrics.PassLatency += time.Since(started)
		if err != nil {
			r.metrics.PassErrors++
		}
		r.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeoutCause(parent, r.policy.PassTimeout, context.DeadlineExceeded)
	defer cancel()
	var leader *uploadLeader
	err = r.sql(ctx, func(ctx context.Context) error { var e error; leader, e = acquireUploadLeader(ctx, r.db); return e })
	if err != nil {
		return err
	}
	if leader == nil {
		r.mu.Lock()
		r.metrics.Skipped++
		r.mu.Unlock()
		return nil
	}
	defer func() { err = errors.Join(err, leader.close(r.policy.SQLTimeout)) }()
	r.mu.Lock()
	r.metrics.Leading = true
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.metrics.Leading = false; r.mu.Unlock() }()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var now time.Time
	if err = r.sql(ctx, func(ctx context.Context) error { var e error; now, e = leader.check(ctx); return e }); err != nil {
		return err
	}
	// Check the pinned session while SQL/storage tasks execute. Its loss cancels
	// dispatch and cooperative tasks; already-started Delete remains idempotent.
	var heartbeatErr error
	heartbeat := startUploadHeartbeat(ctx, r.policy.Heartbeat, func() {
		// A cancelled pgx query can close the pin asynchronously. Let this
		// check finish under SQLTimeout so close can explicitly unlock it.
		heartbeatErr = r.sql(context.WithoutCancel(ctx), func(ctx context.Context) error { _, e := leader.check(ctx); return e })
		if heartbeatErr != nil {
			r.mu.Lock()
			r.metrics.LeadershipLosses++
			r.metrics.Leading = false
			r.mu.Unlock()
			stop(heartbeatErr)
		}
	})
	// Join before releasing the pinned connection.
	defer func() {
		heartbeat.finish()
		// A real heartbeat failure (or parent deadline) during the join still
		// fails this pass, even if its last journal query already succeeded.
		if cause := context.Cause(ctx); cause != nil {
			err = errors.Join(err, cause)
		}
		if heartbeatErr != nil && !errors.Is(err, heartbeatErr) {
			err = errors.Join(err, heartbeatErr)
		}
	}()
	r.mu.Lock()
	r.metrics.Passes++
	r.mu.Unlock()
	var candidates [2][]files.UploadCandidate
	var errs []error
	for i := range 2 {
		rows, e := r.next(ctx, i, now)
		if e != nil {
			errs = append(errs, e)
		} else {
			candidates[i] = rows
		}
	}
	jobs := make(chan uploadJob)
	results := make(chan error, r.policy.Batch)
	var wg sync.WaitGroup
	for range r.policy.Concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				// Capacity is already reserved by this worker. Waiting in the
				// dispatcher spends a token before a busy worker can accept it,
				// allowing replenished tokens to start later jobs back-to-back.
				e := r.limiter.Wait(ctx)
				if e == nil {
					e = ctx.Err()
				}
				job.started <- e
				if e != nil {
					results <- e
					continue
				}
				results <- r.process(ctx, job)
			}
		}()
	}
	positions := [2]int{}
dispatch:
	for n := 0; n < r.policy.Batch; n++ {
		i := (r.first + n) % 2
		if positions[i] >= len(candidates[i]) {
			i = 1 - i
		}
		if positions[i] >= len(candidates[i]) {
			break
		}
		c := candidates[i][positions[i]]
		state := files.UploadPending
		if i == 1 {
			state = files.UploadAborted
		}
		job := uploadJob{candidate: c, state: state, started: make(chan error, 1)}
		select {
		case jobs <- job:
		case <-ctx.Done():
			break dispatch
		}
		// Only advance selection after the worker actually acquires its token.
		// An unstarted job stays at the head of the next pass; completed failing
		// jobs still advance normally so one bad key cannot starve the tail.
		select {
		case e := <-job.started:
			if e != nil {
				break dispatch
			}
			positions[i]++
			r.queues[i].after = c
		case <-ctx.Done():
			break dispatch
		}
	}
	r.first = 1 - r.first
	close(jobs)
	wg.Wait()
	close(results)
	for e := range results {
		if e != nil {
			errs = append(errs, e)
		}
	}
	if ctx.Err() != nil {
		errs = append(errs, context.Cause(ctx))
		return errors.Join(errs...)
	}
	var stats files.UploadJournalStats
	if e := r.sql(ctx, func(ctx context.Context) error {
		var e error
		stats, e = r.repo.UploadJournalStats(ctx, r.policy.OverdueAfter)
		return e
	}); e != nil {
		errs = append(errs, e)
	} else {
		r.mu.Lock()
		r.metrics.Journal = stats
		r.metrics.SampledAt = time.Now()
		r.mu.Unlock()
	}
	return errors.Join(errs...)
}

func (r *UploadReconciler) process(ctx context.Context, job uploadJob) (err error) {
	c := job.candidate
	r.mu.Lock()
	r.metrics.Attempts++
	r.mu.Unlock()
	defer func() {
		if err != nil {
			err = fmt.Errorf("reconcile upload %s: %w", c.ID, err)
			r.mu.Lock()
			r.metrics.Errors++
			r.mu.Unlock()
		}
	}()
	if job.state == files.UploadPending {
		var state files.UploadState
		err = r.sql(ctx, func(ctx context.Context) error {
			var e error
			state, e = r.repo.ExpireUpload(ctx, c.OwnerID, c.ID)
			return e
		})
		if err != nil {
			bookErr := r.sql(ctx, func(ctx context.Context) error { return r.repo.DeferExpiredUpload(ctx, c.OwnerID, c.ID) })
			return errors.Join(err, bookErr)
		} // Unknown COMMIT: NO storage access.
		if state != files.UploadAborted {
			return nil
		}
		r.mu.Lock()
		r.metrics.Expired++
		r.mu.Unlock()
	}
	var ticket files.CleanupTicket
	err = r.sql(ctx, func(ctx context.Context) error {
		var e error
		ticket, e = r.repo.PrepareUploadCleanup(ctx, c.OwnerID, c.ID)
		return e
	})
	if err != nil {
		// Scheduling an error retry is not authorization to delete. If DB is
		// unavailable too, the traversal cursor still advances to other keys.
		e := r.sql(ctx, func(ctx context.Context) error {
			return r.repo.DeferUploadCleanup(ctx, c.OwnerID, c.ID, "confirmation")
		})
		return errors.Join(err, e)
	}
	if ticket.OwnerID != c.OwnerID || ticket.Identity.OperationID != c.ID {
		return fmt.Errorf("cleanup identity mismatch")
	}
	if err := storage.ValidateKey(ticket.Identity.Key); err != nil {
		return err
	}
	ioStarted := time.Now()
	ioCtx, stop := context.WithTimeout(ctx, r.policy.IOTimeout)
	_, statErr := r.blobs.Stat(ioCtx, ticket.Identity.Key)
	if statErr == nil && ticket.Rechecks > 0 {
		r.mu.Lock()
		r.metrics.ReappearedObjects++
		r.mu.Unlock()
	}
	if statErr != nil && !errors.Is(statErr, storage.ErrNotFound) {
		err = statErr
	} else if ioCtx.Err() != nil {
		err = ioCtx.Err()
	} else {
		err = deleteConfirmedUpload(ioCtx, r.blobs, ticket)
	}
	stop()
	r.mu.Lock()
	r.metrics.IOCalls++
	r.metrics.IOLatency += time.Since(ioStarted)
	if err == nil {
		r.metrics.Cleanups++
	}
	r.mu.Unlock()
	code := ""
	if err != nil {
		code = "storage"
	}
	// Never hold an owner/operation transaction across the I/O above.
	bookErr := r.sql(ctx, func(ctx context.Context) error { return r.repo.RecordUploadCleanup(ctx, ticket, code) })
	return errors.Join(err, bookErr)
}
