//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

func multipartUpload(t testing.TB, name string, payload []byte, trailing int) (*bytes.Buffer, string) {
	t.Helper()
	buf := &bytes.Buffer{}
	mw := multipart.NewWriter(buf)
	require.NoError(t, mw.WriteField("ignored_before", "metadata"))
	part, err := mw.CreateFormFile("file", name)
	require.NoError(t, err)
	_, err = part.Write(payload)
	require.NoError(t, err)
	if trailing > 0 {
		require.NoError(t, mw.WriteField("ignored_after", strings.Repeat("x", trailing)))
	}
	require.NoError(t, mw.Close())
	return buf, mw.FormDataContentType()
}

func requireDownloadAndShare(t *testing.T, h *harness, id uuid.UUID, token string, payload []byte) {
	t.Helper()
	r := h.call(t, http.MethodGet, "/api/v1/files/"+id.String()+"/content", token, nil, "")
	require.Equal(t, 200, r.Status, string(r.Body))
	require.Equal(t, payload, r.Body)
	sum := sha256.Sum256(payload)
	require.Equal(t, hex.EncodeToString(sum[:]), r.Header.Get("X-Content-SHA256"))
	status, body := h.json(t, http.MethodPost, "/api/v1/files/"+id.String()+"/shares", token, nil)
	require.Equal(t, 201, status, string(body))
	share := decodeJSON[struct {
		Token string `json:"token"`
	}](t, body)
	r = h.call(t, http.MethodGet, "/s/"+share.Token, "", nil, "")
	require.Equal(t, 200, r.Status, string(r.Body))
	require.Equal(t, payload, r.Body)
}

// These replace the old fake-SQL Service.Upload streaming tests with the
// production handler, real HTTP, PostgreSQL journal and actual Local storage.
func TestProductionUploadContracts(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("http2=%v", h2), func(t *testing.T) {
			h := newUploadHarness(t, nil, h2)
			u, token := h.userToken(t, 1<<20)
			folder := h.createFolder(t, token, "target", "")
			for _, payload := range [][]byte{[]byte("hello world"), {}, {0, 1, 2, 3}} {
				buf, ct := multipartUpload(t, "  report.txt ", payload, 16<<10)
				r := h.call(t, http.MethodPost, "/api/v1/files?folder_id="+folder.ID.String(), token, buf, ct)
				require.Equal(t, 201, r.Status, string(r.Body))
				f := decodeJSON[fileJSON](t, r.Body)
				require.Equal(t, "/api/v1/files/"+f.ID.String(), r.Header.Get("Location"))
				var state, key string
				var owner, fileID uuid.UUID
				var size int64
				require.NoError(t, h.db.QueryRow(`SELECT o.state,o.storage_key,o.owner_id,o.file_id,f.size FROM upload_operations o JOIN files f ON f.upload_operation_id=o.id WHERE f.id=$1`, f.ID).Scan(&state, &key, &owner, &fileID, &size))
				require.Equal(t, "committed", state)
				require.Equal(t, u.ID, owner)
				require.Equal(t, f.ID, fileID)
				require.Equal(t, int64(len(payload)), size)
				requireDownloadAndShare(t, h, f.ID, token, payload)
			}
			buf, ct := multipartUpload(t, "file", []byte("unauth"), 0)
			r := h.call(t, http.MethodPost, "/api/v1/files", "", buf, ct)
			require.Equal(t, 401, r.Status)
			buf, ct = multipartUpload(t, "file", []byte("bad folder"), 0)
			r = h.call(t, http.MethodPost, "/api/v1/files?folder_id="+uuid.NewString(), token, buf, ct)
			require.Equal(t, 404, r.Status, string(r.Body))
			other := h.createUser(t, 1<<20)
			foreign, err := files.NewPostgresRepository(h.db).CreateFolder(t.Context(), files.Folder{OwnerID: other.ID, Name: "foreign"})
			require.NoError(t, err)
			buf, ct = multipartUpload(t, "file", []byte("foreign"), 0)
			r = h.call(t, http.MethodPost, "/api/v1/files?folder_id="+foreign.ID.String(), token, buf, ct)
			require.Equal(t, 404, r.Status, string(r.Body))
		})
	}
}

