//go:build integration

package integration

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

func TestBeta7UploadLimitsAndEarlyRejection(t *testing.T) {
	const limit = 1024
	for _, http2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("http2=%t", http2), func(t *testing.T) {
			h := newUploadHarness(t, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
				p.MaxUploadBytes = limit
				return upload.NewPipeline(j, j, s, p)
			}, http2)
			owner, token := h.userToken(t, 1<<20)
			path := "/api/v1/files/upload-limits"
			require.Equal(t, 401, h.call(t, "GET", path, "", nil, "").Status)
			settings := h.call(t, "GET", path, token, nil, "")
			require.Equal(t, 200, settings.Status)
			require.Equal(t, "private, no-store", settings.Header.Get("Cache-Control"))
			require.JSONEq(t, `{"enabled":true,"max_file_bytes":1024}`, string(settings.Body))
			for _, n := range []int{limit - 1, limit, limit + 1, limit + (4 << 20)} {
				name := fmt.Sprintf("%d.bin", n)
				form, contentType := multipartUpload(t, name, bytes.Repeat([]byte{41}, n), 0)
				res := h.call(t, "POST", "/api/v1/files", token, form, contentType)
				if n <= limit {
					require.Equal(t, 201, res.Status, string(res.Body))
					require.Contains(t, string(res.Body), fmt.Sprintf(`"size":%d`, n))
				} else {
					require.Equal(t, 413, res.Status, string(res.Body))
					require.Equal(t, "payload_too_large", res.Header.Get("X-Upload-Error-Code"))
				}
			}
			var pending, committed, aborted int
			require.NoError(t, h.db.QueryRow(`SELECT count(*) FILTER(WHERE state='pending'),
				count(*) FILTER(WHERE state='committed'),count(*) FILTER(WHERE state='aborted')
				FROM upload_operations WHERE owner_id=$1`, owner.ID).Scan(&pending, &committed, &aborted))
			require.Equal(t, []int{0, 2, 1}, []int{pending, committed, aborted}, "large Content-Length gets rejected before T1")
		})
	}
}

