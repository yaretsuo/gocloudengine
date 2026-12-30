//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

func copyTestTree(t testing.TB, source, target string) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(source, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(target, rel)
		if d.IsDir() {
			return os.MkdirAll(dest, 0o750)
		}
		if !d.Type().IsRegular() {
			return fs.ErrInvalid
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0o640)
	}))
}

func TestUploadPairedBackupRestoreRehearsal(t *testing.T) {
	s := newRecoveryFixture(t)
	committed := s.intent(t, time.Hour)
	s.put(t, committed)
	require.NoError(t, s.repo.WithTx(t.Context(), s.owner, committed.ID, func(tx *files.UploadOperationTx) error { _, err := tx.Finalize(operationContent()); return err }))
	require.ErrorContains(t, database.GuardUploadRollback(t.Context(), s.db), "journal must be preserved")
	pending := s.intent(t, 100*time.Millisecond)
	s.put(t, pending)
	aborted := s.aborted(t)
	s.put(t, aborted)
	legacyKey := storage.NewKey()
	payload := []byte("payload")
	sum := sha256.Sum256(payload)
	_, err := s.blobs.Put(t.Context(), legacyKey, bytes.NewReader(payload))
	require.NoError(t, err)
	legacy, err := files.NewPostgresRepository(s.db).CreateFile(t.Context(), files.File{OwnerID: s.owner, Name: "legacy", Size: 7, MIME: "text/plain", SHA256: sum[:], StorageKey: legacyKey})
	require.NoError(t, err)
	_, err = files.NewPostgresRepository(s.db).RenameFile(t.Context(), s.owner, legacy.ID, "renamed")
	require.NoError(t, err)
	var modified time.Time
	require.NoError(t, s.db.QueryRow("SELECT modified_at FROM files WHERE id=$1", legacy.ID).Scan(&modified))
	h := versionHarness(t, s)
	token := fixtureAccessToken(t, s.db, s.owner)
	replaceContent(t, h, token, committed.FileID, 1, "payload")
	requireDownloadAndShare(t, h, committed.FileID, token, payload)
	requireDownloadAndShare(t, h, legacy.ID, token, payload)
	h.server.Close() // quiescent writers, handlers, and no workers in fixture
	u, err := url.Parse(s.dsn)
	require.NoError(t, err)
	schema := u.Query().Get("search_path")
	code, output, err := testContainer.Exec(t.Context(), []string{"pg_dump", "-U", "gocloud", "-d", "gocloud_integration", "--no-owner", "--no-privileges", "--schema=" + schema}, tcexec.Multiplexed())
	require.NoError(t, err)
	dump, err := io.ReadAll(output)
	require.NoError(t, err)
	require.Equal(t, 0, code, string(dump))
	backup := t.TempDir()
	copyTestTree(t, s.root, backup)
	_, err = s.db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
	require.NoError(t, err)
	path := "/tmp/restore_" + uuid.NewString() + ".sql"
	require.NoError(t, testContainer.CopyToContainer(t.Context(), dump, path, 0o600))
	code, output, err = testContainer.Exec(t.Context(), []string{"psql", "-U", "gocloud", "-d", "gocloud_integration", "-v", "ON_ERROR_STOP=1", "-f", path}, tcexec.Multiplexed())
	require.NoError(t, err)
	restoredOutput, err := io.ReadAll(output)
	require.NoError(t, err)
	require.Equal(t, 0, code, string(restoredOutput))
	restoredRoot := t.TempDir()
	copyTestTree(t, backup, restoredRoot)
	restored, err := storage.NewLocal(restoredRoot)
	require.NoError(t, err)
	t.Cleanup(func() { restored.Close() })
	require.NoError(t, upload.CheckReady(t.Context(), s.db))
	var after time.Time
	require.NoError(t, s.db.QueryRow("SELECT modified_at FROM files WHERE id=$1 AND name='renamed'", legacy.ID).Scan(&after))
	require.Equal(t, modified, after)
	h = newDBHarness(t, s.db, restored, nil, false)
	requireDownloadAndShare(t, h, committed.FileID, token, payload)
	requireDownloadAndShare(t, h, legacy.ID, token, payload)
	var rows int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM upload_operations`).Scan(&rows))
	require.Equal(t, 4, rows)
	require.Equal(t, "payload", string(versionCall(t, h, token, "GET", "/api/v1/files/"+committed.FileID.String()+"/versions/"+committed.FileID.String()+"/content", nil, 200)))
	waitRecoveryExpiry(t, s.db, pending.ExpiresAt)
	w := s.worker(t, s.repo, restored, recoveryPolicy())
	require.NoError(t, w.RunOnce(t.Context()))
	for _, op := range []files.UploadOperation{pending, aborted} {
		var state string
		require.NoError(t, s.db.QueryRow(`SELECT state FROM upload_operations WHERE id=$1`, op.ID).Scan(&state))
		require.Equal(t, "aborted", state)
		_, _, err := restored.Open(t.Context(), op.StorageKey)
		require.ErrorIs(t, err, storage.ErrNotFound)
	}
	requireDownloadAndShare(t, h, committed.FileID, token, payload)
	inspector := maintenance.NewInspector(maintenance.NewPostgresStore(s.db), restored, h.log)
	report, err := inspector.Run(t.Context(), maintenance.FsckOptions{Grace: 0})
	require.NoError(t, err)
	require.Zero(t, report.Problems())
}

func TestUploadMigrationDownUpOnDisposableSchema(t *testing.T) {
	s := newRecoveryFixture(t)
	legacy, err := files.NewPostgresRepository(s.db).CreateFile(t.Context(), files.File{OwnerID: s.owner, Name: "legacy", MIME: "text/plain", SHA256: make([]byte, 32), StorageKey: storage.NewKey()})
	require.NoError(t, err)
	// No operations have ever existed in this disposable schema. Down 8 is
	// destructive and is NOT an allowable production rollback after activation.
	require.NoError(t, database.GuardUploadRollback(t.Context(), s.db))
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
	require.NoError(t, database.Down(t.Context(), s.db))
	v, dirty, err := database.Version(t.Context(), s.db)
	require.NoError(t, err)
	require.Equal(t, uint(11), v)
	require.False(t, dirty)
	require.Error(t, upload.CheckReady(t.Context(), s.db))
	require.NoError(t, database.Down(t.Context(), s.db))
	v, _, err = database.Version(t.Context(), s.db)
	require.NoError(t, err)
	require.Equal(t, uint(10), v)
	require.NoError(t, database.Down(t.Context(), s.db))
	require.NoError(t, database.Up(t.Context(), s.db))
	require.NoError(t, upload.CheckReady(context.Background(), s.db))
	var op uuid.NullUUID
	require.NoError(t, s.db.QueryRow(`SELECT upload_operation_id FROM files WHERE id=$1`, legacy.ID).Scan(&op))
	require.False(t, op.Valid)
}
