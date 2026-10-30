package maintenance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type fsckFakeStore struct {
	records []FileRecord
	err     error
}

func (s *fsckFakeStore) AllFiles(context.Context) ([]FileRecord, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.records, nil
}

type fsckObject struct {
	data    []byte
	modTime time.Time
}

type fsckFakeStorage struct {
	objects   map[string]fsckObject
	deleteErr map[string]error
	deleted   []string
}

func newFsckFakeStorage() *fsckFakeStorage {
	return &fsckFakeStorage{objects: map[string]fsckObject{}, deleteErr: map[string]error{}}
}

func (s *fsckFakeStorage) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	s.objects[key] = fsckObject{data: b, modTime: time.Now()}
	return int64(len(b)), nil
}

func (s *fsckFakeStorage) Open(_ context.Context, key string) (io.ReadSeekCloser, int64, error) {
	obj, ok := s.objects[key]
	if !ok {
		return nil, 0, storage.ErrNotFound
	}
	return nopReadSeekCloser{bytes.NewReader(obj.data)}, int64(len(obj.data)), nil
}

func (s *fsckFakeStorage) Stat(_ context.Context, key string) (storage.ObjectInfo, error) {
	obj, ok := s.objects[key]
	if !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	return storage.ObjectInfo{Key: key, Size: int64(len(obj.data)), ModTime: obj.modTime}, nil
}

func (s *fsckFakeStorage) Delete(_ context.Context, key string) error {
	if err := s.deleteErr[key]; err != nil {
		return err
	}
	if _, ok := s.objects[key]; !ok {
		return nil
	}
	delete(s.objects, key)
	s.deleted = append(s.deleted, key)
	return nil
}

func (s *fsckFakeStorage) Walk(_ context.Context, fn func(string, int64) error) error {
	for key, obj := range s.objects {
		if err := fn(key, int64(len(obj.data))); err != nil {
			return err
		}
	}
	return nil
}

func (s *fsckFakeStorage) CleanupTemp(context.Context, time.Time) (int64, error) { return 0, nil }

func (s *fsckFakeStorage) Health(context.Context) error { return nil }

type nopReadSeekCloser struct{ *bytes.Reader }

func (nopReadSeekCloser) Close() error { return nil }

var fsckNow = time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)

