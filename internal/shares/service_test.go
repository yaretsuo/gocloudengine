package shares

import (
	"bytes"
	"context"
	"io"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

type fakeRepo struct {
	Repository
	shares     map[uuid.UUID]Share
	owners     map[uuid.UUID]uuid.UUID // file -> owner, used for owner-scoped revoke
	createErr  error
	deleteErr  error
	createCall int
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		shares: map[uuid.UUID]Share{},
		owners: map[uuid.UUID]uuid.UUID{},
	}
}

func (r *fakeRepo) WithTx(database.Querier) Repository { return r }

func (r *fakeRepo) Create(_ context.Context, s Share) (Share, error) {
	r.createCall++
	if r.createErr != nil {
		return Share{}, r.createErr
	}
	s.CreatedAt = time.Now()
	r.shares[s.ID] = s
	return s, nil
}

func (r *fakeRepo) ByTokenHash(_ context.Context, hash []byte, now time.Time) (Target, error) {
	for _, s := range r.shares {
		if !bytes.Equal(s.TokenHash, hash) || !s.ExpiresAt.After(now) {
			continue
		}
		owner, ok := r.owners[s.FileID]
		if !ok {
			continue
		}
		s.TokenHash = hash
		return Target{Share: s, OwnerID: owner}, nil
	}
	return Target{}, apperr.NotFound("share not found")
}

func (r *fakeRepo) DeleteForOwner(_ context.Context, ownerID, id uuid.UUID) (bool, error) {
	if r.deleteErr != nil {
		return false, r.deleteErr
	}
	s, ok := r.shares[id]
	if !ok || r.owners[s.FileID] != ownerID {
		return false, nil
	}
	delete(r.shares, id)
	return true, nil
}

func (r *fakeRepo) DeleteExpired(context.Context, time.Time) (int64, error) { return 0, nil }

type readSeekCloser struct{ *bytes.Reader }

func (readSeekCloser) Close() error { return nil }

type fakeFiles struct {
	files     map[uuid.UUID]files.File
	payload   []byte
	getErr    error
	downErr   error
	lastOwner uuid.UUID
}

func newFakeFiles() *fakeFiles {
	return &fakeFiles{files: map[uuid.UUID]files.File{}}
}

func (f *fakeFiles) Get(_ context.Context, ownerID, id uuid.UUID) (files.File, error) {
	if f.getErr != nil {
		return files.File{}, f.getErr
	}
	file, ok := f.files[id]
	if !ok || file.OwnerID != ownerID || file.DeletedAt != nil {
		return files.File{}, apperr.NotFound("file not found")
	}
	return file, nil
}

func (f *fakeFiles) Download(_ context.Context, ownerID, id uuid.UUID) (files.Download, error) {
	if f.downErr != nil {
		return files.Download{}, f.downErr
	}
	file, err := f.Get(context.Background(), ownerID, id)
	if err != nil {
		return files.Download{}, err
	}
	f.lastOwner = ownerID
	return files.Download{
		File: file,
		Body: readSeekCloser{bytes.NewReader(f.payload)},
		Size: int64(len(f.payload)),
	}, nil
}

var testNow = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

func newTestService(t *testing.T) (*Service, *fakeRepo, *fakeFiles, uuid.UUID, uuid.UUID) {
	t.Helper()
	owner := uuid.New()
	fileID := uuid.New()
	repo := newFakeRepo()
	repo.owners[fileID] = owner
	blobs := newFakeFiles()
	blobs.files[fileID] = files.File{
		ID: fileID, OwnerID: owner, Name: "report.pdf", MIME: "application/pdf",
		SHA256: bytes.Repeat([]byte{0xab}, 32), CreatedAt: testNow.Add(-time.Hour),
	}
	blobs.payload = []byte("private bytes")

	svc := NewService(repo, blobs, "https://cloud.example.com/")
	svc.now = func() time.Time { return testNow }
	return svc, repo, blobs, owner, fileID
}

func requireAppError(t *testing.T, err error, status int, code string) {
	t.Helper()
	require.Error(t, err)
	var ae *apperr.Error
	require.ErrorAs(t, err, &ae)
	require.Equal(t, status, ae.Status)
	require.Equal(t, code, ae.Code)
}

func TestCreateShareStoresOnlyHashAndReturnsRawTokenOnce(t *testing.T) {
	svc, repo, _, owner, fileID := newTestService(t)

	created, err := svc.Create(context.Background(), CreateInput{OwnerID: owner, FileID: fileID})
	require.NoError(t, err)

	require.NotEmpty(t, created.Token)
	require.Len(t, created.Token, 43) // 32 bytes base64url, unpadded
	require.NotEqual(t, created.Token, string(created.Share.TokenHash))
	require.Equal(t, HashToken(created.Token), created.Share.TokenHash)
	require.Len(t, created.Share.TokenHash, 32)
	require.Equal(t, "https://cloud.example.com/s/"+created.Token, created.URL)
	require.Equal(t, testNow.Add(DefaultTTL), created.Share.ExpiresAt)
	require.Equal(t, fileID, created.Share.FileID)

	stored := repo.shares[created.Share.ID]
	require.Equal(t, created.Share.TokenHash, stored.TokenHash)
	require.NotEqual(t, []byte(created.Token), stored.TokenHash)
}

