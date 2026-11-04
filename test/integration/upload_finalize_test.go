//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

// These faults wrap a REAL PostgreSQL transaction. They model executor errors,
// NOT TCP loss/driver behavior on the COMMIT wire. The after-commit variants
// really commit before hiding the response; the others really roll back.
type completionExecutor struct {
	upload.UploadExecutor
	calls    atomic.Int32
	t2       func(context.Context, func() error) error
	t3       func(context.Context, func() error) error
	insideT2 func(context.Context) error
}

func (e *completionExecutor) WithTx(ctx context.Context, owner, id uuid.UUID, fn func(*files.UploadOperationTx) error) error {
	isT2 := e.calls.Add(1) == 2
	run := func() error {
		return e.UploadExecutor.WithTx(ctx, owner, id, func(tx *files.UploadOperationTx) error {
			if err := fn(tx); err != nil {
				return err
			}
			if isT2 && e.insideT2 != nil {
				return e.insideT2(ctx)
			}
			return nil
		})
	}
	if isT2 && e.t2 != nil {
		return e.t2(ctx, run)
	}
	return run()
}

func (e *completionExecutor) WithResolutionTx(ctx context.Context, owner, id uuid.UUID, fn func(*files.UploadOperationTx) error) error {
	run := func() error { return e.UploadExecutor.WithResolutionTx(ctx, owner, id, fn) }
	if e.t3 != nil {
		return e.t3(ctx, run)
	}
	return run()
}

type completionFixture struct {
	repo      *files.UploadOperations
	owner, id uuid.UUID
	op        files.UploadOperation
	blobs     *storage.Local
	content   files.UploadedContent
	payload   []byte
}

func stagedFixture(t *testing.T) completionFixture {
	return stagedFixtureWithTTL(t, time.Hour)
}

func stagedFixtureWithTTL(t *testing.T, ttl time.Duration) completionFixture {
	t.Helper()
	r, owner, id, op := operationFixture(t, ttl)
	blobs, err := storage.NewLocal(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, blobs.Close()) })
	payload := []byte("stage five: immutable published bytes\n")
	n, err := blobs.PutUpload(t.Context(), storage.UploadIdentity{OperationID: id, Key: op.StorageKey}, bytes.NewReader(payload))
	require.NoError(t, err)
	sum := sha256.Sum256(payload)
	return completionFixture{r, owner, id, op, blobs, files.UploadedContent{Size: n, MIME: http.DetectContentType(payload), SHA256: sum[:]}, payload}
}

func (s completionFixture) finalizer(t *testing.T, executor upload.UploadExecutor, reader upload.BlobReader, timeout time.Duration) *upload.Finalizer {
	t.Helper()
	f, err := upload.NewFinalizer(executor, reader, upload.CompletionPolicy{MaxUploadBytes: 1 << 20, FinalizeTimeout: timeout, ResolutionTimeout: 5 * time.Second})
	require.NoError(t, err)
	return f
}

