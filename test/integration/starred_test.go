//go:build integration

package integration

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

func TestStarredMigration(t *testing.T) {
	db, owner := legacyMigrationFixture(t, 17)
	_, err := db.Exec("INSERT INTO folders(owner_id,name) VALUES($1,'before')", owner)
	require.NoError(t, err)
	require.Error(t, upload.CheckReady(t.Context(), db))
	// Seed the historical schema directly: the current upload repository requires schema 23.
	op := uuid.New()
	_, err = db.Exec(`INSERT INTO upload_operations(id,owner_id,file_id,storage_key,name,created_at,updated_at,expires_at)
		VALUES($1,$2,$3,$4,'recover.txt',now(),now(),now()+interval '1 hour')`, op, owner, uuid.New(), storage.NewKey())
	require.NoError(t, err)
	journal := func() string {
		var row string
		require.NoError(t, db.QueryRow("SELECT (to_jsonb(o)-'account_cleanup_confirmed'-'expected_generation'-'replace_file_id'-'api_key_id')::text FROM upload_operations o WHERE id=$1", op).Scan(&row))
		return row
	}
	before := journal()
	for range 2 {
		require.NoError(t, database.Up(t.Context(), db))
		require.NoError(t, upload.CheckReady(t.Context(), db))
	}
	require.Equal(t, before, journal())
	var ok bool
	require.NoError(t, db.QueryRow(`SELECT api_key_id IS NULL AND NOT account_cleanup_confirmed FROM upload_operations WHERE id=$1`, op).Scan(&ok))
	require.True(t, ok)
	require.NoError(t, db.QueryRow(`SELECT
 (SELECT count(*) FROM files WHERE owner_id=$1 AND name='legacy' AND starred_at IS NULL)=1 AND
 (SELECT count(*) FROM folders WHERE owner_id=$1 AND name='before' AND starred_at IS NULL)=1 AND
 (SELECT quota_bytes FROM users WHERE id=$1)=4096 AND
 (SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND indexname IN ('files_starred_idx','folders_starred_idx'))=2`, owner).Scan(&ok))
	require.True(t, ok)
	broken, _ := legacyMigrationFixture(t, 17)
	_, err = broken.Exec("CREATE INDEX folders_starred_idx ON folders(id)")
	require.NoError(t, err)
	require.Error(t, database.Up(t.Context(), broken))
	v, dirty, err := database.Version(t.Context(), broken)
	require.NoError(t, err)
	require.Equal(t, uint(18), v)
	require.True(t, dirty)
	require.NoError(t, broken.QueryRow(`SELECT NOT EXISTS(SELECT FROM information_schema.columns WHERE table_schema=current_schema() AND column_name='starred_at')`).Scan(&ok))
	require.True(t, ok)
	require.ErrorAs(t, database.Up(t.Context(), broken), new(database.DirtyMigrationError))
}

const stars = "/api/v1/starred"

type starPage struct {
	Items  []files.StarredItem `json:"items"`
	Cursor string              `json:"next_cursor"`
}

