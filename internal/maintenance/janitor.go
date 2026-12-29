package maintenance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

const (
	defaultBatch = 100
	runTimeout   = 10 * time.Minute
	wakeDelay    = 2 * time.Second

	// DefaultAuditRetention keeps administrative audit events for 90 days.
	DefaultAuditRetention = 2160 * time.Hour
	adminCleanupBatch     = 1000
)

// Stats reports what one pass removed.
type Stats struct {
	Versions                                     int64
	Files                                        int64
	Folders                                      int64
	Shares                                       int64
	Tokens                                       int64
	TempFiles                                    int64
	AuditEvents, Confirmations                   int64
	FileAttempts, FolderAttempts, VictimFailures int64
	BudgetExhausted                              bool
}

func (s Stats) Any() bool {
	return s.Versions+s.Files+s.Folders+s.Shares+s.Tokens+s.TempFiles+s.AuditEvents+s.Confirmations > 0
}

// TokenCleaner is satisfied by the auth token store.
type TokenCleaner interface {
	DeleteExpired(ctx context.Context, before time.Time) (int64, error)
}

// AdminCleaner runs one bounded cleanup per administrative table.
type AdminCleaner interface {
	PruneAudit(context.Context, time.Duration, int) (int64, error)
	PruneExpired(context.Context, int) (int64, error)
}

type Service struct {
	mu                                                         sync.Mutex
	fileAfter, folderAfter                                     *VictimCursor
	fileCutoff, folderCutoff                                   time.Time
	folderProgress                                             bool
	fileBudget, folderBudget                                   int
	store                                                      Store
	tx                                                         database.Transactor
	storage                                                    storage.Storage
	tokens                                                     TokenCleaner
	admin                                                      AdminCleaner
	deletion                                                   *accountDeletion
	auditRetention                                             time.Duration
	retention                                                  time.Duration
	batch                                                      int
	wake                                                       chan struct{}
	now                                                        func() time.Time
	log                                                        *slog.Logger
	lastAttempt                                                atomic.Int64
	lastSuccess                                                atomic.Int64
	passErrors                                                 atomic.Uint64
	fileAttempts, folderAttempts, victimFailures, budgetPasses atomic.Uint64
	backlogLag                                                 atomic.Int64
}

// WithAdminCleanup configures the existing worker before it starts.
func (s *Service) WithAdminCleanup(cleaner AdminCleaner, retention time.Duration) *Service {
	if retention == 0 {
		retention = DefaultAuditRetention
	}
	s.admin, s.auditRetention = cleaner, retention
	return s
}

func (s *Service) Diagnostics() (attempt, success int64, failures uint64) {
	return s.lastAttempt.Load(), s.lastSuccess.Load(), s.passErrors.Load()
}

func (s *Service) Metrics() map[string]float64 {
	return map[string]float64{
		"janitor_file_attempts_total": float64(s.fileAttempts.Load()), "janitor_folder_attempts_total": float64(s.folderAttempts.Load()),
		"janitor_victim_failures_total": float64(s.victimFailures.Load()), "janitor_budget_exhausted_total": float64(s.budgetPasses.Load()),
		"janitor_retention_backlog_lag_seconds": float64(s.backlogLag.Load()) / float64(time.Second),
	}
}

func New(store Store, tx database.Transactor, blobs storage.Storage, tokens TokenCleaner, retention time.Duration, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		store:      store,
		tx:         tx,
		storage:    blobs,
		tokens:     tokens,
		retention:  retention,
		batch:      defaultBatch,
		wake:       make(chan struct{}, 1),
		fileBudget: 1000, folderBudget: 1000,
		now: time.Now,
		log: log,
	}
}

// Wake coalesces requests after their purge fences have committed.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run handles retention and explicit purge requests with the same bounded worker.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var deletionTicks <-chan time.Time
	if s.deletion != nil {
		t := time.NewTicker(deletionInterval)
		defer t.Stop()
		deletionTicks = t.C
	}
	var next <-chan time.Time
	schedule := func() {
		if next == nil {
			next = time.After(wakeDelay)
		}
	}
	retries := 2
	run := func() {
		stats := s.runOnceLogged(ctx)
		queryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		pending, err := s.store.EarlyPurgePending(queryCtx, s.now().Add(-s.retention))
		cancel()
		if err != nil || !pending {
			return
		}
		if stats.Versions+stats.Files+stats.Folders > 0 {
			schedule()
		} else if retries > 0 {
			retries--
			schedule()
		}
	}
	run()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		case <-deletionTicks:
			if s.mu.TryLock() {
				err := s.runAccountDeletion(ctx)
				s.mu.Unlock()
				if err != nil {
					s.log.Warn("account deletion cleanup deferred", "error", err)
				}
			}
		case <-s.wake:
			retries = 2
			schedule()
		case <-next:
			next = nil
			run()
		}
	}
}

