//go:build integration

package integration

import (
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

// Mirror the OCI process limits. The same budget serves uploads and copies.
func copyRuntimeBudget(t *testing.T, store *storage.Local) *resource.UploadBudget {
	t.Helper()
	l := resource.Defaults()
	l.Uploads, l.UploadsPerUser = 2, 1
	budget, err := resource.NewUploadBudget(l, 0, store.Capacity)
	require.NoError(t, err)
	return budget
}

// Only the file service uses this wrapper. Finalizer verification opens a
// separate immutable object via the pipeline's own storage.
type copySources struct {
	*storage.Local
	attempts, opened, closed atomic.Int32
	fail                     bool
}

func (s *copySources) Open(ctx context.Context, key string) (io.ReadSeekCloser, int64, error) {
	s.attempts.Add(1)
	if s.fail {
		return nil, 0, storage.ErrNotFound
	}
	body, n, err := s.Local.Open(ctx, key)
	if err != nil {
		return nil, 0, err
	}
	s.opened.Add(1)
	return &countedSource{body, &s.closed}, n, nil
}

type countedSource struct {
	io.ReadSeekCloser
	closed *atomic.Int32
}

func (r *countedSource) Close() error {
	err := r.ReadSeekCloser.Close()
	r.closed.Add(1)
	return err
}

func TestCopySharedRuntimeAdmission(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newDBHarness(t, f.db, f.blobs, nil, false)
	type source struct {
		owner, id uuid.UUID
		token     string
	}
	var users [3]source
	for i := range users {
		u, token := h.userToken(t, 4096)
		users[i] = source{u.ID, batchFile(t, h, token, "source", "abc", "").ID, token}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	budget := copyRuntimeBudget(t, f.blobs)
	sources := &copySources{Local: f.blobs}
	arrived := make(chan struct{}, 2)
	proceed := make(chan struct{}, 2)
	store := copyStore{f.blobs, func(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
		select {
		case arrived <- struct{}{}:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		select {
		case <-proceed:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		return f.blobs.PutUpload(ctx, id, r)
	}}
	j := f.repo.WithDiskLimits(resource.Defaults(), f.blobs.Capacity)
	p, err := upload.NewPipeline(j, j, store, integrationUploadPolicy())
	require.NoError(t, err)
	p = p.WithResources(budget)
	svc, err := files.NewService(files.NewPostgresRepository(f.db), database.NewTransactor(f.db), sources, testMaxUpload, nil).WithUploader(p)
	require.NoError(t, err)
	httpUploads := newDBHarness(t, f.db, f.blobs, func(*files.UploadOperations, *storage.Local, upload.Policy) (files.UploadWriter, error) {
		return p, nil
	}, false)
	done := make(chan error, 2)
	start := func(u source, ordinary bool) {
		t.Helper()
		go func() {
			var err error
			if ordinary {
				_, err = p.Upload(ctx, files.UploadInput{OwnerID: u.owner, Name: "ordinary", Reader: strings.NewReader("abc")})
			} else {
				_, err = svc.Copy(ctx, u.owner, u.id, nil)
			}
			done <- err
		}()
		select {
		case <-arrived:
		case err := <-done:
			t.Fatalf("unexpected early completion: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	check := func(active, readers int) {
		t.Helper()
		slots, _ := budget.Snapshot()
		require.Equal(t, active, slots)
		require.EqualValues(t, readers, sources.opened.Load()-sources.closed.Load())
	}
	denied := func(u source, code string) {
		t.Helper()
		before := sources.attempts.Load()
		_, err := svc.Copy(ctx, u.owner, u.id, nil)
		var app *apperr.Error
		require.ErrorAs(t, err, &app)
		require.Equal(t, code, app.Code)
		require.Equal(t, before, sources.attempts.Load(), "rejected copy must never open the source")
	}
	start(users[0], false)
	check(1, 1)
	denied(users[0], "resource_uploads_user")
	status, data := httpUploads.upload(t, users[0].token, "denied", []byte("x"), "")
	require.Equal(t, 503, status, string(data))
	require.Contains(t, string(data), "resource_uploads_user")
	start(users[1], false)
	check(2, 2)
	denied(users[2], "resource_uploads_global")
	check(2, 2)
	for range 2 {
		proceed <- struct{}{}
		require.NoError(t, <-done)
	}
	check(0, 0)
	start(users[0], true)
	denied(users[0], "resource_uploads_user")
	start(users[1], false)
	check(2, 1)
	denied(users[2], "resource_uploads_global")
	for range 2 {
		proceed <- struct{}{}
		require.NoError(t, <-done)
	}
	check(0, 0)
	require.EqualValues(t, 3, sources.opened.Load())
	require.Equal(t, sources.opened.Load(), sources.closed.Load())
}

func TestCopySourceFailureReleasesSlot(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newDBHarness(t, f.db, f.blobs, nil, false)
	owner, token := h.userToken(t, 4096)
	src := batchFile(t, h, token, "source", "abc", "")
	budget := copyRuntimeBudget(t, f.blobs)
	pipeline, err := upload.NewPipeline(f.repo, f.repo, f.blobs, integrationUploadPolicy())
	require.NoError(t, err)
	for _, mode := range []string{"no_budget", "foreign", "open", "commit"} {
		t.Run(mode, func(t *testing.T) {
			sources := &copySources{Local: f.blobs, fail: mode == "open"}
			user := owner.ID
			if mode == "foreign" {
				user = f.owner
			}
			txDB := f.db
			var dropped *atomic.Bool
			if mode == "commit" {
				txDB, dropped = dropCommitReply(t, f.dsn, 1)
			}
			p := pipeline
			if mode != "no_budget" {
				p = p.WithResources(budget)
			}
			svc, err := files.NewService(files.NewPostgresRepository(f.db), database.NewTransactor(txDB), sources, testMaxUpload, nil).WithUploader(p)
			require.NoError(t, err)
			_, err = svc.Copy(t.Context(), user, src.ID, nil)
			require.Error(t, err)
			switch mode {
			case "foreign", "no_budget":
				require.Zero(t, sources.attempts.Load())
			case "open":
				require.EqualValues(t, 1, sources.attempts.Load())
			case "commit":
				require.True(t, dropped.Load())
				require.EqualValues(t, 1, sources.opened.Load())
			}
			require.Equal(t, sources.opened.Load(), sources.closed.Load())
			active, _ := budget.Snapshot()
			require.Zero(t, active)
			var count int
			require.NoError(t, f.db.QueryRow("SELECT count(*) FROM upload_operations WHERE owner_id=$1", owner.ID).Scan(&count))
			require.Equal(t, 1, count, "only the original upload should exist")
		})
	}
}
