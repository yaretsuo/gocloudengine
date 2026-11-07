//go:build integration

package integration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"io"
	"log/slog"
	"net"
	"net/url"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/shares"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

// Release only after PostgreSQL itself reports every contender waiting on a
// lock in this tagged pool. No sleep is used to infer transaction ordering.
func b3Contend(t *testing.T, s *recoveryFixture, n int, fn func(context.Context, *sql.DB, int) error) []error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	u, err := url.Parse(s.dsn)
	require.NoError(t, err)
	q := u.Query()
	tag := "b3_" + uuid.NewString()
	q.Set("application_name", tag)
	u.RawQuery = q.Encode()
	db, err := database.Open(ctx, u.String())
	require.NoError(t, err)
	defer db.Close()
	holder, err := s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer holder.Rollback()
	_, err = holder.ExecContext(ctx, `SELECT id FROM users WHERE id=$1 FOR UPDATE`, s.owner)
	require.NoError(t, err)
	done := make(chan error, n)
	for i := range n {
		go func(i int) { done <- fn(ctx, db, i) }(i)
	}
	for {
		var waiting int
		err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND application_name=$1 AND wait_event_type='Lock'`, tag).Scan(&waiting)
		require.NoError(t, err)
		if waiting == n {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("contenders did not all reach owner lock")
		}
		runtime.Gosched()
	}
	require.NoError(t, holder.Commit())
	result := make([]error, n)
	for i := range n {
		result[i] = <-done
	}
	return result
}

func b3Intent(bytes int64) files.UploadIntent {
	return files.UploadIntent{FileID: uuid.New(), StorageKey: storage.NewKey(), Name: "b3.txt", TTL: time.Hour, ReserveBytes: bytes}
}

func TestB3ConcurrentReservationsAndAtomicConversion(t *testing.T) {
	s := newRecoveryFixture(t)
	_, err := s.db.Exec(`UPDATE users SET quota_bytes=100 WHERE id=$1`, s.owner)
	require.NoError(t, err)
	ids := [2]uuid.UUID{uuid.New(), uuid.New()}
	in := [2]files.UploadIntent{b3Intent(80), b3Intent(80)}
	results := b3Contend(t, s, 2, func(ctx context.Context, db *sql.DB, i int) error {
		return files.NewUploadOperations(db).WithFileLimit(2).CreatePendingUpload(ctx, s.owner, ids[i], in[i])
	})
	for _, err := range results {
		require.NoError(t, err)
	}
	var reserved int64
	require.NoError(t, s.db.QueryRow(`SELECT sum(reserved_bytes)::bigint FROM upload_operations WHERE owner_id=$1`, s.owner).Scan(&reserved))
	require.EqualValues(t, 100, reserved)
	var first, second uuid.UUID
	require.NoError(t, s.db.QueryRow(`SELECT id FROM upload_operations WHERE reserved_bytes=80`).Scan(&first))
	require.NoError(t, s.db.QueryRow(`SELECT id FROM upload_operations WHERE reserved_bytes=20`).Scan(&second))
	confirm, err := s.repo.ConfirmPendingUpload(t.Context(), s.owner, second)
	require.NoError(t, err)
	require.EqualValues(t, 20, confirm.AvailableBytes)
	sum := sha256.Sum256([]byte(strings.Repeat("x", 80)))
	content := files.UploadedContent{Size: 80, MIME: "text/plain", SHA256: sum[:]}
	// A real rollback leaves both the reservation and absent files intact.
	err = s.repo.WithTx(t.Context(), s.owner, first, func(tx *files.UploadOperationTx) error {
		_, e := tx.Finalize(content)
		if e != nil {
			return e
		}
		return io.ErrUnexpectedEOF
	})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	var count int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM files`).Scan(&count))
	require.Zero(t, count)
	require.NoError(t, s.repo.WithTx(t.Context(), s.owner, first, func(tx *files.UploadOperationTx) error { _, e := tx.Finalize(content); return e }))
	var used, pending int64
	require.NoError(t, s.db.QueryRow(`SELECT (SELECT sum(size) FROM files),(SELECT sum(reserved_bytes)::bigint FROM upload_operations WHERE state='pending')`).Scan(&used, &pending))
	require.EqualValues(t, 100, used+pending)
	err = s.repo.WithTx(t.Context(), s.owner, second, func(tx *files.UploadOperationTx) error { _, e := tx.Finalize(content); return e })
	require.Error(t, err)
	require.NoError(t, s.repo.WithTx(t.Context(), s.owner, second, func(tx *files.UploadOperationTx) error { _, e := tx.Abort("cancelled", false); return e }))
	require.NoError(t, s.db.QueryRow(`SELECT sum(reserved_bytes)::bigint FROM upload_operations`).Scan(&reserved))
	require.Zero(t, reserved)
}