func (s *Service) runOnceLogged(ctx context.Context) Stats {
	s.lastAttempt.Store(time.Now().Unix())
	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()

	stats, err := s.RunOnce(runCtx)
	if err != nil {
		s.passErrors.Add(1)
		s.log.Error("janitor pass failed", "error", err, "stats", stats)
		return stats
	}
	s.lastSuccess.Store(time.Now().Unix())
	if stats.Any() {
		s.log.Info("janitor pass",
			"files", stats.Files,
			"versions", stats.Versions,
			"folders", stats.Folders,
			"shares", stats.Shares,
			"tokens", stats.Tokens,
			"temp_files", stats.TempFiles,
			"audit_events", stats.AuditEvents,
			"confirmations", stats.Confirmations,
		)
	}
	return stats
}

// RunOnce executes every cleanup step. One failing step does not prevent the
// others from running; the errors are joined.
func (s *Service) RunOnce(ctx context.Context) (Stats, error) {
	if !s.mu.TryLock() {
		return Stats{}, fmt.Errorf("janitor pass already running")
	}
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return Stats{}, err
	}
	now := s.now()
	cutoff := now.Add(-s.retention)

	var (
		stats Stats
		errs  []error
	)

	defer func() {
		s.fileAttempts.Add(uint64(stats.FileAttempts))
		s.folderAttempts.Add(uint64(stats.FolderAttempts))
		s.victimFailures.Add(uint64(stats.VictimFailures))
		if stats.BudgetExhausted {
			s.budgetPasses.Add(1)
		}
	}()
	if err := s.runAccountDeletion(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := s.purgeVersions(ctx, &stats); err != nil {
		errs = append(errs, err)
	}
	files, err := s.purgeFiles(ctx, cutoff, &stats)
	stats.Files = files
	if err != nil {
		errs = append(errs, err)
	}

	if ctx.Err() != nil {
		return stats, errors.Join(append(errs, ctx.Err())...)
	}
	folders, err := s.purgeFolders(ctx, cutoff, &stats)
	stats.Folders = folders
	if err != nil {
		errs = append(errs, err)
	}

	if ctx.Err() != nil {
		return stats, errors.Join(append(errs, ctx.Err())...)
	}
	if n, err := s.store.DeleteExpiredShares(ctx, now); err != nil {
		errs = append(errs, err)
	} else {
		stats.Shares = n
	}

	if s.tokens != nil {
		if n, err := s.tokens.DeleteExpired(ctx, now); err != nil {
			errs = append(errs, err)
		} else {
			stats.Tokens = n
		}
	}

	// Age alone cannot distinguish an abandoned temp file from a slow active
	// upload. Leave staging intact until operation-based cleanup is available.

	queryCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	if oldest, e := s.store.OldestTrash(queryCtx, cutoff); e != nil {
		errs = append(errs, e)
	} else if oldest != nil {
		s.backlogLag.Store(int64(max(time.Duration(0), cutoff.Sub(*oldest))))
	} else {
		s.backlogLag.Store(0)
	}
	stop()
	if s.admin != nil && ctx.Err() == nil {
		if err := s.pruneAdministration(ctx, &stats); err != nil {
			errs = append(errs, err)
		}
	}
	return stats, errors.Join(errs...)
}

func (s *Service) pruneAdministration(ctx context.Context, stats *Stats) error {
	queryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	removed, auditErr := s.admin.PruneAudit(queryCtx, s.auditRetention, adminCleanupBatch)
	cancel()
	stats.AuditEvents = removed
	if ctx.Err() != nil {
		return errors.Join(auditErr, ctx.Err())
	}

	queryCtx, cancel = context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	removed, confirmationsErr := s.admin.PruneExpired(queryCtx, adminCleanupBatch)
	stats.Confirmations = removed
	return errors.Join(auditErr, confirmationsErr)
}

