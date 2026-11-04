package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type fakeRepo struct {
	files     map[uuid.UUID]File
	folders   map[uuid.UUID]Folder
	quotas    map[uuid.UUID]int64
	used      map[uuid.UUID]int64
	createErr error
	folderErr error
	now       time.Time
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		files:   map[uuid.UUID]File{},
		folders: map[uuid.UUID]Folder{},
		quotas:  map[uuid.UUID]int64{},
		used:    map[uuid.UUID]int64{},
		now:     time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC),
	}
}

// addFolder inserts an active folder directly, bypassing the service.
func (r *fakeRepo) addFolder(ownerID uuid.UUID, name string, parentID *uuid.UUID) Folder {
	f := Folder{
		ID:        uuid.New(),
		OwnerID:   ownerID,
		ParentID:  parentID,
		Name:      name,
		CreatedAt: r.now,
	}
	r.folders[f.ID] = f
	return f
}

func (r *fakeRepo) folderNameTaken(ownerID uuid.UUID, parentID *uuid.UUID, name string, exclude uuid.UUID) bool {
	for _, f := range r.folders {
		if f.ID == exclude || f.OwnerID != ownerID || f.DeletedAt != nil || !sameFolder(f.ParentID, parentID) {
			continue
		}
		if strings.EqualFold(f.Name, name) {
			return true
		}
	}
	return false
}

func (r *fakeRepo) WithTx(database.Querier) Repository { return r }

func (r *fakeRepo) CreateFile(_ context.Context, f File) (File, error) {
	if r.createErr != nil {
		return File{}, r.createErr
	}
	f.ID = uuid.New()
	if f.CreatedAt.IsZero() {
		f.CreatedAt = r.now
	}
	r.files[f.ID] = f
	return f, nil
}

func (r *fakeRepo) FileByID(_ context.Context, ownerID, id uuid.UUID) (File, error) {
	f, ok := r.files[id]
	if !ok || f.OwnerID != ownerID || f.DeletedAt != nil {
		return File{}, apperr.NotFound("file not found")
	}
	return f, nil
}

func (r *fakeRepo) ListFiles(_ context.Context, ownerID uuid.UUID, folderID *uuid.UUID, after *Cursor, limit int) ([]File, error) {
	items := make([]File, 0)
	for _, f := range r.files {
		if f.OwnerID != ownerID || f.DeletedAt != nil || !sameFolder(f.FolderID, folderID) {
			continue
		}
		if after != nil && !lessThanCursor(f, *after) {
			continue
		}
		items = append(items, f)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].ID.String() > items[j].ID.String()
		}
		return items[i].CreatedAt.After(items[j].CreatedAt)
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

func lessThanCursor(f File, c Cursor) bool {
	if f.CreatedAt.Before(c.CreatedAt) {
		return true
	}
	return f.CreatedAt.Equal(c.CreatedAt) && f.ID.String() < c.ID.String()
}

func (r *fakeRepo) RenameFile(_ context.Context, ownerID, id uuid.UUID, name string) (File, error) {
	f, err := r.FileByID(context.Background(), ownerID, id)
	if err != nil {
		return File{}, err
	}
	f.Name = name
	r.files[id] = f
	return f, nil
}

func (r *fakeRepo) MoveFile(_ context.Context, ownerID, id uuid.UUID, folderID *uuid.UUID) (File, error) {
	f, err := r.FileByID(context.Background(), ownerID, id)
	if err != nil {
		return File{}, err
	}
	f.FolderID = folderID
	r.files[id] = f
	return f, nil
}

func (r *fakeRepo) SoftDeleteFile(_ context.Context, ownerID, id uuid.UUID, at time.Time) (File, error) {
	f, err := r.FileByID(context.Background(), ownerID, id)
	if err != nil {
		return File{}, err
	}
	f.DeletedAt = &at
	r.files[id] = f
	return f, nil
}

func (r *fakeRepo) QuotaUsage(_ context.Context, ownerID uuid.UUID) (int64, int64, error) {
	return r.quotas[ownerID], r.used[ownerID], nil
}