func TestB3ZeroByteCountAndConcurrentFoldersShares(t *testing.T) {
	s := newRecoveryFixture(t)
	_, err := s.db.Exec(`UPDATE users SET quota_bytes=0 WHERE id=$1`, s.owner)
	require.NoError(t, err)
	j := s.repo.WithFileLimit(3)
	p, err := upload.NewPipeline(j, j, s.blobs, integrationUploadPolicy())
	require.NoError(t, err)
	var file files.File
	for range 3 {
		file, err = p.Upload(t.Context(), files.UploadInput{OwnerID: s.owner, Name: "zero.txt", Reader: strings.NewReader("")})
		require.NoError(t, err)
	}
	for range 12 {
		_, err = p.Upload(t.Context(), files.UploadInput{OwnerID: s.owner, Name: "zero.txt", Reader: strings.NewReader("")})
		require.ErrorContains(t, err, "resource_files")
	}
	// Trash still consumes a slot, even at zero bytes.
	_, err = s.db.Exec(`UPDATE files SET deleted_at=clock_timestamp() WHERE id<>$1`, file.ID)
	require.NoError(t, err)
	_, err = p.Upload(t.Context(), files.UploadInput{OwnerID: s.owner, Name: "zero.txt", Reader: strings.NewReader("")})
	require.Error(t, err)
	for _, kind := range []string{"folders", "shares"} {
		t.Run(kind, func(t *testing.T) {
			results := b3Contend(t, s, 2, func(ctx context.Context, db *sql.DB, i int) error {
				if kind == "folders" {
					svc := files.NewService(files.NewPostgresRepository(db).WithFolderLimit(1), database.NewTransactor(db), s.blobs, 1024, slog.Default())
					_, e := svc.CreateFolder(ctx, s.owner, uuid.NewString(), nil)
					return e
				}
				_, e := shares.NewPostgresRepository(db).WithCountLimit(1).Create(ctx, shares.Share{ID: uuid.New(), FileID: file.ID, TokenHash: []byte(strings.Repeat(string(rune('a'+i)), 32)), ExpiresAt: time.Now().Add(time.Hour)})
				return e
			})
			success := 0
			for _, e := range results {
				if e == nil {
					success++
				} else {
					require.ErrorContains(t, e, "resource_"+kind)
				}
			}
			require.Equal(t, 1, success)
		})
	}
}

