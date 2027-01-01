//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func b6ID(n int) uuid.UUID { return uuid.MustParse(fmt.Sprintf("00000000-0000-0000-0000-%012x", n)) }
func b6Janitor(s *recoveryFixture, blobs storage.Storage) *maintenance.Service {
	return maintenance.New(maintenance.NewPostgresStore(s.db), database.NewTransactor(s.db), blobs, auth.NewPostgresTokenStore(s.db), 7*24*time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

type b6FaultDelete struct {
	*storage.Local
	fails       map[string]bool
	calls       atomic.Int64
	afterUnlink bool
}

func (b *b6FaultDelete) Delete(ctx context.Context, key string) error {
	b.calls.Add(1)
	if b.fails[key] {
		if b.afterUnlink {
			if err := b.Local.Delete(ctx, key); err != nil {
				return err
			}
		}
		return errors.New("injected delete/sync failure")
	}
	return b.Local.Delete(ctx, key)
}
func b6Trash(t *testing.T, s *recoveryFixture, n int) string {
	t.Helper()
	key := "00/00/" + b6ID(n).String()
	_, err := s.blobs.Put(t.Context(), key, strings.NewReader("payload"))
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO files(id,owner_id,name,size,mime,sha256,storage_key,deleted_at) VALUES($1,$2,'trash',7,'text/plain',$3,$4,'2026-01-01')`, b6ID(n), s.owner, operationContent().SHA256, key)
	require.NoError(t, err)
	return key
}
func TestB6JanitorSkipsFailuresAndHonorsOwnerLock(t *testing.T) {
	s := newRecoveryFixture(t)
	bad := b6Trash(t, s, 1)
	for n := 2; n <= 205; n++ {
		b6Trash(t, s, n)
	}
	blobs := &b6FaultDelete{Local: s.blobs, fails: map[string]bool{bad: true}}
	j := b6Janitor(s, blobs)
	stats, err := j.RunOnce(t.Context())
	require.Error(t, err)
	require.EqualValues(t, 204, stats.Files)
	require.EqualValues(t, 205, stats.FileAttempts)
	var count int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM files`).Scan(&count))
	require.Equal(t, 1, count)
	require.NoError(t, s.blobs.Health(t.Context()))
	_, err = s.blobs.Stat(t.Context(), bad)
	require.NoError(t, err)
	// Busy owner must not permit physical deletion or reverse the lock order.
	holder, err := s.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer holder.Rollback()
	_, err = holder.Exec(`SELECT id FROM users WHERE id=$1 FOR UPDATE`, s.owner)
	require.NoError(t, err)
	before := blobs.calls.Load()
	stats, err = j.RunOnce(t.Context())
	require.Error(t, err)
	require.EqualValues(t, 1, stats.VictimFailures)
	require.Equal(t, before, blobs.calls.Load())
	require.NoError(t, holder.Commit())
	blobs.fails = nil
	stats, err = j.RunOnce(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, stats.Files)
}
func TestB6JanitorKeepsMetadataUntilDeletionSyncSucceeds(t *testing.T) {
	s := newRecoveryFixture(t)
	key := b6Trash(t, s, 1)
	blobs := &b6FaultDelete{Local: s.blobs, fails: map[string]bool{key: true}, afterUnlink: true}
	j := b6Janitor(s, blobs)
	_, err := j.RunOnce(t.Context())
	require.Error(t, err)
	var count int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM files`).Scan(&count))
	require.Equal(t, 1, count)
	blobs.fails = nil
	stats, err := j.RunOnce(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, stats.Files)
}
func TestB6JanitorDeepChainAndBoundedPass(t *testing.T) {
	s := newRecoveryFixture(t)
	_, err := s.db.Exec(`INSERT INTO folders(id,owner_id,parent_id,name,deleted_at) SELECT md5('deep'||i)::uuid,$1,CASE WHEN i>1 THEN md5('deep'||(i-1))::uuid END,'level-'||i,'2026-01-01' FROM generate_series(1,1100)i`, s.owner)
	require.NoError(t, err)
	j := b6Janitor(s, s.blobs)
	stats, err := j.RunOnce(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1000, stats.Folders)
	require.EqualValues(t, 1000, stats.FolderAttempts)
	require.True(t, stats.BudgetExhausted)
	stats, err = j.RunOnce(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 100, stats.Folders)
	var count int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM folders`).Scan(&count))
	require.Zero(t, count)
}
func TestB6FsckKeysetUnderInsertDelete(t *testing.T) {
	s := newRecoveryFixture(t)
	repo := maintenance.NewPostgresStore(s.db)
	insert := func(n int) {
		_, err := s.db.Exec(`INSERT INTO files(id,owner_id,name,size,mime,sha256,storage_key) VALUES($1,$2,'file',0,'text/plain',decode(repeat('00',32),'hex'),$3)`, b6ID(n), s.owner, "00/00/"+b6ID(n).String())
		require.NoError(t, err)
	}
	for _, n := range []int{2, 4, 6, 8, 10} {
		insert(n)
	}
	end, err := repo.FileScanEnd(t.Context())
	require.NoError(t, err)
	page, err := repo.FilesPage(t.Context(), nil, *end, 2)
	require.NoError(t, err)
	require.Equal(t, b6ID(4), page[1].ID)
	_, err = s.db.Exec(`DELETE FROM files WHERE id=$1`, b6ID(6))
	require.NoError(t, err)
	insert(3)
	insert(7)
	insert(12)
	after := page[1].ID
	page, err = repo.FilesPage(t.Context(), &after, *end, 2)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{b6ID(7), b6ID(8)}, []uuid.UUID{page[0].ID, page[1].ID})
	after = page[1].ID
	page, err = repo.FilesPage(t.Context(), &after, *end, 2)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, b6ID(10), page[0].ID)
}
func TestB6FsckPreservesPendingDuringT2AndCommittedAfterCommit(t *testing.T) {
	s := newRecoveryFixture(t)
	op := s.intent(t, time.Hour)
	s.put(t, op)
	inserted, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.repo.WithTx(t.Context(), s.owner, op.ID, func(tx *files.UploadOperationTx) error {
			if _, err := tx.Finalize(operationContent()); err != nil {
				return err
			}
			close(inserted)
			select {
			case <-release:
				return nil
			case <-t.Context().Done():
				return t.Context().Err()
			}
		})
	}()
	<-inserted
	inspector := maintenance.NewInspector(maintenance.NewPostgresStore(s.db), s.blobs, nil)
	r, err := inspector.Run(t.Context(), maintenance.FsckOptions{})
	require.NoError(t, err)
	require.Zero(t, r.OrphanCount)
	require.Equal(t, 1, r.ManagedObjects)
	close(release)
	require.NoError(t, <-done)
	r, err = inspector.Run(t.Context(), maintenance.FsckOptions{})
	require.NoError(t, err)
	require.Zero(t, r.Problems())
	require.Equal(t, 1, r.HashedFiles)
	require.Equal(t, 1, r.ManagedObjects)
	_, err = inspector.Run(t.Context(), maintenance.FsckOptions{DeleteOrphans: true})
	require.ErrorIs(t, err, maintenance.ErrDestructiveFsckDisabled)
	_, err = s.blobs.Stat(t.Context(), op.StorageKey)
	require.NoError(t, err)
}

