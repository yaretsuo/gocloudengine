//go:build integration

package integration

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

// Isolated schemas prevent old fixtures/different Local roots from influencing
// global queue order. The coordinator advisory lock is still database-wide.
type recoveryFixture struct {
	db        *sql.DB
	dsn, root string
	repo      *files.UploadOperations
	blobs     *storage.Local
	owner     uuid.UUID
}

func newRecoveryFixture(t testing.TB) *recoveryFixture {
	t.Helper()
	schema := "recovery_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err := testDB.Exec(`CREATE SCHEMA ` + schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, err := testDB.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); require.NoError(t, err) })
	u, err := url.Parse(testDSN)
	require.NoError(t, err)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := database.Open(t.Context(), u.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, database.Up(t.Context(), db))
	root := t.TempDir()
	blobs, err := storage.NewLocal(root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, blobs.Close()) })
	owner := uuid.New()
	_, err = db.Exec(`INSERT INTO users(id,email,password_hash,quota_bytes) VALUES($1,$2,'test',5368709120)`, owner, owner.String()+"@test.invalid")
	require.NoError(t, err)
	return &recoveryFixture{db, u.String(), root, files.NewUploadOperations(db), blobs, owner}
}

func (s *recoveryFixture) intent(t testing.TB, ttl time.Duration) files.UploadOperation {
	t.Helper()
	id := uuid.New()
	var op files.UploadOperation
	require.NoError(t, s.repo.WithTx(t.Context(), s.owner, id, func(tx *files.UploadOperationTx) error {
		var err error
		op, err = tx.Create(files.UploadIntent{FileID: uuid.New(), StorageKey: storage.NewKey(), Name: "recover.txt", TTL: ttl})
		return err
	}))
	return op
}

func (s *recoveryFixture) aborted(t testing.TB) files.UploadOperation {
	t.Helper()
	op := s.intent(t, time.Hour)
	require.NoError(t, s.repo.WithTx(t.Context(), s.owner, op.ID, func(tx *files.UploadOperationTx) error { _, err := tx.Abort("cancelled", false); return err }))
	return op
}

func (s *recoveryFixture) put(t testing.TB, op files.UploadOperation) {
	t.Helper()
	_, err := s.blobs.PutUpload(t.Context(), storage.UploadIdentity{OperationID: op.ID, Key: op.StorageKey}, strings.NewReader("payload"))
	require.NoError(t, err)
}

func recoveryPolicy() maintenance.UploadReconcilePolicy {
	return maintenance.UploadReconcilePolicy{Batch: 10, Concurrency: 2, RatePerSecond: 1000, PassTimeout: 15 * time.Second, SQLTimeout: 3 * time.Second, IOTimeout: 3 * time.Second, Heartbeat: 50 * time.Millisecond, Interval: time.Second, OverdueAfter: time.Minute}
}

