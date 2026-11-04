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
)

// commitResponseFault uses real PostgreSQL transactions. It simulates an error
// returned instead of the COMMIT response, not a PostgreSQL wire-level fault.
type commitResponseFault struct {
	database.Transactor
	beforeCommit bool
	err          error
}

func (t commitResponseFault) WithTx(ctx context.Context, fn func(context.Context, database.Querier) error) error {
	err := t.Transactor.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
		if err := fn(ctx, q); err != nil {
			return err
		}
		if t.beforeCommit {
			return t.err // The real transaction rolls back.
		}
		return nil
	})
	if err != nil {
		return err
	}
	return t.err // Real COMMIT succeeded; hide its successful response.
}

type uploadGuardStorage struct {
	storage.Storage
	key     string
	deletes []string
}

func (s *uploadGuardStorage) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	s.key = key
	return s.Storage.Put(ctx, key, r)
}

func (s *uploadGuardStorage) Delete(ctx context.Context, key string) error {
	s.deletes = append(s.deletes, key)
	return s.Storage.Delete(ctx, key)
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
			blobs := &uploadGuardStorage{Storage: h.store}
			svc := files.NewService(files.NewPostgresRepository(h.db), commitResponseFault{
				Transactor: database.NewTransactor(h.db), beforeCommit: beforeCommit, err: fault,
			}, blobs, testMaxUpload, h.log)
			const payload = "keep these bytes despite a lost transaction response"
			_, err := svc.Upload(context.Background(), files.UploadInput{
				OwnerID: user.ID, Name: "commit.txt", Reader: strings.NewReader(payload),
			})
			require.ErrorIs(t, err, fault)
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
