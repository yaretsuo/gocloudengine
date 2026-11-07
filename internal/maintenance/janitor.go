package maintenance

import (
	"context"
	"errors"
	"log/slog"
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
	Files     int64
	Folders   int64
	Shares    int64
	Tokens    int64
	TempFiles int64
}

func (s Stats) Any() bool {
	return s.Files+s.Folders+s.Shares+s.Tokens+s.TempFiles > 0
}

// TokenCleaner is satisfied by the auth token store.
type TokenCleaner interface {
	DeleteExpired(ctx context.Context, before time.Time) (int64, error)
}

type Service struct {
	store       Store
	tx          database.Transactor
	storage     storage.Storage
	tokens      TokenCleaner
	retention   time.Duration
	batch       int
	now         func() time.Time
	log         *slog.Logger
	lastAttempt atomic.Int64
	lastSuccess atomic.Int64
	passErrors  atomic.Uint64
}

func (s *Service) Diagnostics() (attempt, success int64, failures uint64) {
	return s.lastAttempt.Load(), s.lastSuccess.Load(), s.passErrors.Load()
}

func New(store Store, tx database.Transactor, blobs storage.Storage, tokens TokenCleaner, retention time.Duration, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		store:     store,
		tx:        tx,
		storage:   blobs,
		tokens:    tokens,
		retention: retention,
		batch:     defaultBatch,
		now:       time.Now,
		log:       log,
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
	now := s.now()
	cutoff := now.Add(-s.retention)

	var (
		stats Stats
		errs  []error
	)

	files, err := s.purgeFiles(ctx, cutoff)
	stats.Files = files
	if err != nil {
		errs = append(errs, err)
	}

	folders, err := s.purgeFolders(ctx, cutoff)
	stats.Folders = folders
	if err != nil {
		errs = append(errs, err)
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

	return stats, errors.Join(errs...)
}

// purgeFiles deletes the object first and the row second. A failed object
// deletion leaves the row for the next run; object deletion is idempotent.
func (s *Service) purgeFiles(ctx context.Context, cutoff time.Time) (int64, error) {
	var total int64
	for {
		var (
			selected int
			deleted  int
		)
		err := s.tx.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
			store := s.store.WithTx(q)
			files, err := store.ExpiredFiles(ctx, cutoff, s.batch)
			if err != nil {
				return err
			}
			selected = len(files)
			for _, f := range files {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := s.storage.Delete(ctx, f.StorageKey); err != nil {
					s.log.Warn("janitor: object delete failed; keeping row for retry",
						"file_id", f.ID, "storage_key", f.StorageKey, "error", err)
					continue
				}
				if err := store.DeleteFile(ctx, f.ID); err != nil {
					return err
				}
				deleted++
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		total += int64(deleted)

		// Stop when the batch was not full, or when nothing could be removed
		// (e.g. every object delete failed) to avoid spinning forever.
		if selected < s.batch || deleted == 0 {
			return total, nil
		}
	}
}

func (s *Service) purgeFolders(ctx context.Context, cutoff time.Time) (int64, error) {
	var total int64
	for {
		n, err := s.store.DeleteEmptyFolders(ctx, cutoff, s.batch)
		if err != nil {
			return total, err
		}
		total += n
		if n < int64(s.batch) {
			return total, nil
		}
	}
}