func (s completionFixture) check(t *testing.T, state files.UploadState, count int) {
	t.Helper()
	var actual files.UploadState
	require.NoError(t, testDB.QueryRow(`SELECT state FROM upload_operations WHERE id=$1`, s.id).Scan(&actual))
	require.Equal(t, state, actual)
	var n int
	require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM files WHERE upload_operation_id=$1`, s.id).Scan(&n))
	require.Equal(t, count, n)
	b, size, err := s.blobs.Open(t.Context(), s.op.StorageKey)
	require.NoError(t, err)
	defer b.Close()
	got, err := io.ReadAll(b)
	require.NoError(t, err)
	require.Equal(t, s.payload, got)
	require.Equal(t, int64(len(s.payload)), size)
	if count > 0 {
		var id, owner uuid.UUID
		var key, mime string
		var hash []byte
		var size int64
		require.NoError(t, testDB.QueryRow(`SELECT id,owner_id,storage_key,size,mime,sha256 FROM files WHERE upload_operation_id=$1`, s.id).Scan(&id, &owner, &key, &size, &mime, &hash))
		require.Equal(t, s.op.FileID, id)
		require.Equal(t, s.owner, owner)
		require.Equal(t, s.op.StorageKey, key)
		require.Equal(t, s.content.Size, size)
		require.Equal(t, s.content.MIME, mime)
		require.Equal(t, s.content.SHA256, hash)
		var same bool
		require.NoError(t, testDB.QueryRow(`SELECT o.size=f.size AND o.mime=f.mime AND o.sha256=f.sha256 FROM upload_operations o JOIN files f ON f.upload_operation_id=o.id WHERE o.id=$1`, s.id).Scan(&same))
		require.True(t, same)
	}
}

func TestUploadCompletionExecutorFaults(t *testing.T) {
	for _, mode := range []string{"rollback", "commit_eof", "timeout_rollback", "timeout_committed", "commit_eof_unknown_resolution"} {
		t.Run(mode, func(t *testing.T) {
			s := stagedFixture(t)
			e := &completionExecutor{UploadExecutor: s.repo}
			timeout := 10 * time.Second
			switch mode {
			case "rollback":
				e.insideT2 = func(context.Context) error { return io.ErrUnexpectedEOF }
			case "commit_eof", "commit_eof_unknown_resolution":
				e.t2 = func(_ context.Context, run func() error) error {
					if err := run(); err != nil {
						return err
					}
					return io.ErrUnexpectedEOF
				}
				if mode == "commit_eof_unknown_resolution" {
					e.t3 = func(context.Context, func() error) error { return errors.New("primary unavailable") }
				}
			case "timeout_rollback":
				timeout = time.Second
				e.insideT2 = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
			case "timeout_committed":
				timeout = time.Second
				e.t2 = func(ctx context.Context, run func() error) error {
					if err := run(); err != nil {
						return err
					}
					<-ctx.Done()
					return ctx.Err()
				}
			}
			f := s.finalizer(t, e, s.blobs, timeout)
			out, err := f.Finalize(t.Context(), s.owner, s.id, s.content)
			if mode == "commit_eof_unknown_resolution" {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				require.Empty(t, out.State)
				s.check(t, files.UploadCommitted, 1)
				e.t3 = nil
				out, err = f.Resolve(t.Context(), s.owner, s.id)
				require.NoError(t, err)
				require.Equal(t, files.UploadCommitted, out.State)
			} else if mode == "commit_eof" || mode == "timeout_committed" {
				require.NoError(t, err)
				require.Equal(t, files.UploadCommitted, out.State)
				require.Equal(t, s.op.FileID, out.File.ID)
				s.check(t, files.UploadCommitted, 1)
				require.ErrorIs(t, maintenance.NewUploadCleanup(s.repo, s.blobs).Cleanup(t.Context(), s.owner, s.id), files.ErrUploadCleanupDenied)
			} else {
				require.Error(t, err)
				require.Equal(t, files.UploadAborted, out.State)
				s.check(t, files.UploadAborted, 0)
				// Only this explicit fresh primary confirmation may delete bytes.
				require.NoError(t, maintenance.NewUploadCleanup(s.repo, s.blobs).Cleanup(t.Context(), s.owner, s.id))
				_, _, err = s.blobs.Open(t.Context(), s.op.StorageKey)
				require.Error(t, err)
			}
		})
	}
}

func TestUploadUnknownAbortCommitAndUnavailableResolution(t *testing.T) {
	s := stagedFixture(t)
	e := &completionExecutor{UploadExecutor: s.repo, t3: func(_ context.Context, run func() error) error {
		if err := run(); err != nil {
			return err
		}
		return io.ErrUnexpectedEOF
	}}
	f := s.finalizer(t, e, s.blobs, 10*time.Second)
	out, err := f.Cancel(t.Context(), s.owner, s.id)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Empty(t, out.State)
	s.check(t, files.UploadAborted, 0) // DB knows, caller does not.
	e.t3 = func(context.Context, func() error) error { return errors.New("primary unavailable") }
	out, err = f.Resolve(t.Context(), s.owner, s.id)
	require.Error(t, err)
	require.Empty(t, out.State)
	s.check(t, files.UploadAborted, 0)
	e.t3 = nil
	out, err = f.Resolve(t.Context(), s.owner, s.id)
	require.NoError(t, err)
	require.Equal(t, files.UploadAborted, out.State)
	s.check(t, files.UploadAborted, 0)
}

// Give T2 its own named pool so the observer can identify its PostgreSQL backend
// without exposing transaction internals or relying on timing/sleeps.
func namedCompletionRepo(t *testing.T) (*files.UploadOperations, string) {
	t.Helper()
	u, err := url.Parse(testDSN)
	require.NoError(t, err)
	name := "completion_" + uuid.NewString()
	q := u.Query()
	q.Set("application_name", name)
	u.RawQuery = q.Encode()
	db, err := sql.Open("pgx", u.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return files.NewUploadOperations(db), name
}

type completionResult struct {
	out upload.Completion
	err error
}

func TestUploadResolverWaitsForLiveT2(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(fmt.Sprintf("rollback=%v", rollback), func(t *testing.T) {
			s := stagedFixture(t)
			repo, name := namedCompletionRepo(t)
			locked, release := make(chan struct{}), make(chan struct{})
			ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
			defer stop()
			e := &completionExecutor{UploadExecutor: repo, insideT2: func(ctx context.Context) error {
				close(locked)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
				if rollback {
					return io.ErrUnexpectedEOF
				}
				return nil
			}}
			f := s.finalizer(t, e, s.blobs, 15*time.Second)
			done := make(chan completionResult, 1)
			go func() { out, err := f.Finalize(ctx, s.owner, s.id, s.content); done <- completionResult{out, err} }()
			select {
			case <-locked:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			var pid int
			require.NoError(t, testDB.QueryRow(`SELECT pid FROM pg_stat_activity WHERE application_name=$1 AND state='idle in transaction'`, name).Scan(&pid))
			resolver := s.finalizer(t, s.repo, s.blobs, 15*time.Second)
			resolved := make(chan completionResult, 1)
			go func() { out, err := resolver.Resolve(ctx, s.owner, s.id); resolved <- completionResult{out, err} }()
			waitBlocked(t, pid, "SELECT quota_bytes FROM users%")
			s.check(t, files.UploadPending, 0) // live uncommitted T2 is invisible
			close(release)
			got := <-resolved
			require.NoError(t, got.err)
			finished := <-done
			if rollback {
				require.ErrorIs(t, finished.err, io.ErrUnexpectedEOF)
				require.Equal(t, files.UploadAborted, got.out.State)
				s.check(t, files.UploadAborted, 0)
			} else {
				require.NoError(t, finished.err)
				require.Equal(t, files.UploadCommitted, got.out.State)
				s.check(t, files.UploadCommitted, 1)
			}
		})
	}
}

func TestUploadCompletionAbortFirstAndReplay(t *testing.T) {
	for _, removed := range []string{"aborted", "active", "soft_deleted", "purged"} {
		t.Run(removed, func(t *testing.T) {
			s := stagedFixture(t)
			f := s.finalizer(t, s.repo, s.blobs, 10*time.Second)
			if removed == "aborted" {
				out, err := f.Cancel(t.Context(), s.owner, s.id)
				require.NoError(t, err)
				require.Equal(t, files.UploadAborted, out.State)
			} else {
				_, err := f.Finalize(t.Context(), s.owner, s.id, s.content)
				require.NoError(t, err)
				if removed == "soft_deleted" {
					_, err = testDB.Exec(`UPDATE files SET deleted_at=clock_timestamp() WHERE id=$1`, s.op.FileID)
					require.NoError(t, err)
				}
				if removed == "purged" {
					_, err = testDB.Exec(`DELETE FROM files WHERE id=$1`, s.op.FileID)
					require.NoError(t, err)
				}
			}
			for range 2 {
				out, err := f.Finalize(t.Context(), s.owner, s.id, s.content)
				switch removed {
				case "aborted":
					require.ErrorIs(t, err, files.ErrUploadTerminal)
					require.Equal(t, files.UploadAborted, out.State)
					s.check(t, files.UploadAborted, 0)
				case "active":
					require.NoError(t, err)
					require.Equal(t, s.op.FileID, out.File.ID)
					s.check(t, files.UploadCommitted, 1)
				default:
					require.True(t, apperr.IsNotFound(err), "%v", err)
					require.Equal(t, files.UploadCommitted, out.State)
					require.Nil(t, out.File)
					count := 1
					if removed == "purged" {
						count = 0
					}
					s.check(t, files.UploadCommitted, count)
				}
			}
		})
	}
}

type gatedBlobReader struct {
	upload.BlobReader
	entered, release chan struct{}
}

func (b gatedBlobReader) Open(ctx context.Context, key string) (io.ReadSeekCloser, int64, error) {
	close(b.entered)
	select {
	case <-b.release:
		return b.BlobReader.Open(ctx, key)
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
}

func TestUploadCompletionRechecksQuotaAndFolder(t *testing.T) {
	for _, kind := range []string{"quota", "folder"} {
		t.Run(kind, func(t *testing.T) {
			s := stagedFixture(t)
			var folder uuid.UUID
			if kind == "folder" {
				// Create a NEW immutable intent in a real folder; never mutate T1.
				h := newHarness(t)
				svc := files.NewService(files.NewPostgresRepository(testDB), database.NewTransactor(testDB), s.blobs, 1<<20, h.log)
				f, err := svc.CreateFolder(t.Context(), s.owner, "target", nil)
				require.NoError(t, err)
				folder = f.ID
				s.id = uuid.New()
				s.op.ID = s.id
				s.op.FileID = uuid.New()
				s.op.StorageKey = storage.NewKey()
				s.op.FolderID = &folder
				require.NoError(t, s.repo.WithTx(t.Context(), s.owner, s.id, func(tx *files.UploadOperationTx) error {
					var err error
					s.op, err = tx.Create(files.UploadIntent{FileID: s.op.FileID, StorageKey: s.op.StorageKey, Name: "in folder", FolderID: &folder, TTL: time.Hour})
					return err
				}))
				_, err = s.blobs.PutUpload(t.Context(), storage.UploadIdentity{OperationID: s.id, Key: s.op.StorageKey}, bytes.NewReader(s.payload))
				require.NoError(t, err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			f := s.finalizer(t, s.repo, gatedBlobReader{s.blobs, entered, release}, 10*time.Second)
			done := make(chan completionResult, 1)
			go func() {
				out, err := f.Finalize(t.Context(), s.owner, s.id, s.content)
				done <- completionResult{out, err}
			}()
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("verification barrier not reached")
			}
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			if kind == "quota" {
				// A competing ordinary upload consumes the remaining quota under
				// the same users lock while verification is outside SQL.
				h := newHarness(t)
				svc := files.NewService(files.NewPostgresRepository(testDB), database.NewTransactor(testDB), s.blobs, 1<<20, h.log)
				policy := integrationUploadPolicy()
				policy.MaxUploadBytes = 1 << 20
				pipeline, err := upload.NewPipeline(s.repo, s.repo, s.blobs, policy)
				require.NoError(t, err)
				svc, err = svc.WithUploader(pipeline)
				require.NoError(t, err)
				_, err = svc.Upload(t.Context(), files.UploadInput{OwnerID: s.owner, Name: "competitor", Reader: bytes.NewReader(make([]byte, 1<<20))})
				require.NoError(t, err)
			} else {
				h := newHarness(t)
				svc := files.NewService(files.NewPostgresRepository(testDB), database.NewTransactor(testDB), s.blobs, 1<<20, h.log)
				require.NoError(t, svc.DeleteFolder(t.Context(), s.owner, folder))
			}
			close(release)
			got := <-done
			require.Error(t, got.err)
			require.Equal(t, files.UploadAborted, got.out.State)
			if kind == "folder" {
				require.True(t, apperr.IsNotFound(got.err))
			}
			s.check(t, files.UploadAborted, 0)
			var dangling int
			require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM files f JOIN folders d ON d.id=f.folder_id WHERE f.owner_id=$1 AND f.deleted_at IS NULL AND d.deleted_at IS NOT NULL`, s.owner).Scan(&dangling))
			require.Zero(t, dangling)
		})
	}
}

