//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const sessionAPI = "/api/v1/upload-sessions"
const testChunk = 1 << 20

type sessionView struct {
	ID             uuid.UUID `json:"id"`
	FileID         uuid.UUID `json:"file_id"`
	State          string    `json:"state"`
	Prefix         string    `json:"prefix_sha256"`
	ConfirmedBytes int64     `json:"confirmed_bytes"`
	ExpiresAt      time.Time `json:"expires_at"`
}

func sessionFixture(t *testing.T, journal *files.UploadOperations, store upload.SessionStorage, limits resource.Limits, probe resource.Probe) *upload.Sessions {
	t.Helper()
	budget, err := resource.NewUploadBudget(limits, 0, probe)
	require.NoError(t, err)
	p := upload.DefaultSessionPolicy()
	p.ChunkBytes = testChunk
	s, err := upload.NewSessions(journal.WithDiskLimits(limits, probe), store, budget, integrationUploadPolicy(), p, 0,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	t.Cleanup(s.Close)
	return s
}

func readSessionView(t *testing.T, h *harness, method, path, token string, body any, want int) sessionView {
	t.Helper()
	status, raw := h.json(t, method, path, token, body)
	require.Equal(t, want, status, string(raw))
	var resp sessionView
	require.NoError(t, json.Unmarshal(raw, &resp))
	return resp
}

func expectSessionError(t *testing.T, response callResponse, status int, code string) {
	t.Helper()
	require.Equal(t, status, response.Status, string(response.Body))
	require.Equal(t, code, response.Header.Get("X-Upload-Error-Code"))
}

func TestUploadSessionsResumeAndQuota(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("http2=%v", h2), func(t *testing.T) {
			f := newRecoveryFixture(t)
			limits := resource.Defaults()
			service := sessionFixture(t, f.repo, f.blobs, limits, f.blobs.Capacity)
			h := newDBHarness(t, f.db, f.blobs, nil, h2, service)
			owner, token := h.userToken(t, testChunk)
			_, intruder := h.userToken(t, resource.UnlimitedQuota)
			intent := map[string]any{"request_id": uuid.New(), "name": "resume.bin", "size": testChunk + 3}
			status, body := h.json(t, http.MethodPost, sessionAPI, token, intent)
			require.Equal(t, http.StatusRequestEntityTooLarge, status)
			require.Contains(t, string(body), "quota_exceeded")
			quotaTx := database.NewTransactor(f.db)
			require.NoError(t, users.SetQuota(t.Context(), quotaTx, owner.Email, resource.UnlimitedQuota))
			session := readSessionView(t, h, http.MethodPost, sessionAPI, token, intent, http.StatusCreated)
			path := sessionAPI + "/" + session.ID.String()
			require.Equal(t, session.ID, readSessionView(t, h, http.MethodPost, sessionAPI, token, intent, http.StatusCreated).ID)
			require.Equal(t, session.ID, readSessionView(t, h, http.MethodGet, sessionAPI+"/requests/"+fmt.Sprint(intent["request_id"]), token, nil, http.StatusOK).ID)
			require.ErrorContains(t, users.SetQuota(t.Context(), quotaTx, owner.Email, testChunk), "active upload reservations")
			require.NoError(t, users.SetQuota(t.Context(), quotaTx, owner.Email, testChunk+3))
			require.NoError(t, users.SetQuota(t.Context(), quotaTx, owner.Email, resource.UnlimitedQuota))
			for _, request := range []struct{ method, path string }{
				{http.MethodGet, path},
				{http.MethodDelete, path},
				{http.MethodPost, path + "/finalize"},
			} {
				status, _ := h.json(t, request.method, request.path, intruder, nil)
				require.Equal(t, http.StatusNotFound, status)
			}
			part := bytes.Repeat([]byte{0x5a}, testChunk)
			expectSessionError(t, h.call(t, http.MethodPut, path+"/parts/0", intruder, bytes.NewReader(part), "application/octet-stream"),
				http.StatusNotFound, "not_found")
			put := func(offset string, data []byte) callResponse {
				return h.call(t, http.MethodPut, path+"/parts/"+offset, token, bytes.NewReader(data), "application/octet-stream")
			}
			expectSessionError(t, put("9223372036854775808", part), http.StatusBadRequest, "validation_error")
			expectSessionError(t, put("1", part), http.StatusBadRequest, "validation_error")
			expectSessionError(t, put("1048576", []byte("end")), http.StatusConflict, "upload_offset")
			expectSessionError(t, put("0", part[:len(part)-1]), http.StatusBadRequest, "part_length")
			// A body without a trustworthy Content-Length must still end on
			// the boundary. The tentative suffix can be replayed safely.
			overlong := io.MultiReader(bytes.NewReader(part), bytes.NewReader([]byte{1}))
			expectSessionError(t, h.call(t, http.MethodPut, path+"/parts/0", token, overlong, "application/octet-stream"),
				http.StatusBadRequest, "part_length")
			require.Zero(t, readSessionView(t, h, http.MethodGet, path, token, nil, http.StatusOK).ConfirmedBytes)
			expectSessionError(t, put("1048576", []byte("overflow")), http.StatusConflict, "upload_offset")
			require.Equal(t, http.StatusConflict, h.call(t, http.MethodPost, path+"/finalize", token, nil, "").Status)
			require.Equal(t, http.StatusOK, put("0", part).Status)
			confirmed := readSessionView(t, h, http.MethodGet, path, token, nil, http.StatusOK)
			require.EqualValues(t, testChunk, confirmed.ConfirmedBytes)
			require.Equal(t, http.StatusOK, put("0", part).Status)
			expectSessionError(t, put("0", bytes.Repeat([]byte{0x22}, testChunk)), http.StatusConflict, "part_conflict")
			require.Equal(t, confirmed.ExpiresAt, readSessionView(t, h, http.MethodGet, path, token, nil, http.StatusOK).ExpiresAt)
			require.Equal(t, http.StatusNotFound, h.call(t, http.MethodGet, "/api/v1/files/"+readFileID(t, f, session.ID), token, nil, "").Status)
			audit, err := storage.OpenLocalReadOnly(f.root)
			require.NoError(t, err)
			defer audit.Close()
			report, err := maintenance.CheckUploadStages(t.Context(), f.db, audit, maintenance.FsckOptions{BatchSize: 10, SampleLimit: 10})
			require.NoError(t, err)
			require.Equal(t, 1, report.Checked)
			require.Zero(t, report.Problems)

			h.server.Close()
			service.Close()
			service = sessionFixture(t, f.repo, f.blobs, limits, f.blobs.Capacity)
			h = newDBHarness(t, f.db, f.blobs, nil, h2, service)
			require.Equal(t, confirmed, readSessionView(t, h, http.MethodGet, path, token, nil, http.StatusOK))
			expectSessionError(t, put("1048576", []byte("long")), http.StatusBadRequest, "part_length")
			require.Equal(t, http.StatusOK, put("1048576", []byte("end")).Status)
			readSessionView(t, h, http.MethodPost, path+"/finalize", token, nil, http.StatusAccepted)
			require.Eventually(t, func() bool {
				state, err := f.repo.ReadSession(t.Context(), owner.ID, session.ID)
				return err == nil && state.State == files.UploadCommitted
			}, 5*time.Second, 20*time.Millisecond)
			committed := readSessionView(t, h, http.MethodPost, path+"/finalize", token, nil, http.StatusOK)
			require.Equal(t, "committed", committed.State)
			filePath := "/api/v1/files/" + committed.FileID.String()
			data := h.call(t, http.MethodGet, filePath+"/content", token, nil, "")
			require.Equal(t, http.StatusOK, data.Status)
			expected := sha256.Sum256(append(part, []byte("end")...))
			require.Equal(t, expected, sha256.Sum256(data.Body))
			var hash []byte
			require.NoError(t, f.db.QueryRow(`SELECT sha256 FROM files WHERE id=$1`, committed.FileID).Scan(&hash))
			require.Equal(t, hex.EncodeToString(expected[:]), hex.EncodeToString(hash))
			require.Equal(t, http.StatusNoContent, h.call(t, http.MethodDelete, filePath, token, nil, "").Status)
			require.ErrorContains(t, users.SetQuota(t.Context(), quotaTx, owner.Email, 0), "used bytes")
			status, _ = h.json(t, http.MethodPost, "/api/v1/trash/file/"+committed.FileID.String()+"/restore", token, map[string]any{})
			require.Equal(t, http.StatusNoContent, status)
			require.Equal(t, committed.FileID, readSessionView(t, h, http.MethodDelete, path, token, nil, http.StatusOK).FileID)
		})
	}
}