func TestB3ReservationCancellationAndUnknownCommits(t *testing.T) {
	for _, mode := range []string{"cancel_before", "cancel_after", "t1_eof", "t2_eof"} {
		t.Run(mode, func(t *testing.T) {
			s := newRecoveryFixture(t)
			j := s.repo.WithFileLimit(10)
			if mode == "cancel_before" {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				require.Error(t, j.CreatePendingUpload(ctx, s.owner, uuid.New(), b3Intent(100)))
				var n int
				require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM upload_operations`).Scan(&n))
				require.Zero(t, n)
				return
			}
			if mode == "cancel_after" {
				id := uuid.New()
				require.NoError(t, j.CreatePendingUpload(t.Context(), s.owner, id, b3Intent(100)))
				f, err := upload.NewFinalizer(j, s.blobs, upload.CompletionPolicy{MaxUploadBytes: 1024, FinalizeTimeout: time.Second, ResolutionTimeout: time.Second})
				require.NoError(t, err)
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				out, err := f.Cancel(ctx, s.owner, id)
				require.NoError(t, err)
				require.Equal(t, files.UploadAborted, out.State)
				var n int64
				require.NoError(t, s.db.QueryRow(`SELECT reserved_bytes FROM upload_operations WHERE id=$1`, id).Scan(&n))
				require.Zero(t, n)
				return
			}
			var journal upload.Journal = j
			var executor upload.UploadExecutor = j
			if mode == "t1_eof" {
				journal = &admissionFault{UploadOperations: j, mode: "lost COMMIT response"}
			}
			if mode == "t2_eof" {
				executor = &completionExecutor{UploadExecutor: j, t2: func(_ context.Context, run func() error) error {
					if err := run(); err != nil {
						return err
					}
					return io.ErrUnexpectedEOF
				}}
			}
			p, err := upload.NewPipeline(journal, executor, s.blobs, integrationUploadPolicy())
			require.NoError(t, err)
			file, err := p.Upload(t.Context(), files.UploadInput{OwnerID: s.owner, Name: "b3.txt", Reader: strings.NewReader("payload")})
			require.NoError(t, err)
			var state string
			var n int64
			require.NoError(t, s.db.QueryRow(`SELECT state,reserved_bytes FROM upload_operations WHERE file_id=$1`, file.ID).Scan(&state, &n))
			require.Equal(t, "committed", state)
			require.Zero(t, n)
			b, _, err := s.blobs.Open(t.Context(), file.StorageKey)
			require.NoError(t, err)
			defer b.Close()
			data, err := io.ReadAll(b)
			require.NoError(t, err)
			require.Equal(t, "payload", string(data))
		})
	}
}

type b3LateStorage struct {
	upload.PipelineStorage
	started      chan storage.UploadIdentity
	release      chan struct{}
	ignoreCancel bool
}

func (s *b3LateStorage) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	s.started <- id
	<-s.release
	// Model a paused writer resuming publication even after cancellation. A02
	// must reject finalize and retain its tombstone; storage is not a fence.
	if s.ignoreCancel {
		return s.PipelineStorage.PutUpload(context.WithoutCancel(ctx), id, strings.NewReader("late"))
	}
	return s.PipelineStorage.PutUpload(ctx, id, r)
}

type b3ShortJournal struct{ *files.UploadOperations }

func (j b3ShortJournal) CreatePendingUpload(ctx context.Context, o, id uuid.UUID, in files.UploadIntent) error {
	in.TTL = time.Second
	return j.UploadOperations.CreatePendingUpload(ctx, o, id, in)
}

func TestB3ExpiredReservationDoesNotReleaseLiveWriter(t *testing.T) {
	s := newRecoveryFixture(t)
	l := resource.Defaults()
	l.Uploads = 1
	l.UploadsPerUser = 1
	l.StagingBytes = 64
	l.MinFreeBytes = 0
	l.MinFreeInodes = 0
	budget, err := resource.NewUploadBudget(l, 64, s.blobs.Capacity)
	require.NoError(t, err)
	policy := integrationUploadPolicy()
	policy.MaxUploadBytes = 64
	policy.PublishMargin = 20 * time.Millisecond
	policy.FinalizeMargin = 100 * time.Millisecond
	policy.SafetyMargin = 20 * time.Millisecond
	blobs := &b3LateStorage{PipelineStorage: s.blobs, started: make(chan storage.UploadIdentity, 1), release: make(chan struct{}), ignoreCancel: true}
	defer func() {
		select {
		case <-blobs.release:
		default:
			close(blobs.release)
		}
	}()
	// Budget covers the real returning storage call, including an uncooperative
	// writer. No timer/aborted transition may release that process reservation.
	p, err := upload.NewPipeline(b3ShortJournal{s.repo}, s.repo, blobs, policy)
	require.NoError(t, err)
	p = p.WithResources(budget)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, e := p.Upload(ctx, files.UploadInput{OwnerID: s.owner, Name: "late.txt", Reader: strings.NewReader("late")})
		done <- e
	}()
	id := <-blobs.started
	deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	for {
		var expired bool
		require.NoError(t, s.db.QueryRowContext(deadline, `SELECT expires_at<=clock_timestamp() FROM upload_operations WHERE id=$1`, id.OperationID).Scan(&expired))
		if expired {
			break
		}
	}
	require.NoError(t, s.repo.WithTx(t.Context(), s.owner, id.OperationID, func(tx *files.UploadOperationTx) error { _, e := tx.Abort("expired", true); return e }))
	cancel()
	_, err = budget.Acquire(t.Context(), "other")
	require.ErrorContains(t, err, "uploads_global")
	a, bytes := budget.Snapshot()
	require.Equal(t, 1, a)
	require.EqualValues(t, 64, bytes)
	close(blobs.release)
	require.Error(t, <-done)
	a, bytes = budget.Snapshot()
	require.Zero(t, a)
	require.Zero(t, bytes)
	_, err = s.blobs.Stat(t.Context(), id.Key)
	require.NoError(t, err, "late blob is retained until confirmed aborted cleanup")
	w := s.worker(t, s.repo, s.blobs, recoveryPolicy())
	require.NoError(t, w.RunOnce(t.Context()))
	_, err = s.blobs.Stat(t.Context(), id.Key)
	require.ErrorIs(t, err, storage.ErrNotFound)
}

func TestB3PipelineRejectsBeforeJournalOrStorage(t *testing.T) {
	for _, kind := range []string{"uploads_global", "uploads_user", "staging", "disk", "inodes"} {
		t.Run(kind, func(t *testing.T) {
			s := newRecoveryFixture(t)
			l := resource.Defaults()
			l.Uploads = 2
			l.UploadsPerUser = 2
			l.StagingBytes = 128
			l.MinFreeBytes = 10
			l.MinFreeInodes = 10
			c := resource.Capacity{Bytes: 1 << 30, Inodes: 10000, InodesKnown: true}
			switch kind {
			case "uploads_global":
				l.Uploads = 1
				l.UploadsPerUser = 1
			case "uploads_user":
				l.UploadsPerUser = 1
			case "staging":
				l.StagingBytes = 64
			case "disk":
				c.Bytes = 73
			case "inodes":
				c.Inodes = 17
			}
			b, err := resource.NewUploadBudget(l, 64, func() (resource.Capacity, error) { return c, nil })
			require.NoError(t, err)
			blobs := &b3LateStorage{PipelineStorage: s.blobs, started: make(chan storage.UploadIdentity, 1), release: make(chan struct{})}
			defer func() {
				select {
				case <-blobs.release:
				default:
					close(blobs.release)
				}
			}()
			policy := integrationUploadPolicy()
			policy.MaxUploadBytes = 64
			p, err := upload.NewPipeline(s.repo, s.repo, blobs, policy)
			require.NoError(t, err)
			p = p.WithResources(b)
			var done chan error
			if kind != "disk" && kind != "inodes" {
				done = make(chan error, 1)
				go func() {
					_, e := p.Upload(t.Context(), files.UploadInput{OwnerID: s.owner, Name: "late.txt", Reader: strings.NewReader("late")})
					done <- e
				}()
				select {
				case <-blobs.started:
				case <-time.After(5 * time.Second):
					t.Fatal("first writer did not start")
				}
			}
			owner := uuid.New()
			if kind == "uploads_user" {
				owner = s.owner
			}
			_, err = p.Upload(t.Context(), files.UploadInput{OwnerID: owner, Name: "late.txt", Reader: strings.NewReader("late")})
			require.ErrorContains(t, err, "resource_"+kind)
			var n int
			require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM upload_operations`).Scan(&n))
			if done != nil {
				require.Equal(t, 1, n)
				close(blobs.release)
				require.NoError(t, <-done)
			} else {
				require.Zero(t, n)
			}
		})
	}
}

