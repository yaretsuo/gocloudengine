//go:build integration

package integration

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

func TestSearchSchema19(t *testing.T) {
	db, owner := legacyMigrationFixture(t, 19)
	ctx := t.Context()
	require.Error(t, upload.CheckReady(ctx, db))
	_, err := db.Exec("INSERT INTO folders(owner_id,name) VALUES($1,'legacy folder')", owner)
	require.NoError(t, err)
	snapshot := func() string {
		var data string
		require.NoError(t, db.QueryRow(`SELECT ((to_jsonb(f)-'modified_at'-'current_version_id'-'content_generation')::text || (to_jsonb(d)-'modified_at')::text)
		FROM files f CROSS JOIN folders d`).Scan(&data))
		return data
	}
	before := snapshot()
	for range 2 {
		require.NoError(t, database.Up(ctx, db))
		require.NoError(t, upload.CheckReady(ctx, db))
		require.Equal(t, before, snapshot())
	}
	repo := files.NewPostgresRepository(db)
	svc := files.NewService(repo, nil, nil, 0, nil)
	results := func(term string) []files.SearchResult {
		page, err := svc.Search(ctx, owner, term, 10, "")
		require.NoError(t, err)
		require.Len(t, page.Items, 2)
		return page.Items
	}
	var file, folder uuid.UUID
	for _, item := range results("legacy") {
		require.Equal(t, item.CreatedAt, item.ModifiedAt)
		if item.Kind == "folder" {
			folder = item.ID
		} else {
			file = item.ID
		}
	}
	_, err = repo.RenameFile(ctx, owner, file, "changed")
	require.NoError(t, err)
	_, err = repo.RenameFolder(ctx, owner, folder, "changed folder")
	require.NoError(t, err)
	modified := map[uuid.UUID]time.Time{}
	for _, item := range results("changed") {
		require.True(t, item.ModifiedAt.After(item.CreatedAt))
		modified[item.ID] = item.ModifiedAt
	}
	_, err = repo.MoveFile(ctx, owner, file, &folder)
	require.NoError(t, err)
	parent, err := repo.CreateFolder(ctx, files.Folder{OwnerID: owner, Name: "parent"})
	require.NoError(t, err)
	_, err = repo.MoveFolder(ctx, owner, folder, &parent.ID)
	require.NoError(t, err)
	_, err = repo.RenameFile(ctx, owner, file, "changed")
	require.NoError(t, err)
	require.NoError(t, repo.SetStarred(ctx, owner, []files.StarTarget{{Kind: "file", ID: file}, {Kind: "folder", ID: folder}}, true))
	for _, item := range results("changed") {
		require.True(t, item.Starred)
		require.Equal(t, modified[item.ID], item.ModifiedAt)
	}
}