func TestStarredAPI(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newDBHarness(t, f.db, f.blobs, nil, false)
	user := h.createUser(t, 4096)
	pair := h.login(t, user.Email)
	token := pair.AccessToken
	_, other := h.userToken(t, 4096)
	call := func(method, path, bearer string, body any, want int) []byte {
		t.Helper()
		code, data := h.json(t, method, path, bearer, body)
		require.Equal(t, want, code, string(data))
		return data
	}
	patch := func(on bool, want int, items ...files.StarTarget) {
		t.Helper()
		call("PATCH", stars, token, map[string]any{"items": items, "starred": on}, want)
	}
	list := func() []files.StarredItem { return decodeJSON[starPage](t, call("GET", stars, token, nil, 200)).Items }
	folder := files.StarTarget{Kind: "folder", ID: h.createFolder(t, token, "tree", "").ID}
	child := files.StarTarget{Kind: "folder", ID: h.createFolder(t, token, "nested", folder.ID.String()).ID}
	dest := h.createFolder(t, token, "dest", "")
	foreign := files.StarTarget{Kind: "folder", ID: h.createFolder(t, other, "private", "").ID}
	status, data := h.upload(t, token, "inside.txt", []byte("body"), child.ID.String())
	require.Equal(t, 201, status, string(data))
	file := files.StarTarget{Kind: "file", ID: decodeJSON[fileJSON](t, data).ID}
	call("POST", "/api/v1/files/"+file.ID.String()+"/shares", token, map[string]int{"expires_in_seconds": 3600}, 201)
	links := call("GET", "/api/v1/shares", token, nil, 200)
	attributes := func() string {
		var value string
		require.NoError(t, f.db.QueryRow(`SELECT jsonb_build_array(to_jsonb(f)-'starred_at',
			to_jsonb(o),u.quota_bytes)::text FROM files f JOIN users u ON u.id=f.owner_id
			JOIN upload_operations o ON o.id=f.upload_operation_id WHERE f.id=$1`, file.ID).Scan(&value))
		return value
	}
	original := attributes()
	for _, method := range []string{"GET", "PATCH"} {
		call(method, stars, "", nil, 401)
	}
	call("GET", stars+"?limit=101", token, nil, 400)
	call("GET", stars+"?cursor=bogus", token, nil, 400)
	call("PATCH", stars, token, map[string]any{"items": []files.StarTarget{file}}, 400)
	patch(true, 400)
	patch(true, 400, folder, folder)
	patch(true, 400, files.StarTarget{Kind: "other", ID: file.ID})
	patch(true, 400, make([]files.StarTarget, 101)...)
	patch(true, 404, file, foreign)
	patch(true, 404, folder, files.StarTarget{Kind: "file", ID: uuid.New()})
	require.Empty(t, list())
	for _, target := range []files.StarTarget{folder, file} {
		patch(true, 204, target)
		before := list()
		require.Len(t, before, 1)
		require.Equal(t, target, before[0].StarTarget)
		patch(true, 204, target)
		require.Equal(t, before, list())
		patch(false, 204, target)
		patch(false, 204, target)
		require.Empty(t, list())
	}
	patch(true, 204, file, folder)
	patch(false, 404, file, foreign)
	require.Equal(t, original, attributes())
	require.JSONEq(t, string(links), string(call("GET", "/api/v1/shares", token, nil, 200)))
	require.Equal(t, "body", string(call("GET", "/api/v1/files/"+file.ID.String()+"/content", token, nil, 200)))
	require.Len(t, list(), 2)
	require.Empty(t, decodeJSON[starPage](t, call("GET", stars, other, nil, 200)).Items)
	first := decodeJSON[starPage](t, call("GET", stars+"?limit=1", token, nil, 200))
	require.Len(t, first.Items, 1)
	require.NotEmpty(t, first.Cursor)
	call("GET", stars+"?cursor="+first.Cursor, other, nil, 400)
	second := decodeJSON[starPage](t, call("GET", stars+"?limit=1&cursor="+first.Cursor, token, nil, 200))
	require.Empty(t, second.Cursor)
	require.Equal(t, list(), append(first.Items, second.Items...))
	before := list()
	call("POST", "/api/v1/auth/logout", "", map[string]string{"refresh_token": pair.RefreshToken}, 204)
	token = h.login(t, user.Email).AccessToken
	require.Equal(t, before, list())
	for _, path := range []string{"/api/v1/files?folder_id=" + child.ID.String(), "/api/v1/folders", "/api/v1/search?q=inside"} {
		require.Contains(t, string(call("GET", path, token, nil, 200)), `"starred":true`)
	}
	folderPath := "/api/v1/folders/" + folder.ID.String()
	call("PATCH", folderPath, token, map[string]any{"name": "renamed", "parent_id": dest.ID}, 200)
	call("PATCH", "/api/v1/files/"+file.ID.String(), token, map[string]any{"name": "new.txt", "folder_id": folder.ID}, 200)
	after := list()
	require.Len(t, after, 2)
	for i, item := range after {
		require.Equal(t, before[i].StarredAt, item.StarredAt)
		require.Equal(t, before[i].CreatedAt, item.CreatedAt)
	}
	call("DELETE", folderPath, token, nil, 204)
	require.Empty(t, list())
	patch(false, 404, file)
	call("POST", "/api/v1/trash/folder/"+folder.ID.String()+"/restore", token, nil, 204)
	require.Len(t, list(), 2)
	call("DELETE", folderPath, token, nil, 204)
	call("POST", "/api/v1/trash/purge", token, map[string]any{"items": []files.StarTarget{folder}}, 202)
	_, err := maintenance.New(maintenance.NewPostgresStore(f.db), database.NewTransactor(f.db), f.blobs, nil, 7*24*time.Hour, nil).RunOnce(t.Context())
	require.NoError(t, err)
	require.Zero(t, h.fileCount(t, user.ID))
	patch(true, 404, folder)
	var n int
	require.NoError(t, f.db.QueryRow("SELECT count(*) FROM folders WHERE id=$1", folder.ID).Scan(&n))
	require.Zero(t, n)
}

