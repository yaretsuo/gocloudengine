//go:build integration

package integration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type beta5Tx func(context.Context, func(context.Context, database.Querier) error) error

func (fn beta5Tx) WithTx(ctx context.Context, work func(context.Context, database.Querier) error) error {
	return fn(ctx, work)
}

type beta5CandidateBarrier struct {
	maintenance.Store
	entered chan struct{}
	release chan struct{}
}

func (b beta5CandidateBarrier) ExpiredFiles(ctx context.Context, cutoff time.Time, after *maintenance.VictimCursor, limit int) ([]maintenance.FileRef, error) {
	rows, err := b.Store.ExpiredFiles(ctx, cutoff, after, limit)
	if err != nil || len(rows) == 0 {
		return rows, err
	}
	close(b.entered)
	return rows, beta5Wait(ctx, b.release)
}

type beta5UnlinkBarrier struct {
	*storage.Local
	entered chan struct{}
	release chan struct{}
}

func (b beta5UnlinkBarrier) Delete(ctx context.Context, key string) error {
	if err := b.Local.Delete(ctx, key); err != nil {
		return err
	}
	close(b.entered)
	return beta5Wait(ctx, b.release)
}

func beta5Wait(ctx context.Context, barrier <-chan struct{}) error {
	select {
	case <-barrier:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func beta5Await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case result := <-ch:
		return result
	case <-ctx.Done():
		t.Fatal("transaction did not reach its barrier")
		var zero T
		return zero
	}
}

type beta5Tree struct {
	*recoveryFixture
	root, file uuid.UUID
	key        string
	tx         *database.SQLTransactor
	store      *maintenance.PostgresStore
	service    *files.Service
}

func beta5DeletedTree(t *testing.T) beta5Tree {
	t.Helper()
	s := newRecoveryFixture(t)
	repo := files.NewPostgresRepository(s.db)
	tx := database.NewTransactor(s.db)
	svc := files.NewService(repo, tx, s.blobs, 0, nil)
	root, err := svc.CreateFolder(t.Context(), s.owner, "tree", nil)
	require.NoError(t, err)
	dir, err := svc.CreateFolder(t.Context(), s.owner, "nested", &root.ID)
	require.NoError(t, err)
	file, err := repo.CreateFile(t.Context(), files.File{
		OwnerID: s.owner, FolderID: &dir.ID, Name: "payload", Size: 7, MIME: "text/plain",
		SHA256: operationContent().SHA256, StorageKey: storage.NewKey(),
	})
	require.NoError(t, err)
	_, err = s.blobs.Put(t.Context(), file.StorageKey, strings.NewReader("payload"))
	require.NoError(t, err)
	require.NoError(t, svc.DeleteFolder(t.Context(), s.owner, root.ID))
	// Simulate an existing sweep with shorter retention than the restoring
	// process, including a restart with a changed configuration.
	_, err = s.db.Exec(`WITH aged AS (
	 UPDATE folders SET deleted_at=statement_timestamp()-interval '1 hour' WHERE trash_root_id=$1
	) UPDATE files SET deleted_at=statement_timestamp()-interval '1 hour' WHERE trash_root_id=$1`, root.ID)
	require.NoError(t, err)
	return beta5Tree{s, root.ID, file.ID, file.StorageKey, tx, maintenance.NewPostgresStore(s.db), svc}
}

func (s beta5Tree) janitor(store maintenance.Store, tx database.Transactor, blobs storage.Storage) *maintenance.Service {
	return maintenance.New(store, tx, blobs, nil, time.Minute, nil)
}

func (s beta5Tree) assertDownload(t *testing.T) {
	t.Helper()
	blob, err := s.service.Download(t.Context(), s.owner, s.file)
	require.NoError(t, err)
	require.EqualValues(t, 7, blob.Size)
	require.NoError(t, blob.Body.Close())
}