type b6AfterPublish struct {
	*storage.Local
	identity storage.UploadIdentity
}

func (b *b6AfterPublish) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	n, err := b.Local.PutUpload(ctx, id, r)
	b.identity = id
	if err != nil {
		return n, err
	}
	return n, fmt.Errorf("%w: injected directory sync uncertainty", storage.ErrPublicationUncertain)
}
func TestB6PublicationErrorUnavailablePrimaryDoesNotDelete(t *testing.T) {
	s := newRecoveryFixture(t)
	blobs := &b6AfterPublish{Local: s.blobs}
	executor := &completionExecutor{UploadExecutor: s.repo, t3: func(context.Context, func() error) error { return errors.New("primary unavailable") }}
	p, err := upload.NewPipeline(s.repo, executor, blobs, integrationUploadPolicy())
	require.NoError(t, err)
	_, err = p.Upload(t.Context(), files.UploadInput{OwnerID: s.owner, Name: "uncertain", Reader: strings.NewReader("payload")})
	require.ErrorIs(t, err, storage.ErrPublicationUncertain)
	var state files.UploadState
	require.NoError(t, s.db.QueryRow(`SELECT state FROM upload_operations WHERE id=$1`, blobs.identity.OperationID).Scan(&state))
	require.Equal(t, files.UploadPending, state)
	_, err = s.blobs.Stat(t.Context(), blobs.identity.Key)
	require.NoError(t, err)
	// Fresh primary resolution authorizes aborted cleanup; no heuristic does.
	require.NoError(t, s.repo.WithResolutionTx(t.Context(), s.owner, blobs.identity.OperationID, func(tx *files.UploadOperationTx) error { _, err := tx.Resolve("failed"); return err }))
	s.worker(t, s.repo, s.blobs, recoveryPolicy()).RunOnce(t.Context())
	_, err = s.blobs.Stat(t.Context(), blobs.identity.Key)
	require.ErrorIs(t, err, storage.ErrNotFound)
}
func TestB6DatabaseOutageForbidsDestructiveMaintenance(t *testing.T) {
	s := newRecoveryFixture(t)
	key := b6Trash(t, s, 1)
	blobs := &b6FaultDelete{Local: s.blobs}
	j := b6Janitor(s, blobs)
	worker := s.worker(t, s.repo, blobs, recoveryPolicy())
	require.NoError(t, s.db.Close())
	_, err := j.RunOnce(t.Context())
	require.Error(t, err)
	require.Error(t, worker.RunOnce(t.Context()))
	require.Zero(t, blobs.calls.Load())
	_, err = s.blobs.Stat(t.Context(), key)
	require.NoError(t, err)
}