func readFileID(t *testing.T, fixture *recoveryFixture, id uuid.UUID) string {
	t.Helper()
	var file uuid.UUID
	require.NoError(t, fixture.db.QueryRow(`SELECT file_id FROM upload_operations WHERE id=$1`, id).Scan(&file))
	return file.String()
}

func TestUploadSessionDiskAdmissionAndCleanup(t *testing.T) {
	f := newRecoveryFixture(t)
	limits := resource.Defaults()
	limits.StagingBytes = 2 * testChunk
	var state atomic.Int32
	probe := func() (resource.Capacity, error) {
		switch state.Load() {
		case 1:
			return resource.Capacity{Bytes: 64 << 10}, nil
		case 2:
			return resource.Capacity{Bytes: 32 << 30, InodesKnown: true, Inodes: 1}, nil
		default:
			return f.blobs.Capacity()
		}
	}
	journal := f.repo.WithDiskLimits(limits, probe)
	h := newDBHarness(t, f.db, f.blobs, nil, false, sessionFixture(t, f.repo, f.blobs, limits, probe))
	owner, token := h.userToken(t, resource.UnlimitedQuota)
	for _, tt := range []struct {
		mode int32
		size int
		code string
	}{{0, 3 * testChunk, "resource_staging"}, {1, testChunk, "resource_disk"}, {2, testChunk, "resource_inodes"}} {
		state.Store(tt.mode)
		status, body := h.json(t, http.MethodPost, sessionAPI, token, map[string]any{"request_id": uuid.New(), "name": "rejected", "size": tt.size})
		require.Equal(t, http.StatusServiceUnavailable, status)
		require.Contains(t, string(body), tt.code)
	}
	state.Store(0)
	view := readSessionView(t, h, http.MethodPost, sessionAPI, token, map[string]any{"request_id": uuid.New(), "name": "active", "size": testChunk}, http.StatusCreated)
	path := sessionAPI + "/" + view.ID.String()
	session, err := journal.ReadSession(t.Context(), owner.ID, view.ID)
	require.NoError(t, err)
	unlock, err := f.blobs.LockUpload(session.ID, false)
	require.NoError(t, err)
	defer unlock()
	body := bytes.Repeat([]byte{'a'}, testChunk)
	expectSessionError(t, h.call(t, http.MethodPut, path+"/parts/0", token, bytes.NewReader(body), "application/octet-stream"), http.StatusConflict, "upload_busy")
	_, err = f.blobs.WriteUploadPart(t.Context(), session.Identity(), 0, testChunk, testChunk, bytes.NewReader(body))
	require.NoError(t, err)
	require.Equal(t, "aborted", readSessionView(t, h, http.MethodDelete, path, token, nil, http.StatusOK).State)
	w := f.worker(t, journal, f.blobs, recoveryPolicy())
	require.ErrorIs(t, w.RunOnce(t.Context()), storage.ErrUploadBusy)
	var reserved int64
	require.NoError(t, f.db.QueryRow(`SELECT disk_reserved_bytes FROM upload_operations WHERE id=$1`, view.ID).Scan(&reserved))
	require.EqualValues(t, testChunk, reserved)
	unlock()
	f.due(t, view.ID)
	require.NoError(t, w.RunOnce(t.Context()))
	report, err := journal.UploadJournalStats(t.Context(), time.Minute)
	require.NoError(t, err)
	require.Zero(t, report.DiskReservedBytes)
	_, _, _, err = f.blobs.OpenUploadStage(t.Context(), session.Identity(), false)
	require.ErrorIs(t, err, os.ErrNotExist)

	// A disposable fixture ages only the idle timestamp. The hard deadline
	// remains in the future, so this also exercises the indexed idle queue.
	expired := readSessionView(t, h, http.MethodPost, sessionAPI, token, map[string]any{"request_id": uuid.New(), "name": "expired", "size": 0}, http.StatusCreated)
	_, err = f.db.Exec(`ALTER TABLE upload_operations DISABLE TRIGGER upload_sessions_update_guard;
		UPDATE upload_operations SET idle_until=clock_timestamp()-interval '1 second' WHERE name='expired';
		ALTER TABLE upload_operations ENABLE TRIGGER upload_sessions_update_guard`)
	require.NoError(t, err)
	expiredPath := sessionAPI + "/" + expired.ID.String()
	require.Equal(t, "expired", readSessionView(t, h, http.MethodGet, expiredPath, token, nil, http.StatusOK).State)
	require.Equal(t, http.StatusGone, h.call(t, http.MethodPost, expiredPath+"/finalize", token, nil, "").Status)
	w = f.worker(t, journal, f.blobs, recoveryPolicy())
	require.NoError(t, w.RunOnce(t.Context()))
	require.Equal(t, "aborted", readSessionView(t, h, http.MethodGet, expiredPath, token, nil, http.StatusOK).State)
}