func (s *recoveryFixture) worker(t testing.TB, repo maintenance.UploadReconcileRepository, blobs maintenance.UploadCleanupStorage, p maintenance.UploadReconcilePolicy) *maintenance.UploadReconciler {
	t.Helper()
	w, err := maintenance.NewUploadReconciler(s.db, repo, blobs, p, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	return w
}

func (s *recoveryFixture) due(t testing.TB, id uuid.UUID) {
	t.Helper()
	_, err := s.db.Exec(`UPDATE upload_operations SET cleanup_next_at=clock_timestamp()-interval '1 second' WHERE id=$1`, id)
	require.NoError(t, err)
}

func (s *recoveryFixture) state(t testing.TB, op files.UploadOperation, want files.UploadState, present bool) {
	t.Helper()
	var state files.UploadState
	require.NoError(t, s.db.QueryRow(`SELECT state FROM upload_operations WHERE id=$1`, op.ID).Scan(&state))
	require.Equal(t, want, state)
	var n int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM files WHERE upload_operation_id=$1`, op.ID).Scan(&n))
	if want != files.UploadCommitted {
		require.Zero(t, n)
	} else {
		require.Equal(t, 1, n)
		var fileID, owner uuid.UUID
		var key string
		var size int64
		var hash []byte
		require.NoError(t, s.db.QueryRow(`SELECT id,owner_id,storage_key,size,sha256 FROM files WHERE upload_operation_id=$1`, op.ID).Scan(&fileID, &owner, &key, &size, &hash))
		require.Equal(t, op.FileID, fileID)
		require.Equal(t, s.owner, owner)
		require.Equal(t, op.StorageKey, key)
		require.Equal(t, int64(7), size)
		sum := sha256.Sum256([]byte("payload"))
		require.Equal(t, sum[:], hash)
	}
	b, _, err := s.blobs.Open(t.Context(), op.StorageKey)
	if !present {
		require.ErrorIs(t, err, storage.ErrNotFound)
		return
	}
	require.NoError(t, err)
	defer b.Close()
	data, err := io.ReadAll(b)
	require.NoError(t, err)
	require.Equal(t, []byte("payload"), data)
}

func TestUploadJournalStatsAndDueCursor(t *testing.T) {
	f := newRecoveryFixture(t)
	var cutoff time.Time
	require.NoError(t, f.db.QueryRow("SELECT clock_timestamp()-interval '2 hours'").Scan(&cutoff))
	// Each queue has three tied candidates at the inclusive cutoff. A fourth
	// pending intent has expired but is in backoff. Its expiry still counts
	// towards backlog and lag, unlike its effective scheduling time.
	for i := 10; i >= 1; i-- {
		_, err := f.db.Exec(`INSERT INTO upload_operations
			(id,owner_id,file_id,storage_key,name,state,created_at,updated_at,expires_at,
			 completed_at,failure_code,cleanup_next_at,reconcile_next_at,reserved_bytes,disk_reserved_bytes)
			VALUES ($1,$2,$3,$4,'queue',CASE WHEN $5<=5 THEN 'pending' ELSE 'aborted' END,
			 $6::timestamptz-interval '1 day',$6,
			 CASE WHEN $5=5 THEN $6::timestamptz+interval '1 day' ELSE $6 END,
			 CASE WHEN $5>5 THEN $6::timestamptz END,CASE WHEN $5>5 THEN 'test' END,
			 CASE WHEN $5>8 THEN $6::timestamptz+interval '1 day' WHEN $5>5 THEN $6 END,
			 CASE WHEN $5=4 THEN $6::timestamptz+interval '1 day' END,
			 CASE WHEN $5<=5 THEN 10 ELSE 0 END,10)`,
			uuid.UUID{15: byte(i)}, f.owner, uuid.New(), storage.NewKey(), i, cutoff)
		require.NoError(t, err)
	}
	stats, err := f.repo.UploadJournalStats(t.Context(), time.Hour)
	require.NoError(t, err)
	require.EqualValues(t, 10, stats.Rows)
	require.EqualValues(t, 5, stats.Pending)
	require.EqualValues(t, 5, stats.Aborted)
	require.Zero(t, stats.Committed)
	require.EqualValues(t, 4, stats.PendingDue)
	require.EqualValues(t, 3, stats.CleanupDue)
	require.EqualValues(t, 7, stats.Overdue)
	require.EqualValues(t, 50, stats.ReservedBytes)
	require.EqualValues(t, 100, stats.DiskReservedBytes)
	require.GreaterOrEqual(t, stats.PendingLag, 2*time.Hour)
	require.Equal(t, stats.PendingLag, stats.CleanupLag)
	for _, state := range []files.UploadState{files.UploadPending, files.UploadAborted} {
		first := byte(1)
		if state == files.UploadAborted {
			first = 6
		}
		var after files.UploadCandidate
		for _, count := range []int{2, 1, 0} {
			page, err := f.repo.DueUploads(t.Context(), state, after, cutoff, 2)
			require.NoError(t, err)
			require.Len(t, page, count)
			for _, row := range page {
				require.Equal(t, uuid.UUID{15: first}, row.ID)
				require.Equal(t, f.owner, row.OwnerID)
				require.True(t, row.Due.Equal(cutoff))
				after = row
				first++
			}
		}
	}
}

func TestUploadReconcilerMissingRechecksAndLateWriter(t *testing.T) {
	s := newRecoveryFixture(t)
	op := s.aborted(t)
	w := s.worker(t, s.repo, s.blobs, recoveryPolicy())
	// This outstanding writer was admitted earlier but delayed before creating
	// its temp. No lease/expiry can fence its eventual filesystem publication.
	release := make(chan struct{})
	published := make(chan error, 1)
	go func() {
		<-release
		_, err := s.blobs.PutUpload(t.Context(), storage.UploadIdentity{OperationID: op.ID, Key: op.StorageKey}, strings.NewReader("payload"))
		published <- err
	}()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	for i, delay := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute} {
		s.due(t, op.ID)
		require.NoError(t, w.RunOnce(t.Context()))
		var attempts, rechecks int
		var delta float64
		require.NoError(t, s.db.QueryRow(`SELECT cleanup_attempts,cleanup_rechecks,extract(epoch FROM cleanup_next_at-last_checked_at) FROM upload_operations WHERE id=$1`, op.ID).Scan(&attempts, &rechecks, &delta))
		require.Equal(t, i+1, attempts)
		require.Equal(t, i+1, rechecks)
		require.InDelta(t, delay.Seconds(), delta, 0.1)
		s.state(t, op, files.UploadAborted, false)
	}
	close(release)
	require.NoError(t, <-published)
	s.state(t, op, files.UploadAborted, true)
	err := s.repo.WithTx(t.Context(), s.owner, op.ID, func(tx *files.UploadOperationTx) error { _, err := tx.Finalize(operationContent()); return err })
	require.ErrorIs(t, err, files.ErrUploadTerminal)
	s.due(t, op.ID)
	require.NoError(t, w.RunOnce(t.Context()))
	s.state(t, op, files.UploadAborted, false)
	require.Equal(t, uint64(1), w.Metrics().ReappearedObjects)
	require.Equal(t, int64(1), w.Metrics().Journal.Rows)
	require.Positive(t, w.Metrics().Journal.Bytes)
	// A restarted worker retains the SQL tombstone/recheck schedule.
	s.due(t, op.ID)
	require.NoError(t, s.worker(t, s.repo, s.blobs, recoveryPolicy()).RunOnce(t.Context()))
	var rechecks int
	var delta float64
	require.NoError(t, s.db.QueryRow(`SELECT cleanup_rechecks,extract(epoch FROM cleanup_next_at-last_checked_at) FROM upload_operations WHERE id=$1`, op.ID).Scan(&rechecks, &delta))
	require.Equal(t, 5, rechecks)
	require.InDelta(t, 86400, delta, 0.1)
}

type recoveryFaultRepo struct {
	maintenance.UploadReconcileRepository
	expire  func(context.Context, uuid.UUID, uuid.UUID) (files.UploadState, error)
	prepare func(context.Context, uuid.UUID, uuid.UUID) (files.CleanupTicket, error)
	record  func(context.Context, files.CleanupTicket, string) error
}

func (r recoveryFaultRepo) ExpireUpload(ctx context.Context, o, id uuid.UUID) (files.UploadState, error) {
	if r.expire != nil {
		return r.expire(ctx, o, id)
	}
	return r.UploadReconcileRepository.ExpireUpload(ctx, o, id)
}
func (r recoveryFaultRepo) PrepareUploadCleanup(ctx context.Context, o, id uuid.UUID) (files.CleanupTicket, error) {
	if r.prepare != nil {
		return r.prepare(ctx, o, id)
	}
	return r.UploadReconcileRepository.PrepareUploadCleanup(ctx, o, id)
}
func (r recoveryFaultRepo) RecordUploadCleanup(ctx context.Context, ticket files.CleanupTicket, code string) error {
	if r.record != nil {
		return r.record(ctx, ticket, code)
	}
	return r.UploadReconcileRepository.RecordUploadCleanup(ctx, ticket, code)
}

type recoveryStore struct {
	maintenance.UploadCleanupStorage
	remove func(context.Context, storage.UploadIdentity) error
	calls  atomic.Int32
	stats  atomic.Int32
}

func (s *recoveryStore) Stat(ctx context.Context, key string) (storage.ObjectInfo, error) {
	s.stats.Add(1)
	return s.UploadCleanupStorage.Stat(ctx, key)
}

func (s *recoveryStore) DeleteUpload(ctx context.Context, id storage.UploadIdentity) error {
	s.calls.Add(1)
	if s.remove != nil {
		return s.remove(ctx, id)
	}
	return s.UploadCleanupStorage.DeleteUpload(ctx, id)
}

func TestUploadReconcilerUnknownCommit(t *testing.T) {
	for _, phase := range []string{"expiry", "confirmation", "bookkeeping", "bookkeeping_rollback"} {
		t.Run(phase, func(t *testing.T) {
			s := newRecoveryFixture(t)
			var op files.UploadOperation
			if phase == "expiry" {
				op = s.intent(t, time.Millisecond)
				waitRecoveryExpiry(t, s.db, op.ExpiresAt)
			} else {
				op = s.aborted(t)
			}
			s.put(t, op)
			repo := recoveryFaultRepo{UploadReconcileRepository: s.repo}
			switch phase {
			case "expiry":
				repo.expire = func(ctx context.Context, o, id uuid.UUID) (files.UploadState, error) {
					state, err := s.repo.ExpireUpload(ctx, o, id)
					if err == nil {
						err = io.ErrUnexpectedEOF
					}
					return state, err
				}
			case "confirmation":
				repo.prepare = func(ctx context.Context, o, id uuid.UUID) (files.CleanupTicket, error) {
					ticket, err := s.repo.PrepareUploadCleanup(ctx, o, id)
					if err == nil {
						err = io.ErrUnexpectedEOF
					}
					return ticket, err
				}
			case "bookkeeping":
				repo.record = func(ctx context.Context, ticket files.CleanupTicket, code string) error {
					if err := s.repo.RecordUploadCleanup(ctx, ticket, code); err != nil {
						return err
					}
					return io.ErrUnexpectedEOF
				}
			case "bookkeeping_rollback":
				repo.record = func(context.Context, files.CleanupTicket, string) error { return io.ErrUnexpectedEOF }
			}
			spy := &recoveryStore{UploadCleanupStorage: s.blobs}
			err := s.worker(t, repo, spy, recoveryPolicy()).RunOnce(t.Context())
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			if strings.HasPrefix(phase, "bookkeeping") {
				require.Equal(t, int32(1), spy.calls.Load())
				s.state(t, op, files.UploadAborted, false)
			} else {
				require.Zero(t, spy.calls.Load())
				s.state(t, op, files.UploadAborted, true)
			}
			// Faults hide REAL executor transaction results, not PostgreSQL packets.
			s.due(t, op.ID)
			require.NoError(t, s.worker(t, s.repo, s.blobs, recoveryPolicy()).RunOnce(t.Context()))
			s.state(t, op, files.UploadAborted, false)
		})
	}
}

func waitRecoveryExpiry(t testing.TB, db *sql.DB, expiry time.Time) {
	t.Helper()
	require.Eventually(t, func() bool {
		var yes bool
		return db.QueryRow(`SELECT clock_timestamp()>=$1`, expiry).Scan(&yes) == nil && yes
	}, 5*time.Second, 5*time.Millisecond)
}

func TestUploadReconcilerBackoffFailureAndStarvation(t *testing.T) {
	s := newRecoveryFixture(t)
	bad := s.aborted(t)
	s.put(t, bad)
	for range 8 {
		op := s.aborted(t)
		s.put(t, op)
	}
	spy := &recoveryStore{UploadCleanupStorage: s.blobs, remove: func(ctx context.Context, id storage.UploadIdentity) error {
		if id.OperationID == bad.ID {
			return errors.New("persistent Delete failure")
		}
		return s.blobs.DeleteUpload(ctx, id)
	}}
	policy := recoveryPolicy()
	policy.Batch = 2
	policy.Concurrency = 1
	w := s.worker(t, s.repo, spy, policy)
	require.Error(t, w.RunOnce(t.Context()))
	var failures int
	var delta float64
	require.NoError(t, s.db.QueryRow(`SELECT cleanup_failures,extract(epoch FROM cleanup_next_at-last_checked_at) FROM upload_operations WHERE id=$1`, bad.ID).Scan(&failures, &delta))
	require.Equal(t, 1, failures)
	require.InDelta(t, 60, delta, 0.1)
	for range 5 {
		require.NoError(t, w.RunOnce(t.Context()))
	}
	var remaining int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM upload_operations WHERE cleanup_rechecks=0 AND id<>$1`, bad.ID).Scan(&remaining))
	require.Zero(t, remaining)
	for range 7 {
		s.due(t, bad.ID)
		require.Error(t, w.RunOnce(t.Context()))
	}
	require.NoError(t, s.db.QueryRow(`SELECT extract(epoch FROM cleanup_next_at-last_checked_at) FROM upload_operations WHERE id=$1`, bad.ID).Scan(&delta))
	require.InDelta(t, 3600, delta, 0.1)
	// SQL bookkeeping that cannot advance ONE key must not poison every batch.
	for range 5 {
		s.aborted(t)
	}
	repo := recoveryFaultRepo{UploadReconcileRepository: s.repo, record: func(ctx context.Context, ticket files.CleanupTicket, code string) error {
		if ticket.Identity.OperationID == bad.ID {
			return errors.New("bookkeeping failed")
		}
		return s.repo.RecordUploadCleanup(ctx, ticket, code)
	}}
	s.due(t, bad.ID)
	w = s.worker(t, repo, spy, policy)
	for range 6 {
		_ = w.RunOnce(t.Context())
	}
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM upload_operations WHERE cleanup_rechecks=0 AND id<>$1`, bad.ID).Scan(&remaining))
	require.Zero(t, remaining)
	// After successful storage and bookkeeping recovery, error streak resets.
	s.due(t, bad.ID)
	require.NoError(t, s.worker(t, s.repo, s.blobs, policy).RunOnce(t.Context()))
	require.NoError(t, s.db.QueryRow(`SELECT cleanup_failures FROM upload_operations WHERE id=$1`, bad.ID).Scan(&failures))
	require.Zero(t, failures)
}

func TestUploadReconcilerPendingErrorBackoffSurvivesRestart(t *testing.T) {
	s := newRecoveryFixture(t)
	bad := s.intent(t, time.Millisecond)
	s.put(t, bad)
	latest := bad.ExpiresAt
	for range 6 {
		op := s.intent(t, time.Millisecond)
		s.put(t, op)
		latest = op.ExpiresAt
	}
	waitRecoveryExpiry(t, s.db, latest)
	repo := recoveryFaultRepo{UploadReconcileRepository: s.repo, expire: func(ctx context.Context, o, id uuid.UUID) (files.UploadState, error) {
		if id == bad.ID {
			return "", io.ErrUnexpectedEOF
		}
		return s.repo.ExpireUpload(ctx, o, id)
	}}
	p := recoveryPolicy()
	p.Batch = 2
	p.Concurrency = 1
	w := s.worker(t, repo, s.blobs, p)
	t.Cleanup(func() { logFailedRecovery(t, s.db, w) })
	err := w.RunOnce(t.Context())
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.NotErrorIs(t, err, maintenance.ErrUploadLeadership, "the injected expiry error must not hide a coordinator teardown failure")
	var failures int
	var remaining float64
	var cleanup sql.NullTime
	require.NoError(t, s.db.QueryRow(`SELECT reconcile_failures,extract(epoch FROM reconcile_next_at-clock_timestamp()),cleanup_next_at FROM upload_operations WHERE id=$1`, bad.ID).Scan(&failures, &remaining, &cleanup))
	require.Equal(t, 1, failures)
	require.Greater(t, remaining, 55.0)
	require.False(t, cleanup.Valid)
	for pass := range 4 {
		require.NoError(t, w.RunOnce(t.Context()), "pass=%d metrics=%+v", pass, w.Metrics())
	}
	var n int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM upload_operations WHERE state='aborted' AND cleanup_rechecks>0`).Scan(&n))
	require.Equal(t, 6, n, "all six healthy uploads must progress despite the pending retry; metrics=%+v", w.Metrics())
	require.NoError(t, s.worker(t, s.repo, s.blobs, p).RunOnce(t.Context()))
	s.state(t, bad, files.UploadPending, true)
	_, err = s.db.Exec(`UPDATE upload_operations SET reconcile_next_at=clock_timestamp()-interval '1 second' WHERE id=$1`, bad.ID)
	require.NoError(t, err)
	require.ErrorIs(t, s.worker(t, repo, s.blobs, p).RunOnce(t.Context()), io.ErrUnexpectedEOF)
	require.NoError(t, s.db.QueryRow(`SELECT reconcile_failures,extract(epoch FROM reconcile_next_at-clock_timestamp()) FROM upload_operations WHERE id=$1`, bad.ID).Scan(&failures, &remaining))
	require.Equal(t, 2, failures)
	require.Greater(t, remaining, 115.0)
}