func TestStarredConcurrentAndUnknownCommit(t *testing.T) {
	f := newRecoveryFixture(t)
	tx := database.NewTransactor(f.db)
	repo := files.NewPostgresRepository(f.db)
	svc := files.NewService(repo, tx, f.blobs, 0, nil)
	ctx := t.Context()
	a, err := svc.CreateFolder(ctx, f.owner, "A", nil)
	require.NoError(t, err)
	b, err := svc.CreateFolder(ctx, f.owner, "B", nil)
	require.NoError(t, err)
	targets := []files.StarTarget{{Kind: "folder", ID: a.ID}, {Kind: "folder", ID: b.ID}}
	wire, dropped := dropCommitReply(t, f.dsn, 1)
	err = files.NewService(repo, database.NewTransactor(wire), f.blobs, 0, nil).SetStarred(ctx, f.owner, targets, true)
	require.True(t, dropped.Load())
	var app *apperr.Error
	require.ErrorAs(t, err, &app)
	require.Equal(t, "starred_outcome_unknown", app.Code)
	page, err := svc.Starred(ctx, f.owner, 10, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	done := make(chan error, 3)
	for _, on := range []bool{false, true} {
		go func() { done <- svc.SetStarred(ctx, f.owner, targets, on) }()
	}
	go func() {
		_, e := svc.UpdateFolder(ctx, f.owner, a.ID, files.FolderUpdate{MoveParent: true, ParentID: &b.ID})
		done <- e
	}()
	for range 3 {
		require.NoError(t, beta5Await(t, done))
	}
	page, err = svc.Starred(ctx, f.owner, 10, "")
	require.NoError(t, err)
	require.NotEqual(t, 1, len(page.Items))
	go func() { done <- svc.SetStarred(ctx, f.owner, targets, true) }()
	require.NoError(t, svc.DeleteFolder(ctx, f.owner, b.ID))
	err = beta5Await(t, done)
	require.True(t, err == nil || apperr.IsNotFound(err))
	page, err = svc.Starred(ctx, f.owner, 10, "")
	require.NoError(t, err)
	require.Empty(t, page.Items)
}

func TestNewFileZeroByte(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newDBHarness(t, f.db, f.blobs, nil, false, sessionFixture(t, f.repo, f.blobs, resource.Defaults(), f.blobs.Capacity))
	owner, token := h.userToken(t, 1)
	_, other := h.userToken(t, 1)
	foreign := h.createFolder(t, other, "foreign", "")
	folder := h.createFolder(t, token, "mine", "")
	for _, bad := range []struct {
		name   string
		parent uuid.UUID
		status int
	}{{"../bad", folder.ID, 400}, {"x", foreign.ID, 404}} {
		status, _ := h.json(t, "POST", sessionAPI, token, map[string]any{"request_id": uuid.New(), "name": bad.name, "size": 0, "folder_id": bad.parent})
		require.Equal(t, bad.status, status)
	}
	for _, name := range []string{"empty.txt", "empty (1).txt"} {
		intent := map[string]any{"request_id": uuid.New(), "name": "empty.txt", "size": 0, "folder_id": folder.ID}
		view := readSessionView(t, h, "POST", sessionAPI, token, intent, 201)
		require.Equal(t, view.ID, readSessionView(t, h, "POST", sessionAPI, token, intent, 201).ID)
		path := sessionAPI + "/" + view.ID.String()
		readSessionView(t, h, "POST", path+"/finalize", token, nil, 202)
		require.Eventually(t, func() bool {
			s, err := f.repo.ReadSession(t.Context(), owner.ID, view.ID)
			return err == nil && s.State == files.UploadCommitted
		}, 5*time.Second, 10*time.Millisecond)
		final := readSessionView(t, h, "POST", path+"/finalize", token, nil, 200)
		require.Equal(t, "committed", final.State)
		code, data := h.json(t, http.MethodGet, "/api/v1/files/"+final.FileID.String(), token, nil)
		require.Equal(t, 200, code)
		file := decodeJSON[fileJSON](t, data)
		require.Equal(t, name, file.Name)
		require.Equal(t, &folder.ID, file.FolderID)
		require.Zero(t, file.Size)
		require.Equal(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", file.SHA256)
	}
	require.Equal(t, 2, h.fileCount(t, owner.ID))
	quota, used, err := files.NewPostgresRepository(f.db).QuotaUsage(t.Context(), owner.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), quota)
	require.Zero(t, used)
}

func TestNewFileFinalizeFailureAndWireCommit(t *testing.T) {
	f := newRecoveryFixture(t)
	limits := resource.Defaults()
	var noSpace atomic.Bool
	probe := func() (resource.Capacity, error) {
		if noSpace.Load() {
			return resource.Capacity{}, nil
		}
		return f.blobs.Capacity()
	}
	service := sessionFixture(t, f.repo, f.blobs, limits, probe)
	h := newDBHarness(t, f.db, f.blobs, nil, false, service)
	owner, token := h.userToken(t, 1)
	create := func(name string) sessionView {
		return readSessionView(t, h, "POST", sessionAPI, token, map[string]any{"request_id": uuid.New(), "name": name, "size": 0}, 201)
	}
	first := create("no-space")
	path := sessionAPI + "/" + first.ID.String()
	noSpace.Store(true)
	readSessionView(t, h, "POST", path+"/finalize", token, nil, 202)
	require.Eventually(t, func() bool {
		state, err := f.repo.ReadSession(t.Context(), owner.ID, first.ID)
		return err == nil && state.FinalizeError == "resource_disk" && state.State == files.UploadPending
	}, 5*time.Second, 10*time.Millisecond)
	require.Zero(t, h.fileCount(t, owner.ID))
	require.Equal(t, "aborted", readSessionView(t, h, "DELETE", path, token, nil, 200).State)
	noSpace.Store(false)
	second := create("wire")
	path = sessionAPI + "/" + second.ID.String()
	// Two confirmation transactions precede the publication transaction.
	db, dropped := dropCommitReply(t, f.dsn, 3)
	wire := sessionFixture(t, files.NewUploadOperations(db), f.blobs, limits, probe)
	h = newDBHarness(t, f.db, f.blobs, nil, false, wire)
	readSessionView(t, h, "POST", path+"/finalize", token, nil, 202)
	require.Eventually(t, dropped.Load, 5*time.Second, 10*time.Millisecond)
	wire.Close()
	require.Equal(t, "committed", readSessionView(t, h, "GET", path, token, nil, 200).State)
	require.Equal(t, 1, h.fileCount(t, owner.ID))
}

func TestStarredBatchLimitAndCursorTies(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newDBHarness(t, f.db, f.blobs, nil, false)
	owner, token := h.userToken(t, 1024)
	_, err := f.db.Exec(`INSERT INTO folders(id,owner_id,name)
		SELECT md5(i::text)::uuid,$1,'folder-'||i FROM generate_series(1,99)i`, owner.ID)
	require.NoError(t, err)
	_, err = f.db.Exec(`INSERT INTO files(id,owner_id,name,size,mime,sha256,storage_key)
		VALUES(md5('1')::uuid,$1,'same-id',0,'text/plain',decode(repeat('00',32),'hex'),'00/00/'||gen_random_uuid())`, owner.ID)
	require.NoError(t, err)
	rows, err := f.db.Query("SELECT id FROM folders WHERE owner_id=$1", owner.ID)
	require.NoError(t, err)
	defer rows.Close()
	var targets []files.StarTarget
	for rows.Next() {
		item := files.StarTarget{Kind: "folder"}
		require.NoError(t, rows.Scan(&item.ID))
		targets = append(targets, item)
	}
	require.NoError(t, rows.Err())
	var id uuid.UUID
	require.NoError(t, f.db.QueryRow("SELECT id FROM files WHERE owner_id=$1", owner.ID).Scan(&id))
	targets = append(targets, files.StarTarget{Kind: "file", ID: id})
	require.Len(t, targets, 100)
	status, body := h.json(t, "PATCH", stars, token, map[string]any{"starred": true, "items": targets})
	require.Equal(t, 204, status, string(body))
	var seen []files.StarTarget
	cursor := ""
	for range 10 {
		status, body = h.json(t, "GET", stars+"?limit=11&cursor="+cursor, token, nil)
		require.Equal(t, 200, status)
		page := decodeJSON[starPage](t, body)
		require.LessOrEqual(t, len(page.Items), 11)
		for _, item := range page.Items {
			seen = append(seen, item.StarTarget)
		}
		cursor = page.Cursor
		if cursor == "" {
			break
		}
	}
	require.Empty(t, cursor)
	require.ElementsMatch(t, targets, seen)
}
