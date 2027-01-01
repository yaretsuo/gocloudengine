package maintenance

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type fakeStore struct {
	files       []FileRef
	folderIDs   []uuid.UUID
	folders     int64
	folderCalls int
	shares      int64
	sharesErr   error
	foldersErr  error
}

func (*fakeStore) HistoryKeys(context.Context, FileRef) ([]string, error) { return nil, nil }
func (*fakeStore) DueVersions(context.Context) ([]FileRef, error)         { return nil, nil }
func (*fakeStore) ClaimVersion(context.Context, FileRef) (bool, error)    { panic("unexpected claim") }
func (*fakeStore) LockedVersion(context.Context, FileRef) (string, error) {
	panic("unexpected version read")
}
func (*fakeStore) DeleteVersion(context.Context, uuid.UUID, uuid.UUID) error {
	panic("unexpected version delete")
}

func (s *fakeStore) WithTx(database.Querier) Store { return s }

func (s *fakeStore) ExpiredFiles(_ context.Context, _ time.Time, after *VictimCursor, limit int) ([]FileRef, error) {
	rows := append([]FileRef(nil), s.files...)
	sort.Slice(rows, func(a, b int) bool { return rows[a].ID.String() < rows[b].ID.String() })
	var out []FileRef
	for _, r := range rows {
		if after == nil || r.ID.String() > after.ID.String() {
			out = append(out, r)
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
func (s *fakeStore) LockOwner(context.Context, uuid.UUID) error { return nil }
func (s *fakeStore) ClaimExpiredFile(context.Context, FileRef, time.Time) (bool, error) {
	return true, nil
}
func (s *fakeStore) LockedExpiredFile(_ context.Context, f FileRef, _ time.Time) (string, bool, error) {
	return f.StorageKey, true, nil
}
func (s *fakeStore) DeleteFile(_ context.Context, id uuid.UUID) error {
	for i, f := range s.files {
		if f.ID == id {
			s.files = append(s.files[:i], s.files[i+1:]...)
			return nil
		}
	}
	return nil
}

func (s *fakeStore) ExpiredFolders(_ context.Context, _ time.Time, after *VictimCursor, limit int) ([]FileRef, error) {
	s.folderCalls++
	if s.foldersErr != nil {
		return nil, s.foldersErr
	}
	if len(s.folderIDs) == 0 && s.folders > 0 {
		for range s.folders {
			s.folderIDs = append(s.folderIDs, uuid.New())
		}
		sort.Slice(s.folderIDs, func(a, b int) bool { return s.folderIDs[a].String() < s.folderIDs[b].String() })
	}
	var rows []FileRef
	for _, id := range s.folderIDs {
		if after == nil || id.String() > after.ID.String() {
			rows = append(rows, FileRef{ID: id})
		}
	}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}
func (s *fakeStore) DeleteEmptyFolder(_ context.Context, f FileRef, _ time.Time) (bool, error) {
	for n, id := range s.folderIDs {
		if id == f.ID {
			s.folderIDs = append(s.folderIDs[:n], s.folderIDs[n+1:]...)
			s.folders--
			return true, nil
		}
	}
	return false, nil
}

func (s *fakeStore) DeleteExpiredShares(context.Context, time.Time) (int64, error) {
	if s.sharesErr != nil {
		return 0, s.sharesErr
	}
	return s.shares, nil
}

type fakeTokens struct {
	deleted int64
	err     error
}

func (t *fakeTokens) DeleteExpired(context.Context, time.Time) (int64, error) {
	return t.deleted, t.err
}

type fakeStorage struct {
	objects   map[string]bool
	failKeys  map[string]bool
	deleted   []string
	temp      int64
	tempErr   error
	tempCalls int
}

func newFakeStorage() *fakeStorage {
	return &fakeStorage{objects: map[string]bool{}, failKeys: map[string]bool{}}
}

func (s *fakeStorage) Put(context.Context, string, io.Reader) (int64, error) { return 0, nil }

func (s *fakeStorage) Open(context.Context, string) (io.ReadSeekCloser, int64, error) {
	return nil, 0, errors.New("not implemented")
}

func (s *fakeStorage) Stat(context.Context, string) (storage.ObjectInfo, error) {
	return storage.ObjectInfo{}, storage.ErrNotFound
}

func (s *fakeStorage) Delete(_ context.Context, key string) error {
	if s.failKeys[key] {
		return errors.New("disk failure")
	}
	delete(s.objects, key)
	s.deleted = append(s.deleted, key)
	return nil
}

func (s *fakeStorage) Walk(context.Context, func(string, int64) error) error { return nil }

func (s *fakeStorage) CleanupTemp(context.Context, time.Time) (int64, error) {
	s.tempCalls++
	return s.temp, s.tempErr
}

func (s *fakeStorage) Health(context.Context) error { return nil }

func newTestJanitor(t *testing.T) (*Service, *fakeStore, *fakeStorage, *fakeTokens) {
	t.Helper()
	store := &fakeStore{}
	blobs := newFakeStorage()
	tokens := &fakeTokens{}
	svc := New(store, &fakeTransactor{}, blobs, tokens, 7*24*time.Hour,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC) }
	return svc, store, blobs, tokens
}

type fakeTransactor struct{ calls int }

func (t *fakeTransactor) WithTx(ctx context.Context, fn func(context.Context, database.Querier) error) error {
	t.calls++
	return fn(ctx, nil)
}

func addFiles(store *fakeStore, blobs *fakeStorage, n int) []FileRef {
	files := make([]FileRef, 0, n)
	for range n {
		f := FileRef{ID: uuid.New(), StorageKey: uuid.NewString()}
		files = append(files, f)
		store.files = append(store.files, f)
		blobs.objects[f.StorageKey] = true
	}
	return files
}

func TestRunOncePurgesFilesAndObjectsInBatches(t *testing.T) {
	svc, store, blobs, _ := newTestJanitor(t)
	svc.batch = 2
	files := addFiles(store, blobs, 5)

	stats, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(5), stats.Files)
	require.Empty(t, store.files)
	require.Empty(t, blobs.objects)
	require.ElementsMatch(t, []string{files[0].StorageKey, files[1].StorageKey, files[2].StorageKey, files[3].StorageKey, files[4].StorageKey}, blobs.deleted)
	require.Equal(t, 10, svc.tx.(*fakeTransactor).calls)
}

func TestRunOnceKeepsRowWhenObjectDeleteFails(t *testing.T) {
	svc, store, blobs, _ := newTestJanitor(t)
	svc.batch = 2
	files := addFiles(store, blobs, 2)
	blobs.failKeys[files[0].StorageKey] = true

	stats, err := svc.RunOnce(context.Background())
	require.Error(t, err)
	require.Equal(t, int64(1), stats.Files)
	require.Len(t, store.files, 1)
	require.Equal(t, files[0].ID, store.files[0].ID)
	require.Contains(t, blobs.objects, files[0].StorageKey, "unremoved object stays for the next run")
}

func TestRunOnceStopsWhenWholeBatchFails(t *testing.T) {
	svc, store, blobs, _ := newTestJanitor(t)
	svc.batch = 1
	files := addFiles(store, blobs, 2)
	for _, f := range files {
		blobs.failKeys[f.StorageKey] = true
	}

	stats, err := svc.RunOnce(context.Background())
	require.Error(t, err)
	require.Zero(t, stats.Files)
	require.Len(t, store.files, 2)
	require.Equal(t, 4, svc.tx.(*fakeTransactor).calls, "each victim is attempted once, without spinning")
}

func TestRunOncePurgesFoldersBottomUpInBatches(t *testing.T) {
	svc, store, _, _ := newTestJanitor(t)
	svc.batch = 100
	store.folders = 250

	stats, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(250), stats.Folders)
	require.Zero(t, store.folders)
	require.LessOrEqual(t, store.folderCalls, 6)
}