func TestUploadReconcilerNoLocksDuringIOAndInvariant(t *testing.T) {
	s := newRecoveryFixture(t)
	op := s.aborted(t)
	s.put(t, op)
	spy := &recoveryStore{UploadCleanupStorage: s.blobs, remove: func(ctx context.Context, id storage.UploadIdentity) error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.Exec(`SELECT id FROM users WHERE id=$1 FOR UPDATE NOWAIT`, s.owner); err != nil {
			return err
		}
		if _, err = tx.Exec(`SELECT id FROM upload_operations WHERE id=$1 FOR UPDATE NOWAIT`, id.OperationID); err != nil {
			return err
		}
		if err = tx.Rollback(); err != nil {
			return err
		}
		return s.blobs.DeleteUpload(ctx, id)
	}}
	require.NoError(t, s.worker(t, s.repo, spy, recoveryPolicy()).RunOnce(t.Context()))
	require.Equal(t, int32(1), spy.calls.Load())
	bad := s.aborted(t)
	s.put(t, bad)
	_, err := s.db.Exec(`INSERT INTO files(id,owner_id,name,size,mime,sha256,storage_key,deleted_at)VALUES($1,$2,'invariant',7,'text/plain',$3,$4,clock_timestamp())`, uuid.New(), s.owner, make([]byte, 32), bad.StorageKey)
	require.NoError(t, err)
	err = s.worker(t, s.repo, spy, recoveryPolicy()).RunOnce(t.Context())
	require.ErrorIs(t, err, files.ErrUploadReferenced)
	require.Equal(t, int32(1), spy.calls.Load())
	s.state(t, bad, files.UploadAborted, true)
}

