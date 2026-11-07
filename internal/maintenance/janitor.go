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
)

// Stats reports what one pass removed.
type Stats struct {
	Files                                        int64
	Folders                                      int64
	Shares                                       int64
	Tokens                                       int64
	TempFiles                                    int64
	FileAttempts, FolderAttempts, VictimFailures int64
	BudgetExhausted                              bool
}

func (s Stats) Any() bool {
	return s.Files+s.Folders+s.Shares+s.Tokens+s.TempFiles > 0
}

// TokenCleaner is satisfied by the auth token store.
type TokenCleaner interface {
	DeleteExpired(ctx context.Context, before time.Time) (int64, error)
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
	retention                                                  time.Duration
	batch                                                      int
	now                                                        func() time.Time
	log                                                        *slog.Logger
	lastAttempt                                                atomic.Int64
	lastSuccess                                                atomic.Int64
	passErrors                                                 atomic.Uint64
	fileAttempts, folderAttempts, victimFailures, budgetPasses atomic.Uint64
	backlogLag                                                 atomic.Int64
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
		fileBudget: 1000, folderBudget: 1000,
		now: time.Now,
		log: log,
	}
}

// Run performs an immediate pass and then one pass per interval until ctx is
// cancelled. Failures are logged, never fatal: the next tick retries.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	s.runOnceLogged(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runOnceLogged(ctx)
		}
	}
}

func (s *Service) runOnceLogged(ctx context.Context) {
	s.lastAttempt.Store(time.Now().Unix())
	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()

	stats, err := s.RunOnce(runCtx)
	if err != nil {
		s.passErrors.Add(1)
		s.log.Error("janitor pass failed", "error", err, "stats", stats)
		return
	}
	s.lastSuccess.Store(time.Now().Unix())
	if stats.Any() {
		s.log.Info("janitor pass",
			"files", stats.Files,
			"folders", stats.Folders,
			"shares", stats.Shares,
			"tokens", stats.Tokens,
			"temp_files", stats.TempFiles,
		)
	}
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
	return stats, errors.Join(errs...)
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
			removed := false
			victimCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			err := s.tx.WithTx(victimCtx, func(ctx context.Context, q database.Querier) error {
				store := s.store.WithTx(q)
				if q != nil {
					if _, e := q.ExecContext(ctx, `SET TRANSACTION ISOLATION LEVEL READ COMMITTED`); e != nil {
						return e
					}
				}
				if err := store.LockOwner(ctx, victim.OwnerID); err != nil {
					return err
				}
				if folders {
					var e error
					removed, e = store.DeleteEmptyFolder(ctx, victim, *sweep)
					return e
				}
				key, exists, e := store.LockedExpiredFile(ctx, victim, *sweep)
				if e != nil || !exists {
					return e
				}
				// Metadata stays until durable deletion succeeds. Unknown SQL COMMIT is
				// safe: an old trash row may remain, and idempotent Delete retries it.
				if e := s.storage.Delete(ctx, key); e != nil {
					return e
				}
				if e := store.DeleteFile(ctx, victim.ID); e != nil {
					return e
				}
				removed = true
				return nil
			})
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