func newFsckFixture(t *testing.T) (*Inspector, *fsckFakeStore, *fsckFakeStorage) {
	t.Helper()
	store := &fsckFakeStore{}
	blobs := newFsckFakeStorage()
	inspector := NewInspector(store, blobs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	inspector.now = func() time.Time { return fsckNow }
	return inspector, store, blobs
}

func healthyRecord(t *testing.T, key string, data []byte) FileRecord {
	t.Helper()
	sum := sha256.Sum256(data)
	return FileRecord{ID: uuid.New(), StorageKey: key, Size: int64(len(data)), SHA256: sum[:]}
}

func TestFsckHealthyStorageReportsNothing(t *testing.T) {
	inspector, store, blobs := newFsckFixture(t)
	data := []byte("consistent payload")
	rec := healthyRecord(t, "aa/bb/healthy", data)
	store.records = []FileRecord{rec}
	blobs.objects[rec.StorageKey] = fsckObject{data: data, modTime: fsckNow.Add(-48 * time.Hour)}

	report, err := inspector.Run(context.Background(), FsckOptions{Grace: time.Hour})
	require.NoError(t, err)
	require.Equal(t, 1, report.Files)
	require.Equal(t, 1, report.Objects)
	require.Zero(t, report.Problems())
	require.Empty(t, report.Orphans)
	require.Zero(t, report.WithinGrace)
}

func TestFsckReportsMissingCorruptAndSkipsTrash(t *testing.T) {
	inspector, store, blobs := newFsckFixture(t)

	missing := healthyRecord(t, "aa/bb/missing", []byte("gone"))
	sizeCorrupt := healthyRecord(t, "aa/bb/size", []byte("0123456789"))
	hashCorrupt := healthyRecord(t, "aa/bb/hash", []byte("original"))
	deletedAt := fsckNow.Add(-time.Hour)
	trashedMissing := FileRecord{
		ID: uuid.New(), StorageKey: "aa/bb/trashed", Size: 5,
		SHA256: sha256Sum([]byte("hello")), DeletedAt: &deletedAt,
	}

	store.records = []FileRecord{missing, sizeCorrupt, hashCorrupt, trashedMissing}
	blobs.objects[sizeCorrupt.StorageKey] = fsckObject{data: []byte("short"), modTime: fsckNow}
	blobs.objects[hashCorrupt.StorageKey] = fsckObject{data: []byte("modified"), modTime: fsckNow}

	report, err := inspector.Run(context.Background(), FsckOptions{Grace: time.Hour})
	require.NoError(t, err)

	require.Equal(t, 4, report.Files)
	require.Equal(t, 1, report.Trashed)
	require.Equal(t, 3, report.Problems())
	require.Equal(t, []MissingFile{{ID: missing.ID, StorageKey: missing.StorageKey}}, report.Missing)
	require.Len(t, report.Corrupt, 2)
	require.Equal(t, sizeCorrupt.ID, report.Corrupt[0].ID)
	require.Contains(t, report.Corrupt[0].Reason, "size mismatch")
	require.Equal(t, hashCorrupt.ID, report.Corrupt[1].ID)
	require.Equal(t, "sha256 mismatch", report.Corrupt[1].Reason)

	// A trashed object is not an orphan: the janitor still owns it.
	blobs.objects[trashedMissing.StorageKey] = fsckObject{data: []byte("hello"), modTime: fsckNow.Add(-time.Hour)}
	report, err = inspector.Run(context.Background(), FsckOptions{Grace: time.Hour})
	require.NoError(t, err)
	require.Empty(t, report.Orphans)
}

func TestFsckOrphansRespectGrace(t *testing.T) {
	inspector, store, blobs := newFsckFixture(t)
	rec := healthyRecord(t, "aa/bb/known", []byte("known"))
	store.records = []FileRecord{rec}
	blobs.objects[rec.StorageKey] = fsckObject{data: []byte("known"), modTime: fsckNow.Add(-time.Hour)}

	blobs.objects["aa/bb/fresh-orphan"] = fsckObject{
		data: []byte("inflight"), modTime: fsckNow.Add(-10 * time.Minute),
	}
	blobs.objects["aa/bb/old-orphan"] = fsckObject{
		data: []byte("stale"), modTime: fsckNow.Add(-2 * time.Hour),
	}

	report, err := inspector.Run(context.Background(), FsckOptions{Grace: time.Hour})
	require.NoError(t, err)
	require.Equal(t, 1, report.WithinGrace)
	require.Len(t, report.Orphans, 1)
	require.Equal(t, "aa/bb/old-orphan", report.Orphans[0].Key)
	require.Equal(t, int64(len("stale")), report.OrphanBytes())
	require.Zero(t, report.DeletedOrphans)

	// Nothing is removed without the explicit flag.
	require.Contains(t, blobs.objects, "aa/bb/old-orphan")
}

func TestFsckDeletesOnlyOldOrphans(t *testing.T) {
	inspector, store, blobs := newFsckFixture(t)
	rec := healthyRecord(t, "aa/bb/known", []byte("known"))
	store.records = []FileRecord{rec}
	blobs.objects[rec.StorageKey] = fsckObject{data: []byte("known"), modTime: fsckNow.Add(-time.Hour)}
	blobs.objects["aa/bb/fresh"] = fsckObject{data: []byte("new"), modTime: fsckNow.Add(-time.Minute)}
	blobs.objects["aa/bb/old"] = fsckObject{data: []byte("old!"), modTime: fsckNow.Add(-3 * time.Hour)}

	report, err := inspector.Run(context.Background(), FsckOptions{DeleteOrphans: true, Grace: time.Hour})
	require.NoError(t, err)
	require.Len(t, report.Orphans, 1)
	require.Equal(t, int64(1), report.DeletedOrphans)
	require.Equal(t, int64(len("old!")), report.DeletedBytes)
	require.Equal(t, []string{"aa/bb/old"}, blobs.deleted)

	require.NotContains(t, blobs.objects, "aa/bb/old")
	require.Contains(t, blobs.objects, "aa/bb/fresh")
	require.Contains(t, blobs.objects, rec.StorageKey)
	require.Len(t, store.records, 1, "fsck must never touch metadata")
}

func TestFsckReportsDeleteFailure(t *testing.T) {
	inspector, _, blobs := newFsckFixture(t)
	blobs.objects["aa/bb/old"] = fsckObject{data: []byte("old"), modTime: fsckNow.Add(-2 * time.Hour)}
	blobs.deleteErr["aa/bb/old"] = errors.New("permission denied")

	report, err := inspector.Run(context.Background(), FsckOptions{DeleteOrphans: true, Grace: time.Hour})
	require.ErrorContains(t, err, "permission denied")
	require.Len(t, report.Orphans, 1)
	require.Zero(t, report.DeletedOrphans)
	require.Contains(t, blobs.objects, "aa/bb/old")
}

func TestFsckRejectsNegativeGrace(t *testing.T) {
	inspector, _, _ := newFsckFixture(t)
	_, err := inspector.Run(context.Background(), FsckOptions{Grace: -time.Second})
	require.Error(t, err)
}

func TestFsckStoreFailureIsReturned(t *testing.T) {
	inspector, store, _ := newFsckFixture(t)
	store.err = errors.New("database down")
	_, err := inspector.Run(context.Background(), FsckOptions{})
	require.ErrorContains(t, err, "database down")
}

func sha256Sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}