func TestUploadReconcilerExpiryWaitUsesFreshClock(t *testing.T) {
	s := newRecoveryFixture(t)
	op := s.intent(t, time.Second)
	s.put(t, op)
	holder, err := s.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer holder.Rollback()
	var pid int
	require.NoError(t, holder.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid))
	_, err = holder.Exec(`SELECT id FROM users WHERE id=$1 FOR UPDATE`, s.owner)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { _, err := s.repo.ExpireUpload(t.Context(), s.owner, op.ID); done <- err }()
	require.Eventually(t, func() bool {
		var n int
		err := s.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)) AND xact_start<$2`, pid, op.ExpiresAt).Scan(&n)
		return err == nil && n > 0
	}, 3*time.Second, 5*time.Millisecond)
	waitRecoveryExpiry(t, s.db, op.ExpiresAt)
	require.NoError(t, holder.Commit())
	require.NoError(t, <-done)
	require.NoError(t, s.worker(t, s.repo, s.blobs, recoveryPolicy()).RunOnce(t.Context()))
	s.state(t, op, files.UploadAborted, false)
}

func TestUploadReconcilerLiveFinalizeWinsExpiry(t *testing.T) {
	s := newRecoveryFixture(t)
	op := s.intent(t, time.Second)
	s.put(t, op)
	u, err := url.Parse(s.dsn)
	require.NoError(t, err)
	q := u.Query()
	name := "live_finalize_" + uuid.NewString()
	q.Set("application_name", name)
	u.RawQuery = q.Encode()
	db, err := sql.Open("pgx", u.String())
	require.NoError(t, err)
	defer db.Close()
	locked, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- files.NewUploadOperations(db).WithTx(t.Context(), s.owner, op.ID, func(tx *files.UploadOperationTx) error {
			if _, err := tx.Finalize(operationContent()); err != nil {
				return err
			}
			close(locked)
			select {
			case <-release:
				return nil
			case <-t.Context().Done():
				return t.Context().Err()
			}
		})
	}()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	select {
	case <-locked:
	case <-time.After(3 * time.Second):
		t.Fatal("T2 barrier not reached")
	}
	waitRecoveryExpiry(t, s.db, op.ExpiresAt)
	var pid int
	require.NoError(t, s.db.QueryRow(`SELECT pid FROM pg_stat_activity WHERE application_name=$1 AND state='idle in transaction'`, name).Scan(&pid))
	spy := &recoveryStore{UploadCleanupStorage: s.blobs}
	w := s.worker(t, s.repo, spy, recoveryPolicy())
	recovered := make(chan error, 1)
	go func() { recovered <- w.RunOnce(t.Context()) }()
	require.Eventually(t, func() bool {
		var n int
		return s.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid))`, pid).Scan(&n) == nil && n > 0
	}, 2*time.Second, 5*time.Millisecond)
	require.Zero(t, spy.calls.Load())
	close(release)
	require.NoError(t, <-done)
	require.NoError(t, <-recovered)
	require.Zero(t, spy.calls.Load())
	s.state(t, op, files.UploadCommitted, true)
}