func TestRunOnceRunsEveryCleanupStep(t *testing.T) {
	svc, store, blobs, tokens := newTestJanitor(t)
	addFiles(store, blobs, 1)
	store.folders = 2
	store.shares = 3
	tokens.deleted = 4
	blobs.temp = 5

	stats, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, Stats{Files: 1, Folders: 2, Shares: 3, Tokens: 4, FileAttempts: 1, FolderAttempts: 2}, stats)
	require.True(t, stats.Any())
	require.Zero(t, blobs.tempCalls, "age-based temp cleanup must remain disabled")
}

func TestRunOnceContinuesAfterAStepFails(t *testing.T) {
	svc, store, blobs, _ := newTestJanitor(t)
	addFiles(store, blobs, 1)
	store.sharesErr = errors.New("shares unavailable")
	blobs.temp = 7

	stats, err := svc.RunOnce(context.Background())
	require.ErrorContains(t, err, "shares unavailable")
	require.Equal(t, int64(1), stats.Files)
	require.Zero(t, stats.TempFiles)
	require.Zero(t, blobs.tempCalls)
}

func TestZeroStatsIsNotLoggedAsWork(t *testing.T) {
	require.False(t, Stats{}.Any())
}

func (s *fakeStore) OldestTrash(context.Context, time.Time) (*time.Time, error) { return nil, nil }
func (s *fakeStore) EarlyPurgePending(context.Context, time.Time) (bool, error) { return false, nil }