func (r *fakeRepo) LockUserQuota(_ context.Context, ownerID uuid.UUID) (int64, error) {
	return r.quotas[ownerID], nil
}

func (r *fakeRepo) UsedBytes(_ context.Context, ownerID uuid.UUID) (int64, error) {
	return r.used[ownerID], nil
}

func (r *fakeRepo) FolderOwned(_ context.Context, ownerID, folderID uuid.UUID) (bool, error) {
	f, ok := r.folders[folderID]
	return ok && f.OwnerID == ownerID && f.DeletedAt == nil, nil
}

func (r *fakeRepo) LockOwner(_ context.Context, _ uuid.UUID) error { return nil }

func (r *fakeRepo) CreateFolder(_ context.Context, f Folder) (Folder, error) {
	if r.folderErr != nil {
		return Folder{}, r.folderErr
	}
	if r.folderNameTaken(f.OwnerID, f.ParentID, f.Name, uuid.Nil) {
		return Folder{}, apperr.Conflict("folder with this name already exists")
	}
	f.ID = uuid.New()
	if f.CreatedAt.IsZero() {
		f.CreatedAt = r.now
	}
	r.folders[f.ID] = f
	return f, nil
}

func (r *fakeRepo) FolderByID(_ context.Context, ownerID, id uuid.UUID) (Folder, error) {
	f, ok := r.folders[id]
	if !ok || f.OwnerID != ownerID || f.DeletedAt != nil {
		return Folder{}, apperr.NotFound("folder not found")
	}
	return f, nil
}

func (r *fakeRepo) ListFolders(_ context.Context, ownerID uuid.UUID, parentID *uuid.UUID) ([]Folder, error) {
	items := make([]Folder, 0)
	for _, f := range r.folders {
		if f.OwnerID != ownerID || f.DeletedAt != nil || !sameFolder(f.ParentID, parentID) {
			continue
		}
		items = append(items, f)
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := strings.ToLower(items[i].Name), strings.ToLower(items[j].Name)
		if a == b {
			return items[i].ID.String() < items[j].ID.String()
		}
		return a < b
	})
	return items, nil
}

func (r *fakeRepo) RenameFolder(_ context.Context, ownerID, id uuid.UUID, name string) (Folder, error) {
	f, err := r.FolderByID(context.Background(), ownerID, id)
	if err != nil {
		return Folder{}, err
	}
	if r.folderNameTaken(ownerID, f.ParentID, name, id) {
		return Folder{}, apperr.Conflict("folder with this name already exists")
	}
	f.Name = name
	r.folders[id] = f
	return f, nil
}

func (r *fakeRepo) MoveFolder(_ context.Context, ownerID, id uuid.UUID, parentID *uuid.UUID) (Folder, error) {
	f, err := r.FolderByID(context.Background(), ownerID, id)
	if err != nil {
		return Folder{}, err
	}
	if r.folderNameTaken(ownerID, parentID, f.Name, id) {
		return Folder{}, apperr.Conflict("folder with this name already exists")
	}
	f.ParentID = parentID
	r.folders[id] = f
	return f, nil
}

func (r *fakeRepo) IsFolderDescendant(_ context.Context, ownerID, ancestorID, candidateID uuid.UUID) (bool, error) {
	current := candidateID
	for range len(r.folders) + 1 {
		if current == ancestorID {
			return true, nil
		}
		f, ok := r.folders[current]
		if !ok || f.OwnerID != ownerID || f.DeletedAt != nil || f.ParentID == nil {
			return false, nil
		}
		current = *f.ParentID
	}
	return false, nil
}