func TestUploadReconcilerOldIOCanFinishAfterLeadershipLoss(t *testing.T) {
	s := newRecoveryFixture(t)
	op := s.aborted(t)
	s.put(t, op)
	entered, release := make(chan struct{}), make(chan struct{})
	spy := &recoveryStore{UploadCleanupStorage: s.blobs, remove: func(ctx context.Context, id storage.UploadIdentity) error {
		close(entered)
		<-release
		// Model a filesystem call that cannot be interrupted by context.
		return s.blobs.DeleteUpload(context.WithoutCancel(ctx), id)
	}}
	w := s.worker(t, s.repo, spy, recoveryPolicy())
	done := make(chan error, 1)
	go func() { done <- w.RunOnce(t.Context()) }()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("old I/O not started")
	}
	var pid int
	require.NoError(t, s.db.QueryRow(`SELECT pid FROM pg_locks WHERE locktype='advisory' AND classid=0 AND objid=$1 AND objsubid=1 AND granted`, int64(0x47435550)).Scan(&pid))
	_, err := s.db.Exec(`SELECT pg_terminate_backend($1)`, pid)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return w.Metrics().LeadershipLosses > 0 }, 3*time.Second, 5*time.Millisecond)
	require.NoError(t, s.worker(t, s.repo, s.blobs, recoveryPolicy()).RunOnce(t.Context()))
	s.state(t, op, files.UploadAborted, false)
	close(release)
	require.ErrorIs(t, <-done, maintenance.ErrUploadLeadership)
	s.state(t, op, files.UploadAborted, false)
	var rechecks int
	require.NoError(t, s.db.QueryRow(`SELECT cleanup_rechecks FROM upload_operations WHERE id=$1`, op.ID).Scan(&rechecks))
	require.Equal(t, 1, rechecks)
}