func TestCreateShareHonorsTTL(t *testing.T) {
	svc, _, _, owner, fileID := newTestService(t)
	seconds := int64(3600)

	created, err := svc.Create(context.Background(), CreateInput{
		OwnerID: owner, FileID: fileID, ExpiresInSeconds: &seconds,
	})
	require.NoError(t, err)
	require.Equal(t, testNow.Add(time.Hour), created.Share.ExpiresAt)
}

func TestCreateShareRejectsBadTTL(t *testing.T) {
	svc, repo, _, owner, fileID := newTestService(t)
	cases := []int64{0, -1, int64(MaxTTL/time.Second) + 1, math.MaxInt64}

	for _, seconds := range cases {
		seconds := seconds
		_, err := svc.Create(context.Background(), CreateInput{
			OwnerID: owner, FileID: fileID, ExpiresInSeconds: &seconds,
		})
		requireAppError(t, err, 400, "validation_error")
	}
	require.Empty(t, repo.shares)
}

func TestCreateShareRejectsForeignOrDeletedFile(t *testing.T) {
	svc, repo, blobs, owner, fileID := newTestService(t)

	_, err := svc.Create(context.Background(), CreateInput{OwnerID: uuid.New(), FileID: fileID})
	requireAppError(t, err, 404, "not_found")

	deletedAt := testNow.Add(-time.Minute)
	file := blobs.files[fileID]
	file.DeletedAt = &deletedAt
	blobs.files[fileID] = file
	_, err = svc.Create(context.Background(), CreateInput{OwnerID: owner, FileID: fileID})
	requireAppError(t, err, 404, "not_found")

	require.Empty(t, repo.shares)
	require.Zero(t, repo.createCall)
}

func TestOpenShareReturnsFile(t *testing.T) {
	svc, _, blobs, owner, fileID := newTestService(t)
	created, err := svc.Create(context.Background(), CreateInput{OwnerID: owner, FileID: fileID})
	require.NoError(t, err)

	download, err := svc.Open(context.Background(), created.Token)
	require.NoError(t, err)
	defer download.Body.Close()

	got, err := io.ReadAll(download.Body)
	require.NoError(t, err)
	require.Equal(t, blobs.payload, got)
	require.Equal(t, owner, blobs.lastOwner, "public download must run owner-scoped")
	require.Equal(t, fileID, download.File.ID)
}

func TestOpenShareRejectsExpiredUnknownAndDeletedFile(t *testing.T) {
	svc, repo, blobs, _, fileID := newTestService(t)

	// Unknown token.
	_, err := svc.Open(context.Background(), "not-a-real-token")
	requireAppError(t, err, 404, "not_found")

	// Expired token: even if the repository handed it back, the service checks.
	raw, hash, err := GenerateToken()
	require.NoError(t, err)
	repo.shares[uuid.New()] = Share{
		ID: uuid.New(), FileID: fileID, TokenHash: hash, ExpiresAt: testNow,
	}
	_, err = svc.Open(context.Background(), raw)
	requireAppError(t, err, 404, "not_found")

	// Active share whose file is gone must also be a uniform 404.
	raw2, hash2, err := GenerateToken()
	require.NoError(t, err)
	repo.shares[uuid.New()] = Share{
		ID: uuid.New(), FileID: fileID, TokenHash: hash2, ExpiresAt: testNow.Add(time.Hour),
	}
	delete(blobs.files, fileID)
	_, err = svc.Open(context.Background(), raw2)
	requireAppError(t, err, 404, "not_found")
}

func TestOpenShareRejectsMissingFileInDownload(t *testing.T) {
	svc, _, _, owner, fileID := newTestService(t)
	created, err := svc.Create(context.Background(), CreateInput{OwnerID: owner, FileID: fileID})
	require.NoError(t, err)

	svc.files = &fakeFiles{files: map[uuid.UUID]files.File{}, getErr: apperr.NotFound("file not found")}
	_, err = svc.Open(context.Background(), created.Token)
	requireAppError(t, err, 404, "not_found")
}

func TestRevokeShareIsOwnerScoped(t *testing.T) {
	svc, repo, _, owner, fileID := newTestService(t)
	created, err := svc.Create(context.Background(), CreateInput{OwnerID: owner, FileID: fileID})
	require.NoError(t, err)

	requireAppError(t, svc.Revoke(context.Background(), uuid.New(), created.Share.ID), 404, "not_found")
	require.Contains(t, repo.shares, created.Share.ID)

	require.NoError(t, svc.Revoke(context.Background(), owner, created.Share.ID))
	require.NotContains(t, repo.shares, created.Share.ID)

	requireAppError(t, svc.Revoke(context.Background(), owner, created.Share.ID), 404, "not_found")
}

func TestGenerateTokenIsRandomAndHashed(t *testing.T) {
	a, hashA, err := GenerateToken()
	require.NoError(t, err)
	b, hashB, err := GenerateToken()
	require.NoError(t, err)

	require.NotEqual(t, a, b)
	require.NotEqual(t, hashA, hashB)
	require.Len(t, hashA, 32)
	require.Equal(t, HashToken(a), hashA)
	require.NotEqual(t, []byte(a), hashA)
}