func TestProductionLegacyNullOperationDownloadAndShare(t *testing.T) {
	h := newHarness(t)
	u, token := h.userToken(t, 1<<20)
	payload := []byte("legacy bytes")
	key := storage.NewKey()
	_, err := h.store.Put(t.Context(), key, bytes.NewReader(payload))
	require.NoError(t, err)
	sum := sha256.Sum256(payload)
	f, err := files.NewPostgresRepository(h.db).CreateFile(t.Context(), files.File{OwnerID: u.ID, Name: "legacy", Size: int64(len(payload)), MIME: "text/plain", SHA256: sum[:], StorageKey: key})
	require.NoError(t, err)
	var op uuid.NullUUID
	require.NoError(t, h.db.QueryRow(`SELECT upload_operation_id FROM files WHERE id=$1`, f.ID).Scan(&op))
	require.False(t, op.Valid)
	requireDownloadAndShare(t, h, f.ID, token, payload)
}

func TestProductionUploadFaultResponses(t *testing.T) {
	for _, mode := range []string{"rollback", "commit_eof", "timeout_rollback", "timeout_committed", "unknown", "wire_commit_eof", "quota_revalidation"} {
		t.Run(mode, func(t *testing.T) {
			var key atomic.Value
			var dropped atomic.Bool
			h := newUploadHarness(t, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
				blobs := &uploadGuardStorage{Local: s}
				e := &completionExecutor{UploadExecutor: j}
				switch mode {
				case "quota_revalidation":
					e.t2 = func(ctx context.Context, run func() error) error {
						_, err := testDB.ExecContext(ctx, `UPDATE users SET quota_bytes=0 WHERE id=(SELECT owner_id FROM upload_operations WHERE storage_key=$1)`, key.Load().(string))
						if err != nil {
							return err
						}
						return run()
					}
				case "rollback":
					e.insideT2 = func(context.Context) error { return io.ErrUnexpectedEOF }
				case "commit_eof", "unknown":
					e.t2 = func(_ context.Context, run func() error) error {
						if err := run(); err != nil {
							return err
						}
						return io.ErrUnexpectedEOF
					}
					if mode == "unknown" {
						e.t3 = func(context.Context, func() error) error { return errors.New("primary resolution unavailable") }
					}
				case "timeout_rollback":
					p.FinalizeMargin = 300 * time.Millisecond
					e.insideT2 = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
				case "timeout_committed":
					p.FinalizeMargin = 300 * time.Millisecond
					e.t2 = func(ctx context.Context, run func() error) error {
						if err := run(); err != nil {
							return err
						}
						<-ctx.Done()
						return ctx.Err()
					}
				case "wire_commit_eof":
					cfg, err := pgx.ParseConfig(testDSN)
					if err != nil {
						return nil, err
					}
					cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
					var commits atomic.Int32
					cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
						conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
						if err != nil {
							return nil, err
						}
						// T1, two confirmations (including the filesystem fence), preflight, T2.
						return &commitReplyDropConn{Conn: conn, commits: &commits, dropped: &dropped, dropAt: 5}, nil
					}
					db := stdlib.OpenDB(*cfg)
					t.Cleanup(func() { db.Close() })
					wire := files.NewUploadOperations(db)
					return upload.NewPipeline(wire, wire, &captureUploadStore{uploadGuardStorage: blobs, key: &key}, p)
				}
				return upload.NewPipeline(j, e, &captureUploadStore{uploadGuardStorage: blobs, key: &key}, p)
			}, false)
			u, token := h.userToken(t, 1<<20)
			payload := []byte("committed bytes must survive response loss")
			buf, ct := multipartUpload(t, "fault.txt", payload, 4096)
			r := h.call(t, http.MethodPost, "/api/v1/files", token, buf, ct)
			if mode == "rollback" || mode == "timeout_rollback" || mode == "unknown" || mode == "quota_revalidation" {
				require.NotEqual(t, 201, r.Status, string(r.Body))
			} else {
				require.Equal(t, 201, r.Status, string(r.Body))
				f := decodeJSON[fileJSON](t, r.Body)
				requireDownloadAndShare(t, h, f.ID, token, payload)
			}
			if mode == "quota_revalidation" {
				require.Equal(t, http.StatusRequestEntityTooLarge, r.Status, string(r.Body))
				require.Equal(t, "quota_exceeded", errorCode(t, r.Body))
			}
			if mode == "timeout_rollback" {
				require.Equal(t, http.StatusRequestTimeout, r.Status, string(r.Body))
				require.Equal(t, "request_timeout", errorCode(t, r.Body))
			}
			if mode == "wire_commit_eof" {
				require.True(t, dropped.Load())
			}
			var state string
			var n int
			require.NoError(t, h.db.QueryRow(`SELECT state FROM upload_operations WHERE owner_id=$1`, u.ID).Scan(&state))
			require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM files WHERE owner_id=$1`, u.ID).Scan(&n))
			if mode == "rollback" || mode == "timeout_rollback" || mode == "quota_revalidation" {
				require.Equal(t, "aborted", state)
				require.Zero(t, n)
			} else {
				require.Equal(t, "committed", state)
				require.Equal(t, 1, n)
			}
			b, _, err := h.store.Open(t.Context(), key.Load().(string))
			require.NoError(t, err)
			data, err := io.ReadAll(b)
			b.Close()
			require.NoError(t, err)
			require.Equal(t, payload, data)
		})
	}
}

type captureUploadStore struct {
	*uploadGuardStorage
	key *atomic.Value
}

func (s *captureUploadStore) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	s.key.Store(id.Key)
	return s.uploadGuardStorage.PutUpload(ctx, id, r)
}

func TestProductionCapacityAndLegacyWriterFailClosed(t *testing.T) {
	var pipeline *upload.Pipeline
	h := newUploadHarness(t, func(_ *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
		j, err := files.NewCapacityBoundUploadOperations(testDB, 1)
		if err != nil {
			return nil, err
		}
		pipeline, err = upload.NewPipeline(j, j, s, p)
		return pipeline, err
	}, false)
	u, token := h.userToken(t, 1<<20)
	buf, ct := multipartUpload(t, "capacity", []byte("never write"), 0)
	r := h.call(t, http.MethodPost, "/api/v1/files", token, buf, ct)
	require.Equal(t, 503, r.Status, string(r.Body))
	require.Equal(t, "upload_capacity", errorCode(t, r.Body))
	require.Equal(t, "upload_capacity", r.Header.Get("X-Upload-Error-Code"))
	var n int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM upload_operations WHERE owner_id=$1`, u.ID).Scan(&n))
	require.Zero(t, n)
	count := 0
	require.NoError(t, h.store.Walk(t.Context(), func(string, int64) error { count++; return nil }))
	require.Zero(t, count)
	require.Equal(t, uint64(1), pipeline.Metrics().Rejected)
	require.Zero(t, pipeline.Metrics().Unknown, "confirmed absent admission is not an unknown COMMIT")
}