func (b *b6FaultDelete) DeleteUpload(ctx context.Context, id storage.UploadIdentity) error {
	b.calls.Add(1)
	return b.Local.DeleteUpload(ctx, id)
}

func TestB6FsckLargePostgresScanAndCancellation(t *testing.T) {
	s := newRecoveryFixture(t)
	_, err := s.db.Exec(`INSERT INTO files(owner_id,name,size,mime,sha256,storage_key,deleted_at)
 SELECT $1,'trash',0,'text/plain',decode(repeat('00',32),'hex'),'00/00/'||md5('large'||i)::uuid::text,'2026-01-01' FROM generate_series(1,30000)i`, s.owner)
	require.NoError(t, err)
	inspector := maintenance.NewInspector(maintenance.NewPostgresStore(s.db), s.blobs, nil)
	r, err := inspector.Run(t.Context(), maintenance.FsckOptions{BatchSize: 128, SampleLimit: 3})
	require.NoError(t, err)
	require.Equal(t, 30000, r.Files)
	require.Equal(t, 30000, r.Trashed)
	require.Zero(t, r.Problems())
	require.Empty(t, r.Missing)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err = inspector.Run(ctx, maintenance.FsckOptions{BatchSize: 128, Progress: func(p maintenance.FsckProgress) {
		if p.Phase == "metadata" {
			cancel()
		}
	}})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 128, r.Files)
}

func TestB6IndexMigrationPreservesExistingRows(t *testing.T) {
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
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 13
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 12
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 11
	_, err := s.db.Exec(`INSERT INTO folders(id,owner_id,name,deleted_at) SELECT md5('upgradefolder'||i)::uuid,$1,'folder-'||i,'2026-01-01' FROM generate_series(1,10000)i`, s.owner)
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO files(owner_id,folder_id,name,size,mime,sha256,storage_key,deleted_at) SELECT $1,md5('upgradefolder'||(i%10000+1))::uuid,'file',0,'text/plain',decode(repeat('00',32),'hex'),'00/00/'||md5('upgradekey'||i)::uuid::text,'2026-01-01' FROM generate_series(1,20000)i`, s.owner)
	require.NoError(t, err)
	for _, version := range []uint{23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 13, 12, 11, 23} {
		if version == 23 {
			require.NoError(t, database.Up(t.Context(), s.db))
		} else {
			require.NoError(t, database.Down(t.Context(), s.db))
		}
		actual, dirty, err := database.Version(t.Context(), s.db)
		require.NoError(t, err)
		require.False(t, dirty)
		require.Equal(t, version, actual)
		var filesCount, foldersCount int
		require.NoError(t, s.db.QueryRow(`SELECT (SELECT count(*) FROM files),(SELECT count(*) FROM folders)`).Scan(&filesCount, &foldersCount))
		require.Equal(t, 20000, filesCount)
		require.Equal(t, 10000, foldersCount)
		var valid bool
		require.NoError(t, s.db.QueryRow(`SELECT bool_and(indisvalid AND indisready) FROM pg_index WHERE indrelid IN('files'::regclass,'folders'::regclass)`).Scan(&valid))
		require.True(t, valid)
	}
}