func (r *fakeRepo) SoftDeleteFolderTree(_ context.Context, ownerID, id uuid.UUID, at time.Time) (int64, int64, error) {
	subtree := map[uuid.UUID]bool{}
	queue := []uuid.UUID{id}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		f, ok := r.folders[current]
		if !ok || f.OwnerID != ownerID || f.DeletedAt != nil {
			continue
		}
		subtree[current] = true
		for _, child := range r.folders {
			if child.OwnerID == ownerID && child.DeletedAt == nil && child.ParentID != nil && *child.ParentID == current {
				queue = append(queue, child.ID)
			}
		}
	}
	if len(subtree) == 0 {
		return 0, 0, nil
	}
	for folderID := range subtree {
		f := r.folders[folderID]
		deletedAt := at
		f.DeletedAt = &deletedAt
		r.folders[folderID] = f
	}
	var files int64
	for fileID, file := range r.files {
		if file.OwnerID == ownerID && file.DeletedAt == nil && file.FolderID != nil && subtree[*file.FolderID] {
			deletedAt := at
			file.DeletedAt = &deletedAt
			r.files[fileID] = file
			files++
		}
	}
	return int64(len(subtree)), files, nil
}

type memObject struct{ *bytes.Reader }

func (memObject) Close() error { return nil }

type fakeStorage struct {
	objects map[string][]byte
	puts    int
	deletes []string
	putErr  error
}

func newFakeStorage() *fakeStorage {
	return &fakeStorage{objects: map[string][]byte{}}
}

func (s *fakeStorage) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	if s.putErr != nil {
		return 0, s.putErr
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	s.objects[key] = b
	s.puts++
	return int64(len(b)), nil
}

func (s *fakeStorage) Open(_ context.Context, key string) (io.ReadSeekCloser, int64, error) {
	b, ok := s.objects[key]
	if !ok {
		return nil, 0, storage.ErrNotFound
	}
	return memObject{bytes.NewReader(b)}, int64(len(b)), nil
}

func (s *fakeStorage) Stat(_ context.Context, key string) (storage.ObjectInfo, error) {
	b, ok := s.objects[key]
	if !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	return storage.ObjectInfo{Key: key, Size: int64(len(b))}, nil
}

func (s *fakeStorage) Delete(_ context.Context, key string) error {
	delete(s.objects, key)
	s.deletes = append(s.deletes, key)
	return nil
}

func (s *fakeStorage) Walk(_ context.Context, fn func(string, int64) error) error {
	for key, b := range s.objects {
		if err := fn(key, int64(len(b))); err != nil {
			return err
		}
	}
	return nil
}

func (s *fakeStorage) CleanupTemp(context.Context, time.Time) (int64, error) { return 0, nil }

func (s *fakeStorage) Health(context.Context) error { return nil }

type fakeTransactor struct{ calls int }

func (t *fakeTransactor) WithTx(ctx context.Context, fn func(context.Context, database.Querier) error) error {
	t.calls++
	return fn(ctx, nil)
}