func TestUploadCompletionExpiry(t *testing.T) {
	for _, phase := range []string{"owner_lock", "conditional_update"} {
		t.Run(phase, func(t *testing.T) {
			s := stagedFixtureWithTTL(t, 3*time.Second)
			e := &completionExecutor{UploadExecutor: s.repo}
			holder, err := testDB.Conn(t.Context())
			require.NoError(t, err)
			defer holder.Close()
			var pid int
			require.NoError(t, holder.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid))
			var release func()
			const key = 209026
			if phase == "conditional_update" {
				_, err = holder.ExecContext(t.Context(), `SELECT pg_advisory_lock($1)`, key)
				require.NoError(t, err)
				release = func() {
					_, err := holder.ExecContext(t.Context(), `SELECT pg_advisory_unlock($1)`, key)
					require.NoError(t, err)
				}
				installUploadTestTrigger(t, "files", fmt.Sprintf(`IF NEW.upload_operation_id='%s'::uuid THEN PERFORM pg_advisory_xact_lock(%d); END IF;`, s.id, key))
			} else {
				// Start holding users only after preflight/verification, before T2.
				ready, allow := make(chan struct{}), make(chan struct{})
				e.t2 = func(ctx context.Context, run func() error) error {
					close(ready)
					select {
					case <-allow:
						return run()
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				f := s.finalizer(t, e, s.blobs, 15*time.Second)
				done := make(chan completionResult, 1)
				go func() {
					out, err := f.Finalize(t.Context(), s.owner, s.id, s.content)
					done <- completionResult{out, err}
				}()
				select {
				case <-ready:
				case <-time.After(10 * time.Second):
					t.Fatal("T2 barrier not reached")
				}
				blocker, err := holder.BeginTx(t.Context(), nil)
				require.NoError(t, err)
				defer blocker.Rollback()
				_, err = blocker.Exec(`SELECT id FROM users WHERE id=$1 FOR UPDATE`, s.owner)
				require.NoError(t, err)
				close(allow)
				waitBlocked(t, pid, "SELECT quota_bytes FROM users%")
				waitUploadExpiry(t, s.op.ExpiresAt)
				require.NoError(t, blocker.Commit())
				got := <-done
				require.ErrorIs(t, got.err, files.ErrUploadExpired)
				require.Equal(t, files.UploadAborted, got.out.State)
				s.check(t, files.UploadAborted, 0)
				return
			}
			defer release()
			f := s.finalizer(t, e, s.blobs, 15*time.Second)
			done := make(chan completionResult, 1)
			go func() {
				out, err := f.Finalize(t.Context(), s.owner, s.id, s.content)
				done <- completionResult{out, err}
			}()
			waitBlocked(t, pid, "INSERT INTO files%")
			waitUploadExpiry(t, s.op.ExpiresAt)
			release()
			got := <-done
			require.ErrorIs(t, got.err, files.ErrUploadExpired)
			require.Equal(t, files.UploadAborted, got.out.State)
			s.check(t, files.UploadAborted, 0)
		})
	}
}

func waitUploadExpiry(t *testing.T, expiry time.Time) {
	t.Helper()
	require.Eventually(t, func() bool {
		var expired bool
		err := testDB.QueryRow(`SELECT clock_timestamp() >= $1`, expiry).Scan(&expired)
		return err == nil && expired
	}, 5*time.Second, 10*time.Millisecond)
}

func TestUploadResolutionTimeoutPreservesLiveT2(t *testing.T) {
	s := stagedFixture(t)
	repo, name := namedCompletionRepo(t)
	locked, release := make(chan struct{}), make(chan struct{})
	e := &completionExecutor{UploadExecutor: repo, insideT2: func(ctx context.Context) error {
		close(locked)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	f := s.finalizer(t, e, s.blobs, 15*time.Second)
	done := make(chan completionResult, 1)
	go func() {
		out, err := f.Finalize(t.Context(), s.owner, s.id, s.content)
		done <- completionResult{out, err}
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
	case <-time.After(10 * time.Second):
		t.Fatal("T2 barrier not reached")
	}
	var pid int
	require.NoError(t, testDB.QueryRow(`SELECT pid FROM pg_stat_activity WHERE application_name=$1 AND state='idle in transaction'`, name).Scan(&pid))
	resolver, err := upload.NewFinalizer(s.repo, s.blobs, upload.CompletionPolicy{MaxUploadBytes: 1 << 20, FinalizeTimeout: 10 * time.Second, ResolutionTimeout: time.Second})
	require.NoError(t, err)
	resolved := make(chan completionResult, 1)
	go func() {
		out, err := resolver.Cancel(t.Context(), s.owner, s.id)
		resolved <- completionResult{out, err}
	}()
	waitBlocked(t, pid, "SELECT quota_bytes FROM users%")
	got := <-resolved
	require.Error(t, got.err)
	require.Empty(t, got.out.State)
	s.check(t, files.UploadPending, 0)
	close(release)
	got = <-done
	require.NoError(t, got.err)
	s.check(t, files.UploadCommitted, 1)
	out, err := resolver.Resolve(t.Context(), s.owner, s.id)
	require.NoError(t, err)
	require.Equal(t, files.UploadCommitted, out.State)
}

func TestUploadCompletionRejectsIncorrectContent(t *testing.T) {
	for _, kind := range []string{"size", "hash", "mime", "max_size"} {
		t.Run(kind, func(t *testing.T) {
			s := stagedFixture(t)
			content := s.content
			switch kind {
			case "size":
				content.Size--
			case "hash":
				content.SHA256 = make([]byte, sha256.Size)
			case "mime":
				content.MIME = "application/json"
			case "max_size":
				content.Size = 1<<20 + 1
			}
			out, err := s.finalizer(t, s.repo, s.blobs, 10*time.Second).Finalize(t.Context(), s.owner, s.id, content)
			require.Error(t, err)
			require.Equal(t, files.UploadAborted, out.State)
			s.check(t, files.UploadAborted, 0)
		})
	}
}

func TestUploadCompletionConcurrentReplay(t *testing.T) {
	s := stagedFixture(t)
	f := s.finalizer(t, s.repo, s.blobs, 10*time.Second)
	start := make(chan struct{})
	done := make(chan completionResult, 2)
	for range 2 {
		go func() {
			<-start
			out, err := f.Finalize(t.Context(), s.owner, s.id, s.content)
			done <- completionResult{out, err}
		}()
	}
	close(start)
	for range 2 {
		got := <-done
		require.NoError(t, got.err)
		require.Equal(t, s.op.FileID, got.out.File.ID)
	}
	s.check(t, files.UploadCommitted, 1)
}

func TestUploadResolutionRejectsMissingOrInconsistentIntent(t *testing.T) {
	s := stagedFixture(t)
	f := s.finalizer(t, s.repo, s.blobs, 10*time.Second)
	out, err := f.Resolve(t.Context(), s.owner, uuid.New())
	require.True(t, apperr.IsNotFound(err))
	require.Empty(t, out.State)
	s.check(t, files.UploadPending, 0)
	// Simulate a rogue legacy writer using the reserved key without linking the
	// journal. This inconsistency is never permission to abort/delete its bytes.
	_, err = files.NewPostgresRepository(testDB).CreateFile(t.Context(), files.File{
		OwnerID: s.owner, Name: "inconsistent", StorageKey: s.op.StorageKey,
		Size: s.content.Size, MIME: s.content.MIME, SHA256: s.content.SHA256,
	})
	require.NoError(t, err)
	out, err = f.Cancel(t.Context(), s.owner, s.id)
	require.ErrorIs(t, err, files.ErrUploadReferenced)
	require.Empty(t, out.State)
	s.check(t, files.UploadPending, 0)
}