func TestBeta5RestoreJanitorBarriers(t *testing.T) {
	t.Run("restore holds owner lock", func(t *testing.T) {
		s := beta5DeletedTree(t)
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		gated := beta5Tx(func(ctx context.Context, work func(context.Context, database.Querier) error) error {
			return s.tx.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
				if err := work(ctx, q); err != nil {
					return err
				}
				close(entered)
				return beta5Wait(ctx, release)
			})
		})
		svc := files.NewService(files.NewPostgresRepository(s.db), gated, s.blobs, 0, nil)
		go func() { done <- svc.Restore(t.Context(), s.owner, s.root, "folder", files.TrashRestore{}) }()
		beta5Await(t, entered)
		j := s.janitor(s.store, s.tx, s.blobs)
		stats, err := j.RunOnce(t.Context())
		require.Error(t, err)
		require.EqualValues(t, 1, stats.FileAttempts)
		require.Zero(t, stats.Files)
		close(release)
		require.NoError(t, beta5Await(t, done))
		_, err = j.RunOnce(t.Context())
		require.NoError(t, err)
		s.assertDownload(t)
	})

	t.Run("stale candidate after restore commit", func(t *testing.T) {
		s := beta5DeletedTree(t)
		barrier := beta5CandidateBarrier{s.store, make(chan struct{}), make(chan struct{})}
		j := s.janitor(barrier, s.tx, s.blobs)
		done := make(chan error, 1)
		go func() {
			_, err := j.RunOnce(t.Context())
			done <- err
		}()
		beta5Await(t, barrier.entered)
		require.NoError(t, s.service.Restore(t.Context(), s.owner, s.root, "folder", files.TrashRestore{}))
		close(barrier.release)
		require.NoError(t, beta5Await(t, done))
		s.assertDownload(t)
	})

	t.Run("claim survives post-unlink SQL rollback", func(t *testing.T) {
		s := beta5DeletedTree(t)
		expired := s.service.WithTrashRetention(time.Minute)
		var expiredError *apperr.Error
		require.ErrorAs(t, expired.Restore(t.Context(), s.owner, s.root, "folder", files.TrashRestore{}), &expiredError)
		require.Equal(t, "trash_expired", expiredError.Code)

		_, err := s.db.Exec(`CREATE FUNCTION fail_metadata_delete() RETURNS trigger LANGUAGE plpgsql AS
			$$ BEGIN RAISE EXCEPTION 'injected SQL delete failure'; END $$;
			CREATE TRIGGER fail_delete BEFORE DELETE ON files FOR EACH ROW EXECUTE FUNCTION fail_metadata_delete()`)
		require.NoError(t, err)
		blobs := beta5UnlinkBarrier{s.blobs, make(chan struct{}), make(chan struct{})}
		j := s.janitor(s.store, s.tx, blobs)
		purged, restored := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := j.RunOnce(t.Context())
			purged <- err
		}()
		beta5Await(t, blobs.entered)
		go func() { restored <- s.service.Restore(t.Context(), s.owner, s.root, "folder", files.TrashRestore{}) }()
		// Observe the actual PostgreSQL lock wait before releasing the unlink barrier.
		require.Eventually(t, func() bool {
			var waiting bool
			err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_stat_activity
				WHERE datname=current_database() AND query='SELECT 1 FROM users WHERE id = $1 AND deletion_started_at IS NULL FOR UPDATE'
				AND cardinality(pg_blocking_pids(pid))>0)`).Scan(&waiting)
			return err == nil && waiting
		}, 3*time.Second, 5*time.Millisecond)
		close(blobs.release)
		require.ErrorContains(t, beta5Await(t, purged), "injected SQL delete failure")
		require.ErrorAs(t, beta5Await(t, restored), &expiredError)
		require.Equal(t, "trash_expired", expiredError.Code)
		_, err = s.blobs.Stat(t.Context(), s.key)
		require.ErrorIs(t, err, storage.ErrNotFound)
		var retained int
		require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM files WHERE id=$1 AND deleted_at IS NOT NULL`, s.file).Scan(&retained))
		require.Equal(t, 1, retained)
		_, err = s.db.Exec(`DROP TRIGGER fail_delete ON files`)
		require.NoError(t, err)
		restarted := s.janitor(s.store, s.tx, s.blobs)
		stats, err := restarted.RunOnce(t.Context())
		require.NoError(t, err)
		require.EqualValues(t, 1, stats.Files)
		require.EqualValues(t, 2, stats.Folders)
		var used int64
		require.NoError(t, s.db.QueryRow(`SELECT COALESCE(sum(size),0) FROM files WHERE owner_id=$1`, s.owner).Scan(&used))
		require.Zero(t, used)
	})

	t.Run("unknown claim commit starts no unlink", func(t *testing.T) {
		s := beta5DeletedTree(t)
		injected := errors.New("injected unknown claim outcome")
		uncertain := beta5Tx(func(ctx context.Context, work func(context.Context, database.Querier) error) error {
			if err := s.tx.WithTx(ctx, work); err != nil {
				return err
			}
			return injected
		})
		j := s.janitor(s.store, uncertain, s.blobs)
		_, err := j.RunOnce(t.Context())
		require.ErrorIs(t, err, injected)
		_, err = s.blobs.Stat(t.Context(), s.key)
		require.NoError(t, err)
		var expired *apperr.Error
		require.ErrorAs(t, s.service.Restore(t.Context(), s.owner, s.root, "folder", files.TrashRestore{}), &expired)
		require.Equal(t, "trash_expired", expired.Code)
	})
}

func TestBeta5LegacyTrashUpgrade(t *testing.T) {
	s := newRecoveryFixture(t)
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 22
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 21
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 20
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 19
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 18
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 17
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 16
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 15
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 14
	require.NoError(t, database.Down(t.Context(), s.db))
	require.NoError(t, database.Down(t.Context(), s.db))
	folder, intact, missing := uuid.New(), uuid.New(), uuid.New()
	key := storage.NewKey()
	_, err := s.blobs.Put(t.Context(), key, strings.NewReader("payload"))
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO folders(id,owner_id,name,deleted_at) VALUES($1,$2,'legacy',statement_timestamp())`, folder, s.owner)
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO files(id,owner_id,folder_id,name,size,mime,sha256,storage_key,deleted_at)
		SELECT fixture.id,$1,$2,'legacy file',7,'text/plain',$3,key,deleted_at
		FROM folders CROSS JOIN (VALUES ($4::uuid,$5::text),($6::uuid,$7::text)) fixture(id,key)
		WHERE folders.id=$2`, s.owner, folder, operationContent().SHA256, intact, key, missing, storage.NewKey())
	require.NoError(t, err)
	require.NoError(t, database.Up(t.Context(), s.db))
	svc := files.NewService(files.NewPostgresRepository(s.db), database.NewTransactor(s.db), s.blobs, 0, nil)
	require.NoError(t, svc.Restore(t.Context(), s.owner, folder, "folder", files.TrashRestore{}))
	_, err = svc.Get(t.Context(), s.owner, intact)
	require.True(t, apperr.IsNotFound(err), "timestamps alone cannot identify legacy deletion batches")
	require.NoError(t, svc.Restore(t.Context(), s.owner, intact, "file", files.TrashRestore{}))
	var gone *apperr.Error
	require.ErrorAs(t, svc.Restore(t.Context(), s.owner, missing, "file", files.TrashRestore{}), &gone)
	require.Equal(t, "trash_content_missing", gone.Code)
}