func sameFolder(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func newTestService(t *testing.T, quota int64, maxUpload int64) (*Service, *fakeRepo, *fakeStorage) {
	t.Helper()
	repo := newFakeRepo()
	store := newFakeStorage()
	owner := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	repo.quotas[owner] = quota
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(repo, &fakeTransactor{}, store, maxUpload, log)
	return svc, repo, store
}

func testOwner() uuid.UUID { return uuid.MustParse("11111111-1111-1111-1111-111111111111") }

func requireAppError(t *testing.T, err error, status int, code string) {
	t.Helper()
	require.Error(t, err)
	var ae *apperr.Error
	require.True(t, errors.As(err, &ae), "expected apperr, got %T", err)
	require.Equal(t, status, ae.Status)
	require.Equal(t, code, ae.Code)
}

func TestUploadSuccess(t *testing.T) {
	svc, repo, store := newTestService(t, 1<<20, 1<<20)
	payload := []byte("hello world")

	f, err := svc.Upload(context.Background(), UploadInput{
		OwnerID: testOwner(),
		Name:    "  report.txt ",
		Reader:  bytes.NewReader(payload),
	})
	require.NoError(t, err)

	require.Equal(t, "report.txt", f.Name)
	require.Equal(t, int64(len(payload)), f.Size)
	require.Equal(t, testOwner(), f.OwnerID)
	require.Equal(t, "text/plain; charset=utf-8", f.MIME)
	require.NoError(t, storage.ValidateKey(f.StorageKey))
	require.NotEqual(t, f.Name, f.StorageKey)

	sum := sha256.Sum256(payload)
	require.Equal(t, sum[:], f.SHA256)

	stored, ok := store.objects[f.StorageKey]
	require.True(t, ok)
	require.Equal(t, payload, stored)
	require.Contains(t, repo.files, f.ID)
	require.Empty(t, store.deletes)
}

func TestUploadRejectsOversizedFile(t *testing.T) {
	svc, repo, store := newTestService(t, 1<<20, 5)

	_, err := svc.Upload(context.Background(), UploadInput{
		OwnerID: testOwner(),
		Name:    "big.bin",
		Reader:  strings.NewReader("123456"),
	})
	requireAppError(t, err, 413, "payload_too_large")
	require.Empty(t, repo.files)
	require.Empty(t, store.objects, "oversized object must be cleaned up")
}

func TestUploadRejectsWhenQuotaExceeded(t *testing.T) {
	svc, repo, store := newTestService(t, 5, 1<<20)

	_, err := svc.Upload(context.Background(), UploadInput{
		OwnerID: testOwner(),
		Name:    "six.txt",
		Reader:  strings.NewReader("123456"),
	})
	requireAppError(t, err, 413, "quota_exceeded")
	require.Empty(t, repo.files)
	require.Empty(t, store.objects, "rejected object must be removed from disk")
}

func TestUploadAllowsEmptyFileAtFullQuota(t *testing.T) {
	svc, _, store := newTestService(t, 5, 1<<20)
	repo := svc.repo.(*fakeRepo)
	repo.used[testOwner()] = 5

	f, err := svc.Upload(context.Background(), UploadInput{
		OwnerID: testOwner(),
		Name:    "empty.txt",
		Reader:  strings.NewReader(""),
	})
	require.NoError(t, err)
	require.Zero(t, f.Size)
	require.Equal(t, "application/octet-stream", f.MIME)
	require.Len(t, store.objects, 1)
}

func TestUploadRetainsObjectWhenTransactionFails(t *testing.T) {
	svc, repo, store := newTestService(t, 1<<20, 1<<20)
	repo.createErr = errors.New("insert failed")

	_, err := svc.Upload(context.Background(), UploadInput{
		OwnerID: testOwner(),
		Name:    "rollback.txt",
		Reader:  strings.NewReader("payload"),
	})
	require.ErrorContains(t, err, "insert failed")
	require.Empty(t, repo.files)
	require.Len(t, store.objects, 1, "transaction errors must not trigger destructive compensation")
	require.Empty(t, store.deletes)
}

func TestUploadRejectsForeignFolder(t *testing.T) {
	svc, repo, store := newTestService(t, 1<<20, 1<<20)
	foreign := repo.addFolder(uuid.New(), "foreign", nil).ID // another owner

	_, err := svc.Upload(context.Background(), UploadInput{
		OwnerID:  testOwner(),
		FolderID: &foreign,
		Name:     "x.txt",
		Reader:   strings.NewReader("x"),
	})
	requireAppError(t, err, 404, "not_found")
	require.Zero(t, store.puts)
}

func TestUploadIntoOwnedFolder(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	folder := repo.addFolder(testOwner(), "docs", nil).ID

	f, err := svc.Upload(context.Background(), UploadInput{
		OwnerID:  testOwner(),
		FolderID: &folder,
		Name:     "x.txt",
		Reader:   strings.NewReader("x"),
	})
	require.NoError(t, err)
	require.NotNil(t, f.FolderID)
	require.Equal(t, folder, *f.FolderID)
}

func TestUploadPreservesReaderError(t *testing.T) {
	svc, repo, store := newTestService(t, 1<<20, 1<<20)
	boom := errors.New("client disconnected")

	_, err := svc.Upload(context.Background(), UploadInput{
		OwnerID: testOwner(),
		Name:    "x.txt",
		Reader:  io.MultiReader(strings.NewReader("part"), errReader{boom}),
	})
	require.ErrorIs(t, err, boom)
	require.Empty(t, repo.files)
	require.Empty(t, store.objects)
}

func TestGetIsOwnerScoped(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	file, err := repo.CreateFile(context.Background(), File{OwnerID: testOwner(), Name: "a.txt"})
	require.NoError(t, err)

	_, err = svc.Get(context.Background(), uuid.New(), file.ID)
	requireAppError(t, err, 404, "not_found")

	got, err := svc.Get(context.Background(), testOwner(), file.ID)
	require.NoError(t, err)
	require.Equal(t, file.ID, got.ID)
}

func TestDownloadSuccess(t *testing.T) {
	svc, repo, store := newTestService(t, 1<<20, 1<<20)
	payload := []byte("0123456789")
	f, err := repo.CreateFile(context.Background(), File{
		OwnerID: testOwner(), Name: "a.txt", Size: int64(len(payload)), StorageKey: "ab/cd/x",
	})
	require.NoError(t, err)
	store.objects[f.StorageKey] = payload

	d, err := svc.Download(context.Background(), testOwner(), f.ID)
	require.NoError(t, err)
	defer d.Body.Close()
	require.Equal(t, int64(len(payload)), d.Size)
	got, err := io.ReadAll(d.Body)
	require.NoError(t, err)
	require.Equal(t, payload, got)
}

func TestDownloadDetectsMissingObject(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	f, err := repo.CreateFile(context.Background(), File{
		OwnerID: testOwner(), Name: "a.txt", Size: 10, StorageKey: "ab/cd/x",
	})
	require.NoError(t, err)

	_, err = svc.Download(context.Background(), testOwner(), f.ID)
	requireAppError(t, err, 500, "internal_error")
}

func TestDownloadDetectsSizeMismatch(t *testing.T) {
	svc, repo, store := newTestService(t, 1<<20, 1<<20)
	f, err := repo.CreateFile(context.Background(), File{
		OwnerID: testOwner(), Name: "a.txt", Size: 10, StorageKey: "ab/cd/x",
	})
	require.NoError(t, err)
	store.objects[f.StorageKey] = []byte("short")

	_, err = svc.Download(context.Background(), testOwner(), f.ID)
	requireAppError(t, err, 500, "internal_error")
}

func TestListPagination(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	for i := 0; i < 5; i++ {
		_, err := repo.CreateFile(context.Background(), File{
			OwnerID:   testOwner(),
			Name:      "f",
			CreatedAt: base.Add(time.Duration(i) * time.Second),
		})
		require.NoError(t, err)
	}

	first, err := svc.List(context.Background(), testOwner(), nil, 2, "")
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	require.NotEmpty(t, first.NextCursor)

	second, err := svc.List(context.Background(), testOwner(), nil, 2, first.NextCursor)
	require.NoError(t, err)
	require.Len(t, second.Items, 2)
	require.NotEqual(t, first.Items[1].ID, second.Items[0].ID)

	third, err := svc.List(context.Background(), testOwner(), nil, 2, second.NextCursor)
	require.NoError(t, err)
	require.Len(t, third.Items, 1)
	require.Empty(t, third.NextCursor)

	seen := map[uuid.UUID]bool{}
	for _, f := range append(append(first.Items, second.Items...), third.Items...) {
		require.False(t, seen[f.ID])
		seen[f.ID] = true
	}
	require.Len(t, seen, 5)
}

func TestListFiltersByFolderAndOwner(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	folder := repo.addFolder(testOwner(), "in-folder-dir", nil).ID
	_, err := repo.CreateFile(context.Background(), File{OwnerID: testOwner(), Name: "root"})
	require.NoError(t, err)
	_, err = repo.CreateFile(context.Background(), File{OwnerID: testOwner(), Name: "in-folder", FolderID: &folder})
	require.NoError(t, err)
	_, err = repo.CreateFile(context.Background(), File{OwnerID: uuid.New(), Name: "foreign"})
	require.NoError(t, err)

	root, err := svc.List(context.Background(), testOwner(), nil, 10, "")
	require.NoError(t, err)
	require.Len(t, root.Items, 1)
	require.Equal(t, "root", root.Items[0].Name)

	inFolder, err := svc.List(context.Background(), testOwner(), &folder, 10, "")
	require.NoError(t, err)
	require.Len(t, inFolder.Items, 1)
	require.Equal(t, "in-folder", inFolder.Items[0].Name)
}

func TestListRejectsForeignFolder(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	foreign := repo.addFolder(uuid.New(), "foreign", nil).ID

	_, err := svc.List(context.Background(), testOwner(), &foreign, 10, "")
	requireAppError(t, err, 404, "not_found")
}

func TestListRejectsBadCursorAndLimit(t *testing.T) {
	svc, _, _ := newTestService(t, 1<<20, 1<<20)

	_, err := svc.List(context.Background(), testOwner(), nil, 10, "!!!")
	requireAppError(t, err, 400, "validation_error")

	_, err = svc.List(context.Background(), testOwner(), nil, MaxPageSize+1, "")
	requireAppError(t, err, 400, "validation_error")
}

func TestUpdateRenameAndMove(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	folder := repo.addFolder(testOwner(), "docs", nil).ID
	f, err := repo.CreateFile(context.Background(), File{OwnerID: testOwner(), Name: "old.txt"})
	require.NoError(t, err)

	name := "new.txt"
	updated, err := svc.Update(context.Background(), testOwner(), f.ID, Update{Name: &name})
	require.NoError(t, err)
	require.Equal(t, "new.txt", updated.Name)

	updated, err = svc.Update(context.Background(), testOwner(), f.ID, Update{MoveFolder: true, FolderID: &folder})
	require.NoError(t, err)
	require.NotNil(t, updated.FolderID)
	require.Equal(t, folder, *updated.FolderID)

	updated, err = svc.Update(context.Background(), testOwner(), f.ID, Update{MoveFolder: true, FolderID: nil})
	require.NoError(t, err)
	require.Nil(t, updated.FolderID)
}

func TestUpdateRejectsForeignFolder(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	foreign := repo.addFolder(uuid.New(), "foreign", nil).ID
	f, err := repo.CreateFile(context.Background(), File{OwnerID: testOwner(), Name: "a.txt"})
	require.NoError(t, err)

	_, err = svc.Update(context.Background(), testOwner(), f.ID, Update{MoveFolder: true, FolderID: &foreign})
	requireAppError(t, err, 404, "not_found")
}

func TestUpdateRequiresAField(t *testing.T) {
	svc, _, _ := newTestService(t, 1<<20, 1<<20)
	_, err := svc.Update(context.Background(), testOwner(), uuid.New(), Update{})
	requireAppError(t, err, 400, "validation_error")
}

func TestDeleteIsOwnerScopedAndSoft(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	f, err := repo.CreateFile(context.Background(), File{OwnerID: testOwner(), Name: "a.txt"})
	require.NoError(t, err)

	requireAppError(t, svc.Delete(context.Background(), uuid.New(), f.ID), 404, "not_found")
	require.NoError(t, svc.Delete(context.Background(), testOwner(), f.ID))
	require.NotNil(t, repo.files[f.ID].DeletedAt)

	_, err = svc.Get(context.Background(), testOwner(), f.ID)
	requireAppError(t, err, 404, "not_found")
}

func TestSanitizeNameRejectsTraversal(t *testing.T) {
	_, err := SanitizeName("../../etc/passwd")
	requireAppError(t, err, 400, "validation_error")
	_, err = SanitizeName("a/b.txt")
	require.Error(t, err)
	_, err = SanitizeName("a\\b.txt")
	require.Error(t, err)
}

func TestSanitizeNameNormalizesUnicode(t *testing.T) {
	name, err := SanitizeName("cafe\u0301.txt")
	require.NoError(t, err)
	require.Equal(t, "café.txt", name)
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }
