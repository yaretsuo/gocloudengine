//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func versionCall(t *testing.T, h *harness, token, method, path string, data any, want int) []byte {
	t.Helper()
	status, raw := h.json(t, method, path, token, data)
	require.Equal(t, want, status, "%s %s: %s", method, path, raw)
	return raw
}
func versionHarness(t *testing.T, f *recoveryFixture) *harness {
	return newDBHarness(t, f.db, f.blobs, nil, false, sessionFixture(t, f.repo, f.blobs, resource.Defaults(), f.blobs.Capacity))
}
func prepareVersion(t *testing.T, h *harness, token string, id uuid.UUID, g int, data string) string {
	t.Helper()
	intent := map[string]any{"name": "new.txt", "size": len(data), "request_id": uuid.New(), "replace_file_id": id, "expected_generation": g}
	s := readSessionView(t, h, "POST", sessionAPI, token, intent, 201)
	require.Equal(t, s.ID, readSessionView(t, h, "POST", sessionAPI, token, intent, 201).ID)
	intent["expected_generation"] = g + 1
	versionCall(t, h, token, "POST", sessionAPI, intent, 409)
	path := sessionAPI + "/" + s.ID.String()
	if data != "" {
		resp := h.call(t, "PUT", path+"/parts/0", token, bytes.NewBufferString(data), "application/octet-stream")
		require.Equal(t, 200, resp.Status, string(resp.Body))
	}
	return path
}
func versionResult(t *testing.T, h *harness, token, path string) sessionView {
	t.Helper()
	var result sessionView
	require.Eventually(t, func() bool {
		result = readSessionView(t, h, "GET", path, token, nil, 200)
		return result.State == "committed" || result.State == "aborted"
	}, 4*time.Second, 20*time.Millisecond)
	return result
}
func replaceContent(t *testing.T, h *harness, token string, id uuid.UUID, g int, data string) {
	t.Helper()
	path := prepareVersion(t, h, token, id, g, data)
	versionCall(t, h, token, "POST", path+"/finalize", nil, 202)
	require.Equal(t, id, versionResult(t, h, token, path).FileID)
}
func TestVersionLifecycle(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	owner, token := h.userToken(t, 12)
	_, other := h.userToken(t, 100)
	status, body := h.upload(t, token, "original.txt", []byte("first"), "")
	require.Equal(t, 201, status, string(body))
	id := decodeJSON[fileJSON](t, body).ID
	path := "/api/v1/files/" + id.String()
	history := path + "/versions"
	old := history + "/" + id.String()
	call := func(method, url string, in any, want int) []byte {
		return versionCall(t, h, token, method, url, in, want)
	}
	link := func() string {
		return "/s/" + decodeJSON[map[string]any](t, call("POST", path+"/shares", nil, 201))["token"].(string)
	}
	public := link()
	ticket := rc32MintTicket(t, h, path, token)
	replaceContent(t, h, token, id, 1, "second")
	require.Equal(t, 404, h.call(t, "GET", public, "", nil, "").Status)
	require.Equal(t, 404, h.call(t, "GET", ticket, "", nil, "").Status)
	require.Equal(t, "first", string(call("GET", old+"/content", nil, 200)))
	require.Equal(t, "second", string(call("GET", path+"/content", nil, 200)))
	list := decodeJSON[[]files.Version](t, call("GET", history, nil, 200))
	require.Len(t, list, 2)
	require.Equal(t, "original.txt", list[0].Name)
	require.EqualValues(t, 2, list[0].Generation)
	action := map[string]any{"request_id": uuid.New(), "expected_generation": 2}
	for _, op := range [][2]string{{"GET", history}, {"GET", old + "/content"}, {"POST", old + "/restore"}, {"DELETE", old}, {"POST", old + "/download-ticket"}} {
		versionCall(t, h, other, op[0], op[1], action, 404)
	}
	intent := map[string]any{"name": "test", "request_id": uuid.New(), "size": 2, "replace_file_id": id, "expected_generation": 2}
	versionCall(t, h, other, "POST", sessionAPI, intent, 404)
	call("POST", sessionAPI, intent, 413)
	usage := func(want int64) {
		_, used, err := files.NewPostgresRepository(f.db).QuotaUsage(t.Context(), owner.ID)
		require.NoError(t, err)
		require.Equal(t, want, used)
	}
	usage(11)
	require.Error(t, users.SetQuota(t.Context(), database.NewTransactor(f.db), owner.Email, 10))
	current := history + "/" + list[0].VersionID.String()
	call("DELETE", current, action, 409)
	call("POST", history+"/"+uuid.NewString()+"/restore", action, 404)
	public = link()
	for range 2 {
		call("POST", old+"/restore", action, 204)
	}
	require.Equal(t, 404, h.call(t, "GET", public, "", nil, "").Status)
	call("DELETE", current, action, 409)
	require.Equal(t, "first", string(call("GET", path+"/content", nil, 200)))
	usage(11)
	require.EqualValues(t, 3, decodeJSON[[]files.Version](t, call("GET", history, nil, 200))[0].Generation)
	intent["expected_generation"] = 1
	call("POST", sessionAPI, intent, 409)
	key := ""
	require.NoError(t, f.db.QueryRow("SELECT storage_key FROM file_versions WHERE id=$1", list[0].VersionID).Scan(&key))
	action["request_id"] = uuid.New()
	action["expected_generation"] = 3
	for range 2 {
		call("DELETE", current, action, 204)
	}
	call("GET", current+"/content", nil, 404)
	usage(11)
	fault := &b6FaultDelete{Local: f.blobs, fails: map[string]bool{key: true}, afterUnlink: true}
	_, err := b6Janitor(f, fault).RunOnce(t.Context())
	require.Error(t, err)
	usage(11)
	_, err = f.db.Exec("UPDATE file_versions SET cleanup_next_at=now() WHERE purge_started")
	require.NoError(t, err)
	_, err = b6Janitor(f, f.blobs).RunOnce(t.Context())
	require.NoError(t, err)
	usage(5)
}
func TestVersionCASAndTrash(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	user, token := h.userToken(t, 100)
	status, body := h.upload(t, token, "f.txt", []byte("original"), "")
	require.Equal(t, 201, status)
	id := decodeJSON[fileJSON](t, body).ID
	path := "/api/v1/files/" + id.String()
	a, b := prepareVersion(t, h, token, id, 1, "one"), prepareVersion(t, h, token, id, 1, "two")
	start := make(chan struct{})
	done := make(chan int, 2)
	for _, p := range []string{a, b} {
		go func() { <-start; done <- h.call(t, "POST", p+"/finalize", token, nil, "").Status }()
	}
	close(start)
	for range 2 {
		require.Equal(t, 202, <-done)
	}
	require.ElementsMatch(t, []string{"aborted", "committed"}, []string{versionResult(t, h, token, a).State, versionResult(t, h, token, b).State})
	var count int
	require.NoError(t, f.db.QueryRow("SELECT count(*) FROM file_versions WHERE file_id=$1", id).Scan(&count))
	require.Equal(t, 2, count)
	pending := prepareVersion(t, h, token, id, 2, "")
	versionCall(t, h, token, "DELETE", path, nil, 204)
	require.Equal(t, "aborted", versionResult(t, h, token, pending).State)
	versionCall(t, h, token, "GET", path+"/versions", nil, 404)
	_, used, err := files.NewPostgresRepository(f.db).QuotaUsage(t.Context(), user.ID)
	require.NoError(t, err)
	require.EqualValues(t, 11, used)
	_, err = f.db.Exec("UPDATE files SET purge_started=true WHERE id=$1", id)
	require.NoError(t, err)
	_, err = b6Janitor(f, f.blobs).RunOnce(t.Context())
	require.NoError(t, err)
	_, used, err = files.NewPostgresRepository(f.db).QuotaUsage(t.Context(), user.ID)
	require.NoError(t, err)
	require.Zero(t, used)
}
func TestVersionRetentionAndFsck(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	_, token := h.userToken(t, 100)
	status, body := h.upload(t, token, "f.txt", []byte("original"), "")
	require.Equal(t, 201, status)
	id := decodeJSON[fileJSON](t, body).ID
	replaceContent(t, h, token, id, 1, "")
	var key string
	require.NoError(t, f.db.QueryRow("SELECT storage_key FROM file_versions WHERE id=$1", id).Scan(&key))
	require.NoError(t, f.blobs.Delete(t.Context(), key))
	report, err := maintenance.NewInspector(maintenance.NewPostgresStore(f.db), f.blobs, h.log).Run(t.Context(), maintenance.FsckOptions{})
	require.NoError(t, err)
	require.EqualValues(t, 1, report.MissingCount)
	_, err = f.db.Exec("UPDATE file_versions SET archived_at=now()-interval '31 days',cleanup_next_at=now() WHERE id=$1", id)
	require.NoError(t, err)
	versionCall(t, h, token, "GET", "/api/v1/files/"+id.String()+"/versions/"+id.String()+"/content", nil, 404)
	_, err = b6Janitor(f, f.blobs).RunOnce(t.Context())
	require.NoError(t, err)
	var count int
	require.NoError(t, f.db.QueryRow("SELECT count(*) FROM file_versions WHERE file_id=$1", id).Scan(&count))
	require.Equal(t, 1, count)
}
func TestVersionWireCommitEOF(t *testing.T) {
	f := newRecoveryFixture(t)
	limits := resource.Defaults()
	h := newDBHarness(t, f.db, f.blobs, nil, false, sessionFixture(t, f.repo, f.blobs, limits, f.blobs.Capacity))
	owner, token := h.userToken(t, resource.UnlimitedQuota)
	code, body := h.upload(t, token, "original.txt", []byte("original"), "")
	require.Equal(t, 201, code)
	id := decodeJSON[fileJSON](t, body).ID
	view := readSessionView(t, h, http.MethodPost, sessionAPI, token, map[string]any{"request_id": uuid.New(), "replace_file_id": id, "expected_generation": 1, "name": "wire.bin", "size": 3}, http.StatusCreated)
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
	require.Equal(t, id, status.FileID)
	require.Equal(t, "original", string(versionCall(t, h, token, "GET", "/api/v1/files/"+id.String()+"/versions/"+id.String()+"/content", nil, 200)))
	var matches int
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM files WHERE upload_operation_id=$1`, view.ID).Scan(&matches))
	require.Equal(t, 1, matches)
}

func TestVersionAccountPurge(t *testing.T) {
	f := newRC34Fixture(t)
	_, ae := f.account(t, users.RoleAdmin, b4Secret)
	aa, actor := f.login(t, ae, b4Secret)
	owner, email := f.account(t, users.RoleUser, "")
	token, _ := f.login(t, email, "")
	journal := files.NewUploadOperations(f.h.db)
	h := newDBHarness(t, f.h.db, f.h.store, nil, false, sessionFixture(t, journal, f.h.store, resource.Defaults(), f.h.store.Capacity))
	file := batchFile(t, h, token, "file.txt", "original", "")
	replaceContent(t, h, token, file.ID, 1, "edit")
	prepareVersion(t, h, token, file.ID, 2, "pending")
	admitDeletion(t, f, aa, actor, owner)
	drainDeletion(t, f, owner)
	var gone bool
	require.NoError(t, f.admin.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM file_versions WHERE owner_id=$1)
 AND (SELECT count(*) FROM upload_operations WHERE owner_id=$1 AND account_cleanup_confirmed)=3`, owner).Scan(&gone))
	require.True(t, gone)
}

func TestVersionSchema20(t *testing.T) {
	db, owner := legacyMigrationFixture(t, 20)
	_, err := db.Exec(`INSERT INTO files(owner_id,name,storage_key,size,mime,sha256,deleted_at)
 VALUES($1,'trash',gen_random_uuid()::text,42,'text/plain',decode(repeat('cd',32),'hex'),now())`, owner)
	require.NoError(t, err)
	legacy, err := maintenance.NewInspectionStore(t.Context(), db)
	require.NoError(t, err)
	end, err := legacy.FileScanEnd(t.Context())
	require.NoError(t, err)
	page, err := legacy.FilesPage(t.Context(), nil, *end, 10)
	require.NoError(t, err)
	require.Len(t, page, 2)
	for range 2 {
		require.NoError(t, database.Up(t.Context(), db))
	}
	after, err := maintenance.NewPostgresStore(db).FilesPage(t.Context(), nil, *end, 10)
	require.NoError(t, err)
	require.Equal(t, page, after)
	_, err = db.Exec("UPDATE files SET size=0 WHERE size=42")
	require.Error(t, err)
	_, err = db.Exec("UPDATE file_versions SET size=2")
	require.Error(t, err)
	_, err = db.Exec("DELETE FROM file_versions")
	require.Error(t, err)
}

func TestVersionAccountLimit(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	user, token := h.userToken(t, resource.UnlimitedQuota)
	target := batchFile(t, h, token, "target", "", "")
	_, err := f.db.Exec(`INSERT INTO files(owner_id,name,storage_key,size,mime,sha256)
 SELECT $1,'item-'||i,gen_random_uuid()::text,0,'text/plain',decode(repeat('00',32),'hex') FROM generate_series(1,30000)i`, user.ID)
	require.NoError(t, err)
	_, err = f.db.Exec(`INSERT INTO file_versions(id,owner_id,file_id,storage_key,size,mime,sha256,archived_at,cleanup_next_at)
 SELECT gen_random_uuid(),owner_id,id,gen_random_uuid()::text,0,mime,sha256,now(),now()+interval '30 days'
 FROM files WHERE owner_id=$1 AND name<>'target' LIMIT 10000`, user.ID)
	require.NoError(t, err)
	_, err = f.db.Exec("ANALYZE file_versions")
	require.NoError(t, err)
	for _, q := range []string{"SELECT sum(size) FROM file_versions WHERE owner_id=$1", "SELECT count(*) FROM file_versions WHERE owner_id=$1 AND archived_at IS NOT NULL"} {
		rows, err := f.db.Query("EXPLAIN (ANALYZE, BUFFERS) "+q, user.ID)
		require.NoError(t, err)
		for rows.Next() {
			var line string
			require.NoError(t, rows.Scan(&line))
			t.Log(line)
		}
		require.NoError(t, rows.Err())
		rows.Close()
	}
	var bytes int64
	require.NoError(t, f.db.QueryRow("SELECT pg_total_relation_size('file_versions')").Scan(&bytes))
	t.Logf("30001 current + 10000 historical rows, table + indexes %d bytes", bytes)
	raw := versionCall(t, h, token, "POST", sessionAPI, map[string]any{"name": "new", "size": 0, "request_id": uuid.New(), "replace_file_id": target.ID, "expected_generation": 1}, 503)
	require.Contains(t, string(raw), "resource_versions")
}

func TestVersionGrantsAndRetentionFence(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	user, token := h.userToken(t, 4096)
	file := batchFile(t, h, token, "sample.mp3", "ID3example", "")
	require.Equal(t, "audio/mpeg", file.MIME)
	path := "/api/v1/files/" + file.ID.String()
	old := path + "/versions/" + file.ID.String()
	request := func(method, url string, cookie *http.Cookie, code int) *http.Response {
		req, err := http.NewRequestWithContext(t.Context(), method, h.server.URL+url, nil)
		require.NoError(t, err)
		if method == "POST" {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-Content-SHA256", file.SHA256)
		} else {
			req.Header.Set("Range", "bytes=0-2")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := h.server.Client().Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { resp.Body.Close() })
		require.Equal(t, code, resp.StatusCode)
		return resp
	}
	grant := func(path string) (string, *http.Cookie) {
		resp := request("POST", path+"/media", nil, 200)
		var data struct{ ID string }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&data))
		return "/api/v1/media/" + data.ID, resp.Cookies()[0]
	}
	url, cookie := grant(path)
	request("GET", url, cookie, 206)
	replaceContent(t, h, token, file.ID, 1, "new")
	request("GET", url, cookie, 404)
	url, cookie = grant(old)
	res := request("GET", url, cookie, 206)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, "ID3", string(body))
	ticket := rc32MintTicket(t, h, old, token)
	versionCall(t, h, token, "POST", old+"/restore", map[string]any{"expected_generation": 2, "request_id": uuid.New()}, 204)
	request("GET", url, cookie, 404)
	request("GET", ticket, nil, 404)
	// Ten historical slots. Promote another object, fence the oldest,
	// and exercise a failed directory sync and a subsequent restart.
	for i := 0; i < 9; i++ {
		key := storage.NewKey()
		_, err = f.blobs.Put(t.Context(), key, bytes.NewReader(nil))
		require.NoError(t, err)
		_, err = f.db.Exec(`INSERT INTO file_versions(id,owner_id,file_id,storage_key,size,mime,sha256,archived_at,cleanup_next_at)
 VALUES(gen_random_uuid(),$1,$2,$3,0,'text/plain',decode(repeat('00',32),'hex'),now()-interval '1 day',now()+interval '29 days')`, user.ID, file.ID, key)
		require.NoError(t, err)
	}
	replaceContent(t, h, token, file.ID, 3, "third")
	var vid uuid.UUID
	var key string
	require.NoError(t, f.db.QueryRow("SELECT id,storage_key FROM file_versions WHERE purge_started").Scan(&vid, &key))
	require.Len(t, decodeJSON[[]files.Version](t, versionCall(t, h, token, "GET", path+"/versions", nil, 200)), 11)
	versionCall(t, h, token, "POST", path+"/versions/"+vid.String()+"/restore", map[string]any{"request_id": uuid.New(), "expected_generation": 4}, 404)
	_, err = b6Janitor(f, &b6FaultDelete{Local: f.blobs, fails: map[string]bool{key: true}, afterUnlink: true}).RunOnce(t.Context())
	require.Error(t, err)
	_, err = f.db.Exec("UPDATE file_versions SET cleanup_next_at=now() WHERE purge_started")
	require.NoError(t, err)
	stats, err := b6Janitor(f, f.blobs).RunOnce(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, stats.Versions)
	// File purge must include every retained object.
	versionCall(t, h, token, "DELETE", path, nil, 204)
	_, err = f.db.Exec("UPDATE files SET purge_started=true WHERE id=$1", file.ID)
	require.NoError(t, err)
	_, err = b6Janitor(f, f.blobs).RunOnce(t.Context())
	require.NoError(t, err)
	report, err := maintenance.NewInspector(maintenance.NewPostgresStore(f.db), f.blobs, h.log).Run(t.Context(), maintenance.FsckOptions{})
	require.NoError(t, err)
	require.Zero(t, report.Problems())
}

func TestVersionLegacyInspector(t *testing.T) {
	db, _ := legacyMigrationFixture(t, 20)
	for _, v := range []int{20, 21} {
		if v == 21 {
			require.NoError(t, database.Up(t.Context(), db))
		}
		s, err := maintenance.NewInspectionStore(t.Context(), db)
		require.NoError(t, err)
		end, err := s.FileScanEnd(t.Context())
		require.NoError(t, err)
		page, err := s.FilesPage(t.Context(), nil, *end, 10)
		require.NoError(t, err)
		require.Len(t, page, 1)
		rec, found, err := s.CurrentFile(t.Context(), *end)
		require.NoError(t, err)
		require.True(t, found)
		refs, err := s.Referenced(t.Context(), []string{rec.StorageKey})
		require.NoError(t, err)
		require.True(t, refs[rec.StorageKey])
	}
}

func TestVersionPagingAndSnapshot(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	user, token := h.userToken(t, 4096)
	_, other := h.userToken(t, 4096)
	file := batchFile(t, h, token, "notes.txt", "initial", "")
	base := "/api/v1/files/" + file.ID.String()
	path := base + "/versions"
	for i := 1; i <= 3; i++ {
		replaceContent(t, h, token, file.ID, i, "edit")
	}
	var timestamp time.Time
	require.NoError(t, f.db.QueryRow("SELECT modified_at FROM files WHERE id=$1", file.ID).Scan(&timestamp))
	require.True(t, timestamp.After(file.CreatedAt))
	_, err := f.db.Exec("UPDATE file_versions SET archived_at=now() WHERE archived_at IS NOT NULL AND file_id=$1", file.ID)
	require.NoError(t, err)
	list := func(query string) []files.Version {
		return decodeJSON[[]files.Version](t, versionCall(t, h, token, "GET", path+query, nil, 200))
	}
	all := list("")
	require.Len(t, all, 4)
	first := list("?limit=2")
	require.Len(t, first, 2)
	next := "?limit=2&after=" + first[1].VersionID.String()
	require.Equal(t, all, append(first, list(next)...))
	versionCall(t, h, token, "GET", path+"?limit=12", nil, 400)
	versionCall(t, h, token, "GET", path+"?after=bad", nil, 400)
	versionCall(t, h, other, "GET", path, nil, 404)
	ticket := rc32MintTicket(t, h, path+"/"+file.ID.String(), token)
	_, err = f.db.Exec("UPDATE files SET deleted_at=now() WHERE id=$1", file.ID)
	require.NoError(t, err)
	versionCall(t, h, token, "GET", path+"/"+file.ID.String()+"/content", nil, 404)
	require.Equal(t, 404, h.call(t, "GET", ticket, "", nil, "").Status)
	_, err = f.db.Exec("UPDATE files SET deleted_at=NULL WHERE id=$1", file.ID)
	require.NoError(t, err)
	require.Equal(t, all, list(""))
	repo := files.NewPostgresRepository(f.db)
	results, err := files.NewService(repo, nil, nil, 0, nil).Search(t.Context(), user.ID, "notes", 10, "")
	require.NoError(t, err)
	require.Len(t, results.Items, 1)
	require.Equal(t, timestamp, results.Items[0].ModifiedAt)
}

// A single wake must drain more than one batch even with a long periodic
// interval. The current content must remain readable after every pass.
func TestVersionJanitorContinues(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	user, token := h.userToken(t, 4096)
	file := batchFile(t, h, token, "keep.txt", "keep", "")
	worker := b6Janitor(f, f.blobs)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	go func() { defer close(done); worker.Run(ctx, time.Hour) }()
	defer func() { cancel(); <-done }()
	require.Eventually(t, func() bool { _, success, _ := worker.Diagnostics(); return success != 0 }, 3*time.Second, 20*time.Millisecond)
	var keys []string
	for range 33 {
		key := storage.NewKey()
		_, err := f.blobs.Put(ctx, key, bytes.NewBufferString("old"))
		require.NoError(t, err)
		keys = append(keys, key)
	}
	_, err := f.db.Exec(`INSERT INTO file_versions(id,owner_id,file_id,storage_key,size,mime,sha256,archived_at,cleanup_next_at,purge_started)
 SELECT gen_random_uuid(),$1,$2,k,3,'text/plain',decode(repeat('00',32),'hex'),now(),now(),true FROM unnest($3::text[]) k`, user.ID, file.ID, keys)
	require.NoError(t, err)
	worker.Wake()
	require.Eventually(t, func() bool {
		var n int
		return f.db.QueryRow("SELECT count(*) FROM file_versions WHERE owner_id=$1", user.ID).Scan(&n) == nil && n == 1
	}, 10*time.Second, 100*time.Millisecond)
	for _, key := range keys {
		_, err := f.blobs.Stat(ctx, key)
		require.ErrorIs(t, err, storage.ErrNotFound)
	}
	require.Equal(t, "keep", string(versionCall(t, h, token, "GET", "/api/v1/files/"+file.ID.String()+"/content", nil, 200)))
}

func TestVersionRestoreDeleteRace(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	_, token := h.userToken(t, 4096)
	file := batchFile(t, h, token, "file.txt", "before", "")
	replaceContent(t, h, token, file.ID, 1, "after")
	path := "/api/v1/files/" + file.ID.String()
	old := path + "/versions/" + file.ID.String()
	start := make(chan struct{})
	results := make(chan int, 2)
	for _, op := range [][2]string{{"DELETE", old}, {"POST", old + "/restore"}} {
		go func() {
			<-start
			code, _ := h.json(t, op[0], op[1], token, map[string]any{"request_id": uuid.New(), "expected_generation": 2})
			results <- code
		}()
	}
	close(start)
	codes := []int{<-results, <-results}
	require.Contains(t, codes, 204)
	require.True(t, slices.Contains(codes, 409) || slices.Contains(codes, 404))
	_, err := b6Janitor(f, f.blobs).RunOnce(t.Context())
	require.NoError(t, err)
	got := versionCall(t, h, token, "GET", path+"/content", nil, 200)
	if slices.Contains(codes, 409) {
		require.Equal(t, "before", string(got))
	} else {
		require.Equal(t, "after", string(got))
	}
}
