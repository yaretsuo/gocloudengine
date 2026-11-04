//go:build integration

package integration

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

type uploadGuardStorage struct {
	*storage.Local
	key     string
	deletes []string
}

func (s *uploadGuardStorage) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	s.key = id.Key
	return s.Local.PutUpload(ctx, id, r)
}

func (s *uploadGuardStorage) Delete(ctx context.Context, key string) error {
	s.deletes = append(s.deletes, key)
	return s.Local.Delete(ctx, key)
}

func TestUploadTransactionErrorsRetainBlob(t *testing.T) {
	for _, beforeCommit := range []bool{false, true} {
		name := "commit succeeded but response lost"
		if beforeCommit {
			name = "rollback before commit retains orphan conservatively"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			user, token := h.userToken(t, 1<<20)
			fault := errors.New("injected transaction response failure")
			blobs := &uploadGuardStorage{Local: h.store}
			journal := files.NewUploadOperations(h.db)
			executor := &completionExecutor{UploadExecutor: journal}
			if beforeCommit {
				executor.insideT2 = func(context.Context) error { return fault }
			} else {
				executor.t2 = func(_ context.Context, run func() error) error {
					if e := run(); e != nil {
						return e
					}
					return fault
				}
			}
			pipeline, e := upload.NewPipeline(journal, executor, blobs, integrationUploadPolicy())
			require.NoError(t, e)
			svc, e := files.NewService(files.NewPostgresRepository(h.db), database.NewTransactor(h.db), blobs, testMaxUpload, h.log).WithUploader(pipeline)
			require.NoError(t, e)
			const payload = "keep these bytes despite a lost transaction response"
			_, err := svc.Upload(context.Background(), files.UploadInput{
				OwnerID: user.ID, Name: "commit.txt", Reader: strings.NewReader(payload),
			})
			if beforeCommit {
				require.ErrorIs(t, err, fault)
			} else {
				require.NoError(t, err)
			}
			require.Empty(t, blobs.deletes)
			require.NotEmpty(t, blobs.key)

			// This is a separate pool query after the writer transaction finished.
			var count int
			require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM files WHERE owner_id = $1`, user.ID).Scan(&count))
			if beforeCommit {
				require.Zero(t, count)
			} else {
				require.Equal(t, 1, count)
				var id uuid.UUID
				var key string
				var hash []byte
				require.NoError(t, h.db.QueryRow(`SELECT id, storage_key, sha256 FROM files WHERE owner_id = $1`, user.ID).Scan(&id, &key, &hash))
				require.Equal(t, blobs.key, key)
				sum := sha256.Sum256([]byte(payload))
				require.Equal(t, sum[:], hash)
				resp := h.call(t, http.MethodGet, "/api/v1/files/"+id.String()+"/content", token, nil, "")
				require.Equal(t, http.StatusOK, resp.Status)
				require.Equal(t, payload, string(resp.Body))
			}

			// Even an apparently orphaned blob is protected from destructive fsck.
			inspector := maintenance.NewInspector(maintenance.NewPostgresStore(h.db), blobs, h.log)
			_, err = inspector.Run(context.Background(), maintenance.FsckOptions{DeleteOrphans: true})
			require.ErrorIs(t, err, maintenance.ErrDestructiveFsckDisabled)
			require.Empty(t, blobs.deletes)
			body, _, err := h.store.Open(context.Background(), blobs.key)
			require.NoError(t, err)
			defer body.Close()
			content, err := io.ReadAll(body)
			require.NoError(t, err)
			require.Equal(t, payload, string(content))
		})
	}
}