func TestB3ReservationSurvivesWireCommitEOF(t *testing.T) {
	s := newRecoveryFixture(t)
	id := uuid.New()
	in := b3Intent(64)
	require.NoError(t, s.repo.CreatePendingUpload(t.Context(), s.owner, id, in))
	payload := []byte("payload")
	sum := sha256.Sum256(payload)
	_, err := s.blobs.PutUpload(t.Context(), storage.UploadIdentity{OperationID: id, Key: in.StorageKey}, strings.NewReader(string(payload)))
	require.NoError(t, err)
	cfg, err := pgx.ParseConfig(s.dsn)
	require.NoError(t, err)
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	var commits atomic.Int32
	var dropped atomic.Bool
	cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &commitReplyDropConn{Conn: conn, commits: &commits, dropped: &dropped, dropAt: 2}, nil
	}
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	f, err := upload.NewFinalizer(files.NewUploadOperations(db), s.blobs, upload.CompletionPolicy{MaxUploadBytes: 64, FinalizeTimeout: 5 * time.Second, ResolutionTimeout: 5 * time.Second})
	require.NoError(t, err)
	out, err := f.Finalize(t.Context(), s.owner, id, files.UploadedContent{Size: 7, MIME: files.DetectMIME(payload, in.Name), SHA256: sum[:]})
	require.True(t, dropped.Load())
	require.NoError(t, err)
	require.Equal(t, files.UploadCommitted, out.State)
	var reserved int64
	require.NoError(t, s.db.QueryRow(`SELECT reserved_bytes FROM upload_operations WHERE id=$1`, id).Scan(&reserved))
	require.Zero(t, reserved)
	reader, _, err := s.blobs.Open(t.Context(), in.StorageKey)
	require.NoError(t, err)
	defer reader.Close()
	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Equal(t, sum, sha256.Sum256(data))
}

