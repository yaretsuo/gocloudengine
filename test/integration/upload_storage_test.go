//go:build integration

package integration

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type confirmationResponseError struct{ operations *files.UploadOperations }

func (c confirmationResponseError) ConfirmAbortedUpload(ctx context.Context, owner, id uuid.UUID) (storage.UploadIdentity, error) {
	identity, err := c.operations.ConfirmAbortedUpload(ctx, owner, id)
	if err != nil {
		return identity, err
	}
	return identity, io.ErrUnexpectedEOF // Read transaction committed; response hidden.
}

func TestExplicitUploadCleanupRequiresAbortedAndNoReferences(t *testing.T) {
	for _, state := range []string{"pending", "committed", "aborted", "referenced-by-key", "referenced-by-id", "referenced-by-operation", "unavailable", "unknown-commit"} {
		t.Run(state, func(t *testing.T) {
			r, owner, id, op := operationFixture(t, time.Hour)
			root := t.TempDir()
			blobs, err := storage.NewLocal(root)
			require.NoError(t, err)
			defer blobs.Close()
			identity := storage.UploadIdentity{OperationID: id, Key: op.StorageKey}
			_, err = blobs.PutUpload(t.Context(), identity, strings.NewReader("payload"))
			require.NoError(t, err)
			// A crash can leave an additional partial attempt for this identity.
			dir := filepath.Join(root, "objects", ".tmp", "uploads", id.String(), strings.ReplaceAll(op.StorageKey, "/", "_"))
			require.NoError(t, os.MkdirAll(dir, 0o750))
			temp := filepath.Join(dir, uuid.NewString())
			require.NoError(t, os.WriteFile(temp, []byte("partial"), 0o600))
			legacy := filepath.Join(root, "objects", ".tmp", uuid.NewString())
			require.NoError(t, os.WriteFile(legacy, []byte("legacy"), 0o600))
			ancient := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
			for _, name := range []string{temp, legacy} {
				require.NoError(t, os.Chtimes(name, ancient, ancient))
			}

			if state == "committed" {
				require.NoError(t, r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Finalize(operationContent()); return err }))
			} else if state != "pending" {
				require.NoError(t, r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Abort("cancelled", false); return err }))
			}
			if strings.HasPrefix(state, "referenced-") {
				key, fileID := storage.NewKey(), uuid.New()
				var linked any
				switch state {
				case "referenced-by-key":
					key = op.StorageKey
				case "referenced-by-id":
					fileID = op.FileID
				case "referenced-by-operation":
					linked = id
				}
				_, err = testDB.Exec(`INSERT INTO files(id,owner_id,name,size,mime,sha256,storage_key,upload_operation_id,deleted_at)
				VALUES($1,$2,'retained trash',7,'text/plain',$3,$4,$5,clock_timestamp())`, fileID, owner, make([]byte, 32), key, linked)
				require.NoError(t, err)
			}
			var confirmation maintenance.AbortedUploadConfirmer = r
			if state == "unavailable" {
				db, err := sql.Open("pgx", testDSN)
				require.NoError(t, err)
				require.NoError(t, db.Close())
				confirmation = files.NewUploadOperations(db)
			} else if state == "unknown-commit" {
				confirmation = confirmationResponseError{r}
			}

			cleanup := maintenance.NewUploadCleanup(confirmation, blobs)
			err = cleanup.Cleanup(t.Context(), owner, id)
			if state == "aborted" {
				require.NoError(t, err)
				require.NoError(t, cleanup.Cleanup(t.Context(), owner, id))
				_, err = blobs.Stat(t.Context(), op.StorageKey)
				require.ErrorIs(t, err, storage.ErrNotFound)
				_, err = os.Stat(temp)
				require.ErrorIs(t, err, os.ErrNotExist)
			} else {
				require.Error(t, err)
				_, err = blobs.Stat(t.Context(), op.StorageKey)
				require.NoError(t, err)
				_, err = os.Stat(temp)
				require.NoError(t, err)
			}
			_, err = os.Stat(legacy)
			require.NoError(t, err)
			var n int
			require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM upload_operations WHERE id=$1`, id).Scan(&n))
			require.Equal(t, 1, n, "cleanup must retain tombstones")

			// Stage-1 guards also protect real pending/committed objects and temp.
			if state == "pending" || state == "committed" {
				store := maintenance.NewPostgresStore(testDB)
				inspector := maintenance.NewInspector(store, blobs, nil)
				_, err = inspector.Run(t.Context(), maintenance.FsckOptions{DeleteOrphans: true})
				require.ErrorIs(t, err, maintenance.ErrDestructiveFsckDisabled)
				_, err = inspector.Run(t.Context(), maintenance.FsckOptions{})
				require.NoError(t, err)
				janitor := maintenance.New(store, database.NewTransactor(testDB), blobs, nil, 7*24*time.Hour, nil)
				_, err = janitor.RunOnce(t.Context())
				require.NoError(t, err)
				_, err = blobs.Stat(t.Context(), op.StorageKey)
				require.NoError(t, err)
				for _, name := range []string{temp, legacy} {
					_, err = os.Stat(name)
					require.NoError(t, err)
				}
			}
		})
	}
}

func TestUncommittedAbortDoesNotAuthorizeCleanup(t *testing.T) {
	r, owner, id, op := operationFixture(t, time.Hour)
	blobs, err := storage.NewLocal(t.TempDir())
	require.NoError(t, err)
	defer blobs.Close()
	identity := storage.UploadIdentity{OperationID: id, Key: op.StorageKey}
	_, err = blobs.PutUpload(t.Context(), identity, strings.NewReader("payload"))
	require.NoError(t, err)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
			_, err := tx.Abort("cancelled", false)
			if err != nil {
				return err
			}
			close(entered)
			<-release
			return io.ErrUnexpectedEOF // Roll back.
		})
	}()
	defer func() { close(release); require.ErrorIs(t, <-done, io.ErrUnexpectedEOF) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("abort did not reach barrier")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err = maintenance.NewUploadCleanup(r, blobs).Cleanup(ctx, owner, id)
	require.Error(t, err)
	_, err = blobs.Stat(t.Context(), op.StorageKey)
	require.NoError(t, err)
}