func TestAdvancedSearch(t *testing.T) {
	s := newRecoveryFixture(t)
	h := newDBHarness(t, s.db, s.blobs, nil, false)
	owner, token := h.userToken(t, 1<<30)
	foreign, other := h.userToken(t, 1<<30)
	folder := h.createFolder(t, token, "Project", "")
	h.createFolder(t, token, "Child", folder.ID.String())
	otherFolder := h.createFolder(t, other, "Private", "")
	_, err := s.db.Exec(`INSERT INTO files(owner_id,folder_id,name,size,mime,sha256,storage_key,created_at,modified_at,deleted_at)
	SELECT $1,$2,'Café 100%_雪',i,'IMAGE/png; charset=utf-8',decode(repeat('00',32),'hex'),'img/'||i,
	'2026-03-08 05:00Z'::timestamptz + (i-1)*interval '1 hour',
	'2026-11-01 04:00Z'::timestamptz + (i-1)*interval '1 hour',
	CASE WHEN i=5 THEN now() END FROM generate_series(0,26) i`, owner.ID, folder.ID)
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO files(owner_id,folder_id,name,size,mime,sha256,storage_key)
	SELECT $1::uuid,NULL::uuid,'root',0,m,decode(repeat('00',32),'hex'),m FROM unnest(ARRAY['audio/mpeg','video/webm','text/plain','application/pdf','application/zip','application/msword','application/octet-stream']) m
	UNION ALL SELECT $2::uuid,$3::uuid,'Café 100%_雪',1,'image/png',decode(repeat('00',32),'hex'),'foreign'`, owner.ID, foreign.ID, otherFolder.ID)
	require.NoError(t, err)
	get := func(q, access string, want int) beta5Page[files.SearchResult] {
		t.Helper()
		status, body := h.json(t, "GET", "/api/v1/search?"+q, access, nil)
		require.Equal(t, want, status, "%s: %s", q, body)
		if want != 200 {
			return beta5Page[files.SearchResult]{}
		}
		return decodeJSON[beta5Page[files.SearchResult]](t, body)
	}
	for q, n := range map[string]int{
		"type=image": 26, "type=folder": 2, "type=file": 33, "min_size=0": 33, "max_size=0": 8,
		"folder_id=root": 8, "folder_id=" + folder.ID.String(): 27, "folder_id=" + otherFolder.ID.String(): 0,
		"q=" + url.QueryEscape("Cafe\u0301 100%_雪"): 26, "q=" + url.QueryEscape("%' OR 1=1 --"): 0,
		"type=audio": 1, "type=video": 1, "type=pdf": 1, "type=text": 1, "type=office": 1, "type=other": 1, "type=archive": 1,
		"created_from=2026-03-08T00:00:00-05:00&created_before=2026-03-09T00:00:00-04:00&type=image":   22,
		"modified_from=2026-11-01T00:00:00-04:00&modified_before=2026-11-02T00:00:00-05:00&type=image": 24,
	} {
		require.Len(t, get(q, token, 200).Items, n, q)
	}
	require.Len(t, get("type=image", other, 200).Items, 1)
	const dates = "&created_from=2026-03-08T05:00:00Z&created_before=2026-03-09T04:00:00Z&modified_from=2026-11-01T04:00:00Z&modified_before=2026-11-02T05:00:00Z"
	q := "type=image&folder_id=" + folder.ID.String() + "&min_size=2&max_size=6&q=100%25_" + dates
	page := get(q+"&limit=2", token, 200)
	require.NotEmpty(t, page.Next)
	require.Equal(t, int64(6), *page.Items[0].Size)
	require.Equal(t, int64(4), *page.Items[1].Size)
	cursor := "&cursor=" + page.Next
	rest := get(strings.Replace(q, "min_size=2", "min_size=02", 1)+cursor, token, 200)
	require.Len(t, rest.Items, 2)
	require.Equal(t, int64(2), *rest.Items[1].Size)
	get(q+cursor, other, 400)
	for _, change := range []string{"&sort=name", "&direction=asc", "&sort=size"} {
		get(q+cursor+change, token, 400)
	}
	for _, change := range [][2]string{{"image", "file"}, {"min_size=2", "min_size=1"}, {"100%25_", "100"}, {folder.ID.String(), "root"}, {"05:00:00Z", "06:00:00Z"}} {
		get(strings.Replace(q, change[0], change[1], 1)+cursor, token, 400)
	}
	get(q+cursor+"A", token, 400)
	for _, bad := range []string{
		"", "q=%20", "sort=name", "q=%ff", "q=%00", "q=bad%xy", "q=x&q=y",
		"type=unknown", "type=folder&min_size=0", "min_size=-1", "min_size=3&max_size=2",
		"max_size=9223372036854775808", "min_size=18446744073709551616",
		"min_size=1e2", "min_size=2.1", "folder_id=garbage",
		"created_from=2026-02-29T00:00:00Z", "created_from=2026-03-01",
		"created_from=2026-01-01T00:00:00Z&created_before=2026-01-01T00:00:00Z",
		"modified_from=2027-01-01T00:00:00Z&modified_before=2026-01-01T00:00:00Z",
		"modified_before=2026-10-10T00:00:00.1234567Z",
		"q=a&sort=name%3BDROP+TABLE+files", "q=a&direction=desc--", "q=a&limit=101", "q=a&unknown=x",
	} {
		get(bad, token, 400)
		t.Logf("400 %s", bad)
	}
}

func TestSearchKeysets(t *testing.T) {
	s := newRecoveryFixture(t)
	h := newDBHarness(t, s.db, s.blobs, nil, false)
	owner, token := h.userToken(t, 1<<30)
	// Identical sort keys and IDs across tables, duplicate names within files.
	_, err := s.db.Exec(`WITH d AS (INSERT INTO folders(owner_id,name,created_at)
	SELECT $1,'item-'||i,'2026-01-01' FROM generate_series(1,7)i RETURNING id,name,created_at)
	INSERT INTO files(id,owner_id,name,size,mime,sha256,storage_key,created_at)
	SELECT id,$1,name,0,'text/plain',decode(repeat('00',32),'hex'),id::text,created_at FROM d
	UNION ALL SELECT gen_random_uuid(),$1,'item-1',i%3,'text/plain',decode(repeat('00',32),'hex'),i::text,'2026-01-01' FROM generate_series(1,11)i`, owner.ID)
	require.NoError(t, err)
	for _, field := range []string{"created", "modified", "size", "name"} {
		var ascending []string
		for _, dir := range []string{"asc", "desc"} {
			path := "/api/v1/search?q=item&sort=" + field + "&direction=" + dir
			read := func(suffix string) beta5Page[files.SearchResult] {
				status, b := h.json(t, "GET", path+suffix, token, nil)
				require.Equal(t, 200, status, string(b))
				return decodeJSON[beta5Page[files.SearchResult]](t, b)
			}
			all := read("").Items
			require.Len(t, all, 25)
			var paged []files.SearchResult
			cursor := ""
			for {
				page := read("&limit=1&cursor=" + cursor)
				require.Len(t, page.Items, 1)
				paged = append(paged, page.Items...)
				require.LessOrEqual(t, len(paged), 25)
				cursor = page.Next
				if cursor == "" {
					break
				}
			}
			require.Equal(t, all, paged)
			seen := map[string]bool{}
			for i, item := range paged {
				key := item.Kind + item.ID.String()
				require.False(t, seen[key])
				seen[key] = true
				if dir == "asc" {
					ascending = append(ascending, key)
				} else {
					require.Equal(t, ascending[len(all)-1-i], key)
				}
			}
		}
	}
}