func TestB3ParallelPayloadsCannotShareQuota(t *testing.T) {
	s := newRecoveryFixture(t)
	_, err := s.db.Exec(`UPDATE users SET quota_bytes=100 WHERE id=$1`, s.owner)
	require.NoError(t, err)
	blobs := &b3LateStorage{PipelineStorage: s.blobs, started: make(chan storage.UploadIdentity, 2), release: make(chan struct{})}
	defer func() {
		select {
		case <-blobs.release:
		default:
			close(blobs.release)
		}
	}()
	policy := integrationUploadPolicy()
	policy.MaxUploadBytes = 80
	j := s.repo.WithFileLimit(10)
	p, err := upload.NewPipeline(j, j, blobs, policy)
	require.NoError(t, err)
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, e := p.Upload(t.Context(), files.UploadInput{OwnerID: s.owner, Name: "b3.txt", Reader: strings.NewReader(strings.Repeat("x", 80))})
			done <- e
		}()
	}
	// Both T1/confirm transactions must finish before either writer reads bytes.
	for range 2 {
		select {
		case <-blobs.started:
		case <-time.After(5 * time.Second):
			t.Fatal("both uploads did not reach the storage barrier")
		}
	}
	var reserved int64
	require.NoError(t, s.db.QueryRow(`SELECT sum(reserved_bytes)::bigint FROM upload_operations WHERE state='pending'`).Scan(&reserved))
	require.EqualValues(t, 100, reserved)
	close(blobs.release)
	success := 0
	for range 2 {
		e := <-done
		if e == nil {
			success++
		} else {
			require.ErrorContains(t, e, "quota_exceeded")
		}
	}
	require.Equal(t, 1, success)
	var used int64
	var count int
	require.NoError(t, s.db.QueryRow(`SELECT count(*),COALESCE(sum(size),0) FROM files`).Scan(&count, &used))
	require.Equal(t, 1, count)
	require.EqualValues(t, 80, used)
	require.NoError(t, s.db.QueryRow(`SELECT COALESCE(sum(reserved_bytes),0)::bigint FROM upload_operations`).Scan(&reserved))
	require.Zero(t, reserved)
	objects := 0
	require.NoError(t, s.blobs.Walk(t.Context(), func(string, int64) error { objects++; return nil }))
	require.Equal(t, 1, objects)
}