func TestBeta7ConcurrentNamesAndLegacySearch(t *testing.T) {
	db, owner := legacyMigrationFixture(t, 13)
	// Seed duplicates using schema 13 columns. The current repository reads
	// starred_at in RETURNING and can only be used after the upgrade.
	var folderID uuid.UUID
	require.NoError(t, db.QueryRowContext(t.Context(),
		`INSERT INTO folders(owner_id,name) VALUES($1,'asd123') RETURNING id`, owner).Scan(&folderID))
	var legacyIDs []uuid.UUID
	for _, size := range []int64{0, 7} {
		var id uuid.UUID
		require.NoError(t, db.QueryRowContext(t.Context(), `INSERT INTO files(owner_id,folder_id,name,size,mime,sha256,storage_key)
			VALUES($1,$2,'tux.png',$3,'image/png',$4,$5) RETURNING id`,
			owner, folderID, size, operationContent().SHA256, storage.NewKey()).Scan(&id))
		legacyIDs = append(legacyIDs, id)
	}
	require.NoError(t, database.Up(t.Context(), db))
	repo := files.NewPostgresRepository(db)
	svc := files.NewService(repo, database.NewTransactor(db), nil, 0, nil)
	var seen []uuid.UUID
	for cursor, i := "", 0; i < 2; i++ {
		page, err := svc.Search(t.Context(), owner, "tux.png", 1, cursor)
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		item := page.Items[0]
		seen = append(seen, item.ID)
		require.Equal(t, "/asd123/tux.png", item.Path)
		require.Equal(t, &folderID, item.ParentID)
		require.False(t, item.Starred)
		require.Equal(t, "image/png", item.MIME)
		require.NotNil(t, item.Size)
		require.Contains(t, []int64{0, 7}, *item.Size)
		require.True(t, item.DuplicateName)
		cursor = page.NextCursor
		require.Equal(t, i == 1, cursor == "")
	}
	require.ElementsMatch(t, legacyIDs, seen)

	h := newDBHarness(t, db, nil, nil, false)
	// Use a real authenticated HTTP session for concurrent uploads.
	u, token := h.userToken(t, 1<<30)
	target := h.createFolder(t, token, "Target", "")
	uploadFile := func(name, dest string) files.File {
		t.Helper()
		status, body := h.upload(t, token, name, []byte(name), dest)
		require.Equal(t, 201, status, string(body))
		return decodeJSON[files.File](t, body)
	}
	first := uploadFile("tux.png", target.ID.String())
	names := make(chan string, 4)
	start := make(chan struct{})
	var active sync.WaitGroup
	for range cap(names) {
		active.Go(func() {
			<-start
			names <- uploadFile("tux.png", target.ID.String()).Name
		})
	}
	close(start)
	active.Wait()
	close(names)
	var got []string
	for name := range names {
		got = append(got, name)
	}
	require.ElementsMatch(t, []string{"tux (1).png", "tux (2).png", "tux (3).png", "tux (4).png"}, got)
	require.Equal(t, "tux (5).png", uploadFile("tux (2).png", target.ID.String()).Name)
	require.Equal(t, "TUX (6).PNG", uploadFile("TUX.PNG", target.ID.String()).Name)
	unicode := strings.Repeat("界", 247) + "Café.png"
	canonical := uploadFile(unicode, "").Name
	require.Equal(t, strings.Repeat("界", 247)+"Café.png", canonical)
	copy := uploadFile(canonical, "").Name
	require.Equal(t, 255, utf8.RuneCountInString(copy))
	require.True(t, strings.HasSuffix(copy, " (1).png"))
	require.Equal(t, ".hidden", uploadFile(".hidden", "").Name)
	require.Equal(t, ".hidden (1)", uploadFile(".hidden", "").Name)

	atRoot := uploadFile("tux.png", "")
	call := func(method, path string, body any, expected int) {
		t.Helper()
		status, data := h.json(t, method, path, token, body)
		require.Equal(t, expected, status, "%s %s: %s", method, path, data)
	}
	path := "/api/v1/files/" + atRoot.ID.String()
	call("PATCH", path, map[string]any{"folder_id": target.ID}, 409)
	call("PATCH", path, map[string]any{"folder_id": target.ID, "name": "other.png"}, 200)
	call("PATCH", path, map[string]string{"name": "tux.png"}, 409)
	call("DELETE", "/api/v1/files/"+first.ID.String(), nil, 204)
	replacement := uploadFile("tux.png", target.ID.String())
	require.NotEqual(t, first.ID, replacement.ID)
	restore := "/api/v1/trash/file/" + first.ID.String() + "/restore"
	call("POST", restore, nil, 409)
	call("POST", restore, map[string]any{"destination_id": nil}, 204)
	found, err := repo.FileByID(t.Context(), u.ID, first.ID)
	require.NoError(t, err)
	require.Nil(t, found.FolderID)

	// An A02 replay resolves the file row with the chosen suffix, while the
	// journal continues to carry the original requested name.
	var opID, fileID uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT id,file_id FROM upload_operations
		WHERE owner_id=$1 AND file_id=(SELECT id FROM files WHERE owner_id=$1 AND name='tux (4).png')`, u.ID).Scan(&opID, &fileID))
	journal := files.NewUploadOperations(db)
	require.NoError(t, journal.WithTx(t.Context(), u.ID, opID, func(tx *files.UploadOperationTx) error {
		op, err := tx.Lock()
		require.NoError(t, err)
		require.Equal(t, "tux.png", op.Name)
		replayed, err := tx.Finalize(operationContent())
		require.NoError(t, err)
		require.Equal(t, fileID, replayed.ID)
		require.Equal(t, "tux (4).png", replayed.Name)
		return nil
	}))
}

func TestBeta7PermanentTrashAndQuota(t *testing.T) {
	s := newRecoveryFixture(t)
	h := newDBHarness(t, s.db, s.blobs, nil, false)
	owner, token := h.userToken(t, 1<<20)
	foreign, other := h.userToken(t, 1<<20)
	tree := h.createFolder(t, token, "Tree", "")
	branch := h.createFolder(t, token, "Branch", tree.ID.String())
	put := func(auth, name, folder string) uuid.UUID {
		t.Helper()
		status, body := h.upload(t, auth, name, []byte("payload"), folder)
		require.Equal(t, 201, status, string(body))
		return decodeJSON[files.File](t, body).ID
	}
	previous := put(token, "earlier", branch.ID.String())
	chosen := put(token, "chosen", branch.ID.String())
	kept := put(token, "keep", tree.ID.String())
	foreignFile := put(other, "foreign", "")
	call := func(method, path, auth string, body any, expected int) []byte {
		t.Helper()
		status, data := h.json(t, method, path, auth, body)
		require.Equal(t, expected, status, "%s %s: %s", method, path, data)
		return data
	}
	del := func(id uuid.UUID, auth string) { call("DELETE", "/api/v1/files/"+id.String(), auth, nil, 204) }
	del(previous, token)
	del(foreignFile, other)
	call("DELETE", "/api/v1/folders/"+tree.ID.String(), token, nil, 204)
	purge := func(auth string, expected int, targets ...files.TrashTarget) []byte {
		t.Helper()
		return call("POST", "/api/v1/trash/purge", auth, struct {
			Items []files.TrashTarget `json:"items"`
		}{targets}, expected)
	}
	branchTarget := files.TrashTarget{ID: branch.ID, Kind: "folder"}
	foreignTarget := files.TrashTarget{ID: foreignFile, Kind: "file"}
	purge("", 401, branchTarget)
	purge(other, 404, branchTarget)
	purge(token, 404, branchTarget, foreignTarget)
	require.JSONEq(t, `{"pending":false}`, string(call("GET", "/api/v1/trash/purge-status", token, nil, 200)))
	require.JSONEq(t, `{"queued":3}`, string(purge(token, 202, branchTarget)))
	require.JSONEq(t, `{"queued":0}`, string(purge(token, 202, branchTarget)))
	require.JSONEq(t, `{"pending":true}`, string(call("GET", "/api/v1/trash/purge-status", token, nil, 200)))
	require.JSONEq(t, `{"pending":false}`, string(call("GET", "/api/v1/trash/purge-status", other, nil, 200)))
	call("POST", "/api/v1/trash/folder/"+branch.ID.String()+"/restore", token, nil, 410)
	call("POST", "/api/v1/trash/folder/"+tree.ID.String()+"/restore", token, nil, 204)
	call("GET", "/api/v1/files/"+kept.String()+"/content", token, nil, 200)
	call("GET", "/api/v1/files/"+chosen.String(), token, nil, 404)
	page := decodeJSON[beta5Page[files.TrashItem]](t, call("GET", "/api/v1/trash", token, nil, 200))
	require.Len(t, page.Items, 3)
	for _, item := range page.Items {
		require.True(t, item.Purging)
		require.False(t, item.Restorable)
	}
	repo := files.NewPostgresRepository(s.db)
	_, usage, err := repo.QuotaUsage(t.Context(), owner.ID)
	require.NoError(t, err)
	require.EqualValues(t, 21, usage)
	var key string
	require.NoError(t, s.db.QueryRow(`SELECT storage_key FROM files WHERE id=$1`, chosen).Scan(&key))
	_, err = s.blobs.Stat(t.Context(), key)
	require.NoError(t, err)

	newJanitor := func() *maintenance.Service {
		return maintenance.New(maintenance.NewPostgresStore(s.db), database.NewTransactor(s.db), s.blobs, nil, 7*24*time.Hour, nil)
	}
	stats, err := newJanitor().RunOnce(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 2, stats.Files)
	require.EqualValues(t, 1, stats.Folders)
	_, err = s.blobs.Stat(t.Context(), key)
	require.ErrorIs(t, err, storage.ErrNotFound)
	_, usage, err = repo.QuotaUsage(t.Context(), owner.ID)
	require.NoError(t, err)
	require.EqualValues(t, 7, usage)
	purge(token, 404, branchTarget)
	require.JSONEq(t, `{"pending":false}`, string(call("GET", "/api/v1/trash/purge-status", token, nil, 200)))

	del(kept, token)
	call("DELETE", "/api/v1/folders/"+tree.ID.String(), token, nil, 204)
	require.JSONEq(t, `{"queued":2}`, string(call("POST", "/api/v1/trash/empty", token, nil, 202)))
	require.JSONEq(t, `{"queued":0}`, string(call("POST", "/api/v1/trash/empty", token, nil, 202)))
	_, err = newJanitor().RunOnce(t.Context())
	require.NoError(t, err)
	require.JSONEq(t, `{"items":[]}`, string(call("GET", "/api/v1/trash", token, nil, 200)))
	_, usage, err = repo.QuotaUsage(t.Context(), foreign.ID)
	require.NoError(t, err)
	require.EqualValues(t, 7, usage)
}

func TestBeta7PurgeAndRestoreAreSerialized(t *testing.T) {
	s := beta5DeletedTree(t)
	ctx := t.Context()
	start := make(chan struct{})
	purge, restore := make(chan error, 1), make(chan error, 1)
	go func() {
		<-start
		_, err := s.service.PurgeTrash(ctx, s.owner, []files.TrashTarget{{ID: s.root, Kind: "folder"}})
		purge <- err
	}()
	go func() {
		<-start
		restore <- s.service.Restore(ctx, s.owner, s.root, "folder", files.TrashRestore{})
	}()
	close(start)
	purged, restored := beta5Await(t, purge), beta5Await(t, restore)
	stats, err := maintenance.New(s.store, s.tx, s.blobs, nil, 7*24*time.Hour, nil).RunOnce(ctx)
	require.NoError(t, err)
	if purged == nil {
		require.ErrorContains(t, restored, "scheduled for permanent deletion")
		require.EqualValues(t, 1, stats.Files)
	} else {
		require.NoError(t, restored)
		require.ErrorContains(t, purged, "trash item not found")
		require.Zero(t, stats.Files)
		s.assertDownload(t)
	}
}