func dropCommitReply(t *testing.T, dsn string, at int32) (*sql.DB, *atomic.Bool) {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	var commits atomic.Int32
	var dropped atomic.Bool
	cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &commitReplyDropConn{Conn: conn, commits: &commits, dropped: &dropped, dropAt: at}, nil
	}
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db, &dropped
}

func TestUploadSessionFinalizeWireCommitEOF(t *testing.T) {
	f := newRecoveryFixture(t)
	limits := resource.Defaults()
	h := newDBHarness(t, f.db, f.blobs, nil, false, sessionFixture(t, f.repo, f.blobs, limits, f.blobs.Capacity))
	owner, token := h.userToken(t, resource.UnlimitedQuota)
	view := readSessionView(t, h, http.MethodPost, sessionAPI, token, map[string]any{"request_id": uuid.New(), "name": "wire.bin", "size": 3}, http.StatusCreated)
	path := sessionAPI + "/" + view.ID.String()
	require.Equal(t, http.StatusOK, h.call(t, http.MethodPut, path+"/parts/0", token, bytes.NewReader([]byte("end")), "application/octet-stream").Status)
	pending, err := f.repo.ReadSession(t.Context(), owner.ID, view.ID)
	require.NoError(t, err)
	// Model a crash after the canonical link was synced and staging unlinked.
	stage, published, _, err := f.blobs.OpenUploadStage(t.Context(), pending.Identity(), false)
	require.NoError(t, err)
	require.NoError(t, f.blobs.PublishUploadStage(t.Context(), pending.Identity(), stage, published))
	require.NoError(t, stage.Close())
	_, err = os.Stat(filepath.Join(f.root, "objects", pending.StorageKey))
	require.NoError(t, err)

	db, dropped := dropCommitReply(t, f.dsn, 3)
	wire := sessionFixture(t, files.NewUploadOperations(db), f.blobs, limits, f.blobs.Capacity)
	h = newDBHarness(t, f.db, f.blobs, nil, false, wire)
	readSessionView(t, h, http.MethodPost, path+"/finalize", token, nil, http.StatusAccepted)
	require.Eventually(t, dropped.Load, 5*time.Second, 10*time.Millisecond)
	wire.Close()
	status := readSessionView(t, h, http.MethodPost, path+"/finalize", token, nil, http.StatusOK)
	require.Equal(t, "committed", status.State)
	require.Equal(t, pending.FileID, status.FileID)
	var matches int
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM files WHERE upload_operation_id=$1`, view.ID).Scan(&matches))
	require.Equal(t, 1, matches)
}

func TestUploadSessionConcurrentQuotaAndTerminalRace(t *testing.T) {
	f := newRecoveryFixture(t)
	limits := resource.Defaults()
	service := sessionFixture(t, f.repo, f.blobs, limits, f.blobs.Capacity)
	h := newDBHarness(t, f.db, f.blobs, nil, false, service)
	owner, token := h.userToken(t, testChunk)
	type response struct {
		status int
		data   []byte
		err    error
	}
	send := func(method, path string, body []byte, gate <-chan struct{}, out chan<- response) {
		<-gate
		req, err := http.NewRequestWithContext(t.Context(), method, h.server.URL+path, bytes.NewReader(body))
		if err != nil {
			out <- response{err: err}
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		reply, err := h.server.Client().Do(req)
		if err != nil {
			out <- response{err: err}
			return
		}
		defer reply.Body.Close()
		data, err := io.ReadAll(reply.Body)
		out <- response{status: reply.StatusCode, data: data, err: err}
	}
	gate, results := make(chan struct{}), make(chan response, 2)
	for range 2 {
		intent, err := json.Marshal(map[string]any{"request_id": uuid.New(), "name": "same.bin", "size": testChunk})
		require.NoError(t, err)
		go send(http.MethodPost, sessionAPI, intent, gate, results)
	}
	close(gate)
	var id uuid.UUID
	var statuses []int
	for range 2 {
		reply := <-results
		require.NoError(t, reply.err)
		statuses = append(statuses, reply.status)
		if reply.status == http.StatusCreated {
			var view sessionView
			require.NoError(t, json.Unmarshal(reply.data, &view))
			id = view.ID
		}
	}
	require.ElementsMatch(t, []int{http.StatusCreated, http.StatusRequestEntityTooLarge}, statuses)
	require.NotEqual(t, uuid.Nil, id)
	path := sessionAPI + "/" + id.String()
	require.Equal(t, http.StatusOK, h.call(t, http.MethodPut, path+"/parts/0", token, bytes.NewReader(bytes.Repeat([]byte{7}, testChunk)), "application/octet-stream").Status)
	status, body := h.upload(t, token, "legacy.bin", []byte("quota is reserved"), "")
	require.Equal(t, http.StatusRequestEntityTooLarge, status, string(body))

	gate = make(chan struct{})
	go send(http.MethodPost, path+"/finalize", nil, gate, results)
	go send(http.MethodDelete, path, nil, gate, results)
	close(gate)
	statuses = statuses[:0]
	for range 2 {
		reply := <-results
		require.NoError(t, reply.err)
		statuses = append(statuses, reply.status)
		require.Contains(t, []int{http.StatusOK, http.StatusAccepted}, reply.status, string(reply.data))
	}
	require.Contains(t, statuses, http.StatusOK)
	observed := readSessionView(t, h, http.MethodGet, path, token, nil, http.StatusOK)
	require.Contains(t, []string{"aborted", "committed"}, observed.State)
	w := f.worker(t, f.repo, f.blobs, recoveryPolicy())
	if err := w.RunOnce(t.Context()); err != nil {
		// If cancellation won ahead of a filesystem syscall, the reconciler
		// must leave the live writer's reservation for a later pass.
		require.ErrorIs(t, err, storage.ErrUploadBusy)
	}
	service.Close()
	if observed.State == "aborted" {
		f.due(t, id)
		w = f.worker(t, f.repo, f.blobs, recoveryPolicy())
		require.NoError(t, w.RunOnce(t.Context()))
	}
	profile, err := h.users.Profile(t.Context(), owner.ID)
	require.NoError(t, err)
	require.Zero(t, profile.ReservedBytes)
	if observed.State == "aborted" {
		require.Zero(t, profile.UsedBytes)
	} else {
		require.EqualValues(t, testChunk, profile.UsedBytes)
		require.Equal(t, http.StatusOK, h.call(t, http.MethodGet, "/api/v1/files/"+observed.FileID.String()+"/content", token, nil, "").Status)
	}
}

func TestUploadNameDecision(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	owner, token := h.userToken(t, 12)
	_, other := h.userToken(t, 12)
	folder := h.createFolder(t, token, "Target", "").ID
	status, raw := h.upload(t, token, "Note.txt", []byte("first"), folder.String())
	require.Equal(t, 201, status)
	id := decodeJSON[fileJSON](t, raw).ID
	intent := map[string]any{"name": "note.txt", "size": 6, "request_id": uuid.New(), "check_name": true}
	// The root and another owner have independent namespaces.
	for _, access := range []string{token, other} {
		s := readSessionView(t, h, "POST", sessionAPI, access, intent, 201)
		versionCall(t, h, access, "DELETE", sessionAPI+"/"+s.ID.String(), nil, 200)
	}
	intent["request_id"] = uuid.New()
	intent["folder_id"] = folder
	post := func(want int) []byte { return versionCall(t, h, token, "POST", sessionAPI, intent, want) }
	var reply struct {
		Conflict files.UploadNameConflict `json:"conflict"`
	}
	require.NoError(t, json.Unmarshal(post(409), &reply))
	require.Equal(t, id, reply.Conflict.FileID)
	require.Equal(t, "note (1).txt", reply.Conflict.Suggestion)
	require.False(t, reply.Conflict.Ambiguous)
	var count int
	require.NoError(t, f.db.QueryRow("SELECT count(*) FROM upload_operations WHERE owner_id=$1 AND state='pending'", owner.ID).Scan(&count))
	require.Zero(t, count)

	intent["replace_file_id"], intent["expected_generation"] = id, reply.Conflict.Generation
	delete(intent, "folder_id")
	require.Contains(t, string(post(409)), "version_conflict")
	intent["folder_id"] = folder
	intent["size"] = 8
	require.Contains(t, string(post(413)), "quota_exceeded")
	intent["size"] = 6
	replaceContent(t, h, token, id, 1, "x")
	require.Contains(t, string(post(409)), "version_conflict")
	intent["expected_generation"] = 2
	s := decodeJSON[sessionView](t, post(201))
	require.Equal(t, s.ID, decodeJSON[sessionView](t, post(201)).ID)
	path := sessionAPI + "/" + s.ID.String()
	versionCall(t, h, token, "DELETE", path, nil, 200)
}