// Cursor progress survives bounded passes in this process. A fixed sweep cutoff
// excludes newly aging trash until the round ends; restart only repeats work.
func (s *Service) purgeFiles(ctx context.Context, cutoff time.Time, stats *Stats) (int64, error) {
	return s.purge(ctx, cutoff, stats, false)
}
func (s *Service) purgeFolders(ctx context.Context, cutoff time.Time, stats *Stats) (int64, error) {
	return s.purge(ctx, cutoff, stats, true)
}
func (s *Service) purge(ctx context.Context, cutoff time.Time, stats *Stats, folders bool) (int64, error) {
	after, sweep, budget := &s.fileAfter, &s.fileCutoff, s.fileBudget
	if folders {
		after, sweep, budget = &s.folderAfter, &s.folderCutoff, s.folderBudget
	}
	if sweep.IsZero() {
		*sweep = cutoff
	}
	var total int64
	var failures []error
	for remaining := budget; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return total, errors.Join(append(failures, err)...)
		}
		queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var victims []FileRef
		var err error
		if folders {
			victims, err = s.store.ExpiredFolders(queryCtx, *sweep, *after, min(s.batch, remaining))
		} else {
			victims, err = s.store.ExpiredFiles(queryCtx, *sweep, *after, min(s.batch, remaining))
		}
		cancel()
		if err != nil {
			return total, errors.Join(append(failures, err)...)
		}
		if len(victims) == 0 {
			*after = nil
			if folders && s.folderProgress {
				s.folderProgress = false
				continue
			} // discover newly exposed parents
			*sweep = time.Time{}
			return total, errors.Join(failures...)
		}
		for _, victim := range victims {
			remaining--
			if folders {
				stats.FolderAttempts++
			} else {
				stats.FileAttempts++
			}
			victimCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			removed, err := s.purgeVictim(victimCtx, victim, *sweep, folders)
			stop()
			position := VictimCursor{victim.DeletedAt, victim.ID}
			*after = &position
			if err != nil {
				stats.VictimFailures++
				if len(failures) < 8 {
					failures = append(failures, fmt.Errorf("purge victim %s: %w", victim.ID, err))
				}
				s.log.Warn("janitor victim deferred", "id", victim.ID, "folder", folders)
				continue
			}
			if removed {
				total++
				if folders {
					s.folderProgress = true
				}
			}
		}
	}
	stats.BudgetExhausted = true
	return total, errors.Join(failures...)
}

// Keep the owner-first lock and read-committed victim recheck for each SQL
// transaction. PostgreSQL releases these locks even after process termination.
func (s *Service) withLockedOwner(ctx context.Context, victim FileRef, fn func(context.Context, Store) error) error {
	return s.tx.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.store.WithTx(q)
		if q != nil {
			if _, err := q.ExecContext(ctx, `SET TRANSACTION ISOLATION LEVEL READ COMMITTED`); err != nil {
				return err
			}
		}
		if err := store.LockOwner(ctx, victim.OwnerID); err != nil {
			return err
		}
		return fn(ctx, store)
	})
}

func (s *Service) purgeVictim(ctx context.Context, victim FileRef, cutoff time.Time, folder bool) (bool, error) {
	if folder {
		var removed bool
		err := s.withLockedOwner(ctx, victim, func(ctx context.Context, store Store) error {
			var err error
			removed, err = store.DeleteEmptyFolder(ctx, victim, cutoff)
			return err
		})
		return removed, err
	}

	var claimed bool
	err := s.withLockedOwner(ctx, victim, func(ctx context.Context, store Store) error {
		var err error
		claimed, err = store.ClaimExpiredFile(ctx, victim, cutoff)
		return err
	})
	if err != nil || !claimed {
		return false, err
	}

	// A definite SQL commit of the fence precedes filesystem I/O. If unlink
	// fails or the following SQL transaction aborts, restoration still sees
	// the fence, and the next janitor can retry the idempotent unlink.
	var removed bool
	err = s.withLockedOwner(ctx, victim, func(ctx context.Context, store Store) error {
		key, exists, err := store.LockedExpiredFile(ctx, victim, cutoff)
		if err != nil || !exists {
			return err
		}
		keys, err := store.HistoryKeys(ctx, victim)
		if err != nil {
			return err
		}
		for _, historical := range keys {
			if err := s.storage.Delete(ctx, historical); err != nil {
				return err
			}
		}
		if err := s.storage.Delete(ctx, key); err != nil {
			return err
		}
		if err := store.DeleteFile(ctx, victim.ID); err != nil {
			return err
		}
		removed = true
		return nil
	})
	return removed, err
}