func TestProductionRetentionKeepsCommittedJournal(t *testing.T) {
	h := newHarness(t)
	u, token := h.userToken(t, 1<<20)
	status, body := h.upload(t, token, "retained", []byte("payload"), "")
	require.Equal(t, 201, status, string(body))
	f := decodeJSON[fileJSON](t, body)
	_, err := h.db.Exec(`UPDATE files SET deleted_at=clock_timestamp()-interval '2 days' WHERE id=$1`, f.ID)
	require.NoError(t, err)
	janitor := maintenance.New(maintenance.NewPostgresStore(h.db), database.NewTransactor(h.db), h.store, nil, time.Hour, h.log)
	_, err = janitor.RunOnce(t.Context())
	require.NoError(t, err)
	var state, key string
	var id uuid.UUID
	require.NoError(t, h.db.QueryRow(`SELECT id,state,storage_key FROM upload_operations WHERE owner_id=$1`, u.ID).Scan(&id, &state, &key))
	require.Equal(t, "committed", state)
	_, err = files.NewUploadOperations(h.db).ConfirmAbortedUpload(t.Context(), u.ID, id)
	require.ErrorIs(t, err, files.ErrUploadCleanupDenied)
	err = files.NewUploadOperations(h.db).WithTx(t.Context(), u.ID, id, func(tx *files.UploadOperationTx) error { _, err := tx.Finalize(operationContent()); return err })
	require.True(t, apperr.IsNotFound(err))
	_, _, err = h.store.Open(t.Context(), key)
	require.ErrorIs(t, err, storage.ErrNotFound)
}