func TestUploadCleanupBookkeepingRejectsStaleTicket(t *testing.T) {
	s := newRecoveryFixture(t)
	op := s.aborted(t)
	first, err := s.repo.PrepareUploadCleanup(t.Context(), s.owner, op.ID)
	require.NoError(t, err)
	stale, err := s.repo.PrepareUploadCleanup(t.Context(), s.owner, op.ID)
	require.NoError(t, err)
	require.NoError(t, s.repo.RecordUploadCleanup(t.Context(), first, ""))
	require.NoError(t, s.repo.RecordUploadCleanup(t.Context(), stale, "storage"))
	var attempts, rechecks, failures int
	require.NoError(t, s.db.QueryRow(`SELECT cleanup_attempts,cleanup_rechecks,cleanup_failures FROM upload_operations WHERE id=$1`, op.ID).Scan(&attempts, &rechecks, &failures))
	require.Equal(t, 1, attempts)
	require.Equal(t, 1, rechecks)
	require.Zero(t, failures)
}

func TestUploadReconcilerLeadershipAndLimits(t *testing.T) {
	s := newRecoveryFixture(t)
	for range 8 {
		s.put(t, s.aborted(t))
	}
	policy := recoveryPolicy()
	policy.Batch = 4
	policy.Concurrency = 2
	policy.RatePerSecond = 20
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	var active, peak atomic.Int32
	spy := &recoveryStore{UploadCleanupStorage: s.blobs, remove: func(ctx context.Context, id storage.UploadIdentity) error {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old; old = peak.Load() {
			if peak.CompareAndSwap(old, n) {
				break
			}
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return s.blobs.DeleteUpload(ctx, id)
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	w := s.worker(t, s.repo, spy, policy)
	other := s.worker(t, s.repo, spy, policy)
	done := make(chan error, 1)
	started := time.Now()
	go func() { done <- w.RunOnce(t.Context()) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no active cleanup")
	}
	require.ErrorIs(t, w.RunOnce(t.Context()), maintenance.ErrUploadPassRunning)
	require.NoError(t, other.RunOnce(t.Context()))
	require.Equal(t, uint64(1), other.Metrics().Skipped)
	close(release)
	require.NoError(t, <-done)
	require.GreaterOrEqual(t, time.Since(started), 140*time.Millisecond)
	require.LessOrEqual(t, peak.Load(), int32(2))
	require.Equal(t, int32(4), spy.calls.Load())
	require.NoError(t, other.RunOnce(t.Context()))
	require.Equal(t, int32(8), spy.calls.Load())
	// Terminate only this test coordinator's pinned backend; queued/active work
	// must stop, and a new worker must acquire leadership and complete retries.
	for range 3 {
		s.aborted(t)
	}
	blocked := make(chan struct{}, 3)
	spy = &recoveryStore{UploadCleanupStorage: s.blobs, remove: func(ctx context.Context, id storage.UploadIdentity) error {
		blocked <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}}
	w = s.worker(t, s.repo, spy, policy)
	go func() { done <- w.RunOnce(t.Context()) }()
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("no cleanup barrier")
	}
	var pid int
	require.NoError(t, s.db.QueryRow(`SELECT pid FROM pg_locks WHERE locktype='advisory' AND classid=0 AND objid=$1 AND objsubid=1 AND granted`, int64(0x47435550)).Scan(&pid))
	var killed bool
	require.NoError(t, s.db.QueryRow(`SELECT pg_terminate_backend($1)`, pid).Scan(&killed))
	require.True(t, killed)
	require.ErrorIs(t, <-done, maintenance.ErrUploadLeadership)
	require.Positive(t, w.Metrics().LeadershipLosses)
	require.NoError(t, s.worker(t, s.repo, s.blobs, policy).RunOnce(t.Context()))
}

func TestUploadReconcilerRateAfterSlowTask(t *testing.T) {
	for _, concurrency := range []int{1, 3} {
		t.Run(fmt.Sprintf("concurrency=%d", concurrency), func(t *testing.T) {
			s := newRecoveryFixture(t)
			for range 6 {
				s.aborted(t)
			}
			var mu sync.Mutex
			var starts []time.Time
			var active, peak atomic.Int32
			repo := recoveryFaultRepo{UploadReconcileRepository: s.repo,
				prepare: func(ctx context.Context, owner, id uuid.UUID) (files.CleanupTicket, error) {
					mu.Lock()
					starts = append(starts, time.Now())
					first := len(starts) == 1
					mu.Unlock()
					n := active.Add(1)
					defer active.Add(-1)
					for old := peak.Load(); n > old; old = peak.Load() {
						if peak.CompareAndSwap(old, n) {
							break
						}
					}
					if first {
						timer := time.NewTimer(250 * time.Millisecond)
						defer timer.Stop()
						select {
						case <-timer.C:
						case <-ctx.Done():
							return files.CleanupTicket{}, ctx.Err()
						}
					}
					return s.repo.PrepareUploadCleanup(ctx, owner, id)
				}}
			p := recoveryPolicy()
			p.Batch, p.Concurrency, p.RatePerSecond = 6, concurrency, 10
			w := s.worker(t, repo, s.blobs, p)
			require.NoError(t, w.RunOnce(t.Context()))
			mu.Lock()
			observed := append([]time.Time(nil), starts...)
			mu.Unlock()
			require.Len(t, observed, 6, "every due task must get a turn")
			for i := 1; i < len(observed); i++ {
				// SQL/scheduler jitter is allowed; the old dispatcher produces a
				// near-zero interval after the first 250ms task with concurrency=1.
				require.GreaterOrEqual(t, observed[i].Sub(observed[i-1]), 80*time.Millisecond, "starts %d and %d", i, i+1)
			}
			require.LessOrEqual(t, peak.Load(), int32(concurrency))
			if concurrency > 1 {
				require.Greater(t, peak.Load(), int32(1), "rate limiting must still allow concurrent work")
			}
			var cleaned int
			require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM upload_operations WHERE cleanup_rechecks=1`).Scan(&cleaned))
			require.Equal(t, 6, cleaned)
		})
	}
}

func TestUploadReconcilerCancelRateWaitRetriesUntouchedJobs(t *testing.T) {
	s := newRecoveryFixture(t)
	for range 4 {
		s.put(t, s.aborted(t))
	}
	firstRecorded := make(chan struct{})
	var once atomic.Bool
	repo := recoveryFaultRepo{UploadReconcileRepository: s.repo,
		record: func(ctx context.Context, ticket files.CleanupTicket, code string) error {
			if err := s.repo.RecordUploadCleanup(ctx, ticket, code); err != nil {
				return err
			}
			if once.CompareAndSwap(false, true) {
				close(firstRecorded)
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}}
	p := recoveryPolicy()
	p.Batch, p.Concurrency, p.RatePerSecond = 4, 3, 1
	spy := &recoveryStore{UploadCleanupStorage: s.blobs}
	w := s.worker(t, repo, spy, p)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.RunOnce(ctx) }()
	select {
	case <-firstRecorded:
	case <-time.After(5 * time.Second):
		t.Fatal("first task did not finish bookkeeping")
	}
	// Hold a real heartbeat query in PostgreSQL while the pass is cancelled.
	gate, err := s.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = gate.Rollback() }()
	var gatePID int
	require.NoError(t, gate.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&gatePID))
	_, err = gate.ExecContext(t.Context(), `LOCK TABLE pg_catalog.pg_locks IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		var waiting bool
		err := s.db.QueryRowContext(t.Context(), `SELECT EXISTS (
			SELECT FROM pg_stat_activity
			WHERE wait_event_type='Lock' AND $1=ANY(pg_blocking_pids(pid))
		)`, gatePID).Scan(&waiting)
		return err == nil && waiting
	}, 500*time.Millisecond, 5*time.Millisecond, "heartbeat must reach the PostgreSQL lock barrier")
	cancel()
	select {
	case err := <-done:
		t.Fatalf("pass returned before the heartbeat query finished: %v", err)
	case <-time.After(p.Heartbeat):
	}
	require.NoError(t, gate.Rollback())
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
		require.NotErrorIs(t, err, maintenance.ErrUploadLeadership)
	case <-time.After(2 * time.Second):
		t.Fatal("rate wait did not stop")
	}
	require.Equal(t, int32(1), spy.calls.Load(), "waiting jobs must not reach storage after cancellation")
	skipped := w.Metrics().Skipped
	require.NoError(t, w.RunOnce(t.Context()))
	require.Equal(t, skipped, w.Metrics().Skipped, "the cancelled pass must release leadership before returning")
	require.Equal(t, int32(4), spy.calls.Load())
	var cleaned int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM upload_operations WHERE cleanup_rechecks=1`).Scan(&cleaned))
	require.Equal(t, 4, cleaned, "cancelled waits must leave all jobs available for retry")
}

func TestUploadReconcilerRateWaitDeadlineKeepsJobsDue(t *testing.T) {
	s := newRecoveryFixture(t)
	for range 4 {
		s.aborted(t)
	}
	p := recoveryPolicy()
	p.Batch, p.Concurrency, p.RatePerSecond = 4, 3, 1
	w := s.worker(t, s.repo, s.blobs, p)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	require.Error(t, w.RunOnce(ctx), "rate reservations cannot fit inside this deadline")
	require.NoError(t, ctx.Err(), "Wait must fail without waiting for the deadline to expire")
	var untouched int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM upload_operations WHERE cleanup_rechecks=0`).Scan(&untouched))
	require.Equal(t, 3, untouched)
	// The same worker must revisit the unstarted prefix, even though the
	// previous pass advanced its selection cursor and its context never expired.
	require.NoError(t, w.RunOnce(t.Context()))
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM upload_operations WHERE cleanup_rechecks=0`).Scan(&untouched))
	require.Zero(t, untouched)
}

// The child is killed after a storage/SQL barrier, not a random process. These
// are process-crash tests; they do not model power loss or kernel durability.
func TestUploadReconcileCrashHelper(t *testing.T) {
	if os.Getenv("GOCLOUD_RECOVERY_CHILD") != "1" {
		return
	}
	db, err := database.Open(t.Context(), os.Getenv("GOCLOUD_RECOVERY_DSN"))
	require.NoError(t, err)
	defer db.Close()
	blobs, err := storage.NewLocal(os.Getenv("GOCLOUD_RECOVERY_ROOT"))
	require.NoError(t, err)
	defer blobs.Close()
	owner := uuid.MustParse(os.Getenv("GOCLOUD_RECOVERY_OWNER"))
	id := uuid.MustParse(os.Getenv("GOCLOUD_RECOVERY_ID"))
	key := os.Getenv("GOCLOUD_RECOVERY_KEY")
	_, err = blobs.PutUpload(t.Context(), storage.UploadIdentity{OperationID: id, Key: key}, strings.NewReader("payload"))
	require.NoError(t, err)
	if os.Getenv("GOCLOUD_RECOVERY_COMMITTED") == "1" {
		require.NoError(t, files.NewUploadOperations(db).WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Finalize(operationContent()); return err }))
	} else {
		dir := filepath.Join(os.Getenv("GOCLOUD_RECOVERY_ROOT"), "objects", ".tmp", "uploads", id.String(), strings.ReplaceAll(key, "/", "_"))
		require.NoError(t, os.MkdirAll(dir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, uuid.NewString()), []byte("partial"), 0o600))
	}
	fmt.Println("RECOVERY_READY")
	time.Sleep(time.Hour)
}

func TestUploadReconcilerCrashRestart(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed=%v", committed), func(t *testing.T) {
			s := newRecoveryFixture(t)
			op := s.intent(t, 3*time.Second)
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUploadReconcileCrashHelper$")
			cmd.Env = append(os.Environ(), "GOCLOUD_RECOVERY_CHILD=1", "GOCLOUD_RECOVERY_DSN="+s.dsn, "GOCLOUD_RECOVERY_ROOT="+s.root, "GOCLOUD_RECOVERY_OWNER="+s.owner.String(), "GOCLOUD_RECOVERY_ID="+op.ID.String(), "GOCLOUD_RECOVERY_KEY="+op.StorageKey, fmt.Sprintf("GOCLOUD_RECOVERY_COMMITTED=%d", map[bool]int{true: 1, false: 0}[committed]))
			out, err := cmd.StdoutPipe()
			require.NoError(t, err)
			cmd.Stderr = os.Stderr
			require.NoError(t, cmd.Start())
			defer cmd.Process.Kill()
			ready := make(chan bool, 1)
			go func() {
				scan := bufio.NewScanner(out)
				for scan.Scan() {
					if scan.Text() == "RECOVERY_READY" {
						ready <- true
						return
					}
				}
				ready <- false
			}()
			select {
			case yes := <-ready:
				require.True(t, yes, "child exited before crash barrier")
			case <-time.After(10 * time.Second):
				t.Fatal("child never reached crash barrier")
			}
			require.NoError(t, cmd.Process.Kill())
			require.Error(t, cmd.Wait())
			waitRecoveryExpiry(t, s.db, op.ExpiresAt)
			require.NoError(t, s.worker(t, s.repo, s.blobs, recoveryPolicy()).RunOnce(t.Context()))
			want := files.UploadAborted
			if committed {
				want = files.UploadCommitted
			}
			s.state(t, op, want, committed)
			if !committed {
				dir := filepath.Join(s.root, "objects", ".tmp", "uploads", op.ID.String())
				_, err := os.Stat(dir)
				require.ErrorIs(t, err, os.ErrNotExist)
			}
		})
	}
}

// This benchmark measures the SQL+FS path against the disposable real PG. It is
// intentionally bounded (100 rows) and never asserts production throughput.
func BenchmarkUploadReconcilerBatch(b *testing.B) {
	for _, rows := range []int{100, 1000} {
		b.Run(fmt.Sprintf("rows=%d", rows), func(b *testing.B) {
			s := newRecoveryFixture(b)
			for range rows {
				s.put(b, s.aborted(b))
			}
			cfg, err := pgx.ParseConfig(s.dsn)
			require.NoError(b, err)
			trace := &recoveryQueryTrace{}
			cfg.Tracer = trace
			db := stdlib.OpenDB(*cfg)
			b.Cleanup(func() { require.NoError(b, db.Close()) })
			db.SetMaxOpenConns(10)
			s.db = db
			s.repo = files.NewUploadOperations(db)
			p := recoveryPolicy()
			p.Batch = 100
			p.Concurrency = 4
			p.RatePerSecond = 100000
			spy := &recoveryStore{UploadCleanupStorage: s.blobs}
			w := s.worker(b, s.repo, spy, p)
			b.ResetTimer()
			for range b.N {
				_, err := s.db.Exec(`UPDATE upload_operations SET cleanup_next_at=clock_timestamp()-interval '1 second' WHERE state='aborted'`)
				require.NoError(b, err)
				require.NoError(b, w.RunOnce(b.Context()))
			}
			b.StopTimer()
			m := w.Metrics()
			b.ReportMetric(float64(m.Attempts)/float64(b.N), "operations/pass")
			b.ReportMetric(float64(trace.calls.Load())/float64(b.N), "sql_statements/pass")
			b.ReportMetric(float64(spy.calls.Load()+spy.stats.Load())/float64(b.N), "storage_calls/pass")
			b.ReportMetric(m.SQLLatency.Seconds()/float64(b.N), "sql_seconds/pass")
			b.ReportMetric(m.Journal.CleanupLag.Seconds(), "lag_seconds")
			b.ReportMetric(float64(m.Journal.CleanupDue), "backlog")
		})
	}
}

type recoveryQueryTrace struct{ calls atomic.Uint64 }

func (q *recoveryQueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	q.calls.Add(1)
	return ctx
}
func (*recoveryQueryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
