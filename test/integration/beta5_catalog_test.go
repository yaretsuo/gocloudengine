//go:build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

type beta5Page[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next_cursor"`
}

type beta5Explain struct {
	database.Querier
	plans []string
}

func (q *beta5Explain) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	var plan string
	err := q.QueryRowContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+query, args...).Scan(&plan)
	if err != nil {
		return nil, err
	}
	q.plans = append(q.plans, plan)
	return q.Querier.QueryContext(ctx, query, args...)
}

func TestBeta5SearchSQLAndPagination(t *testing.T) {
	s := newRecoveryFixture(t)
	h := newDBHarness(t, s.db, s.blobs, nil, false)
	owner, token := h.userToken(t, 1<<30)
	foreign, other := h.userToken(t, 1<<30)
	parent := h.createFolder(t, token, "Results", "")
	folder := h.createFolder(t, token, "Needle folder", parent.ID.String())
	const seed = `
	INSERT INTO files(owner_id,folder_id,name,size,mime,sha256,storage_key,created_at)
	SELECT $1,$2,'document-'||i,0,'text/plain',decode(repeat('00',32),'hex'),
	       'bench/'||i,statement_timestamp()-(i*interval '1 second')
	FROM generate_series(1,30000) i`
	_, err := s.db.Exec(seed, owner.ID, parent.ID)
	require.NoError(t, err)
	_, err = s.db.Exec(`UPDATE files SET name='literal 100%_ needle '||storage_key WHERE owner_id=$1 AND created_at <
	 (SELECT min(created_at)+interval '103 seconds' FROM files WHERE owner_id=$1)`, owner.ID)
	require.NoError(t, err)
	_, err = s.db.Exec(`UPDATE files SET deleted_at=clock_timestamp() WHERE storage_key='bench/30000'`)
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO files(owner_id,name,size,mime,sha256,storage_key)
		VALUES($1,'foreign needle',0,'text/plain',$2,'other')`, foreign.ID, make([]byte, 32))
	require.NoError(t, err)
	_, err = s.db.Exec(`ANALYZE files; ANALYZE folders`)
	require.NoError(t, err)

	path := "/api/v1/search?q=NeEdLe&limit=10"
	cursor := ""
	seen := map[uuid.UUID]bool{}
	for {
		status, body := h.json(t, http.MethodGet, path+"&cursor="+url.QueryEscape(cursor), token, nil)
		require.Equal(t, 200, status, string(body))
		page := decodeJSON[beta5Page[files.SearchResult]](t, body)
		require.LessOrEqual(t, len(page.Items), 10)
		for _, item := range page.Items {
			require.False(t, seen[item.ID])
			seen[item.ID] = true
			require.True(t, strings.HasPrefix(item.Path, "/Results/"))
			require.Contains(t, string(item.Ancestors), parent.ID.String())
		}
		cursor = page.Next
		if cursor == "" {
			break
		}
		require.Less(t, len(seen), 150, "cursor must stop")
	}
	require.Len(t, seen, 103)
	require.True(t, seen[folder.ID])
	status, body := h.json(t, "GET", path, other, nil)
	require.Equal(t, 200, status)
	require.Len(t, decodeJSON[beta5Page[files.SearchResult]](t, body).Items, 1)
	for _, term := range []string{"100%_", "%"} {
		status, body = h.json(t, "GET", "/api/v1/search?q="+url.QueryEscape(term), token, nil)
		require.Equal(t, 200, status)
		require.Len(t, decodeJSON[beta5Page[files.SearchResult]](t, body).Items, 50)
	}
	for _, query := range []string{"q=%20", "q=needle&limit=101", "q=needle&limit=0", "q=needle&cursor=bad"} {
		status, _ := h.json(t, "GET", "/api/v1/search?"+query, token, nil)
		require.Equal(t, 400, status)
	}

	q := &beta5Explain{Querier: s.db}
	svc := files.NewService(files.NewPostgresRepository(q), nil, s.blobs, 0, nil)
	for _, term := range []string{"needle", "document", "x"} {
		first, err := svc.Search(t.Context(), owner.ID, term, 10, "")
		require.NoError(t, err)
		if first.NextCursor != "" {
			_, err = svc.Search(t.Context(), owner.ID, term, 10, first.NextCursor)
			require.NoError(t, err)
		}
	}
	require.Len(t, q.plans, 5)
	require.True(t, strings.Contains(q.plans[0], "files_live_name_trgm_idx"), "selective search should use the trigram index")
	for i, raw := range q.plans {
		var plans []struct {
			Execution float64 `json:"Execution Time"`
			Plan      struct {
				Rows       int `json:"Actual Rows"`
				TempWrites int `json:"Temp Written Blocks"`
				Hits       int `json:"Shared Hit Blocks"`
				Reads      int `json:"Shared Read Blocks"`
			}
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &plans))
		require.LessOrEqual(t, plans[0].Plan.Rows, 11)
		require.Zero(t, plans[0].Plan.TempWrites)
		blocks := plans[0].Plan.Hits + plans[0].Plan.Reads
		require.Less(t, blocks, 5000)
		t.Logf("search plan %d: %.3f ms, %d rows, %d shared blocks touched, %d temporary blocks written",
			i+1, plans[0].Execution, plans[0].Plan.Rows, blocks, plans[0].Plan.TempWrites)
	}
}

func TestBeta5TrashRestoreAndPublicLinks(t *testing.T) {
	s := newRecoveryFixture(t)
	h := newDBHarness(t, s.db, s.blobs, nil, false)
	_, token := h.userToken(t, 1<<20)
	_, other := h.userToken(t, 1<<20)
	parent := h.createFolder(t, token, "Original", "").ID.String()
	target := h.createFolder(t, token, "Target", "").ID.String()
	tree := h.createFolder(t, token, "Tree", parent).ID.String()
	nested := h.createFolder(t, token, "Nested", tree).ID.String()
	prior := h.createFolder(t, token, "Earlier", nested).ID.String()
	call := func(method, path, token string, value any, expect int) []byte {
		t.Helper()
		status, body := h.json(t, method, path, token, value)
		require.Equal(t, expect, status, "%s %s: %s", method, path, body)
		return body
	}
	put := func(name, folder string) string {
		t.Helper()
		status, body := h.upload(t, token, name, []byte(name), folder)
		require.Equal(t, 201, status, string(body))
		return decodeJSON[struct{ ID string }](t, body).ID
	}
	first, second := put("first.txt", nested), put("earlier.txt", nested)
	put("independent.txt", prior)
	restore := func(kind, id, bearer string, body any, status int) []byte {
		return call("POST", fmt.Sprintf("/api/v1/trash/%s/%s/restore", kind, id), bearer, body, status)
	}
	makeShare := func(id, bearer string, seconds int) map[string]any {
		path := "/api/v1/files/" + id + "/shares"
		return decodeJSON[map[string]any](t, call("POST", path, bearer, map[string]int{"expires_in_seconds": seconds}, 201))
	}
	kept := makeShare(first, token, 86400)
	revoked := makeShare(first, token, 3600)
	expiring := makeShare(first, token, 3600)
	foreign := put("unused.txt", "")
	call("POST", "/api/v1/files/"+foreign+"/shares", other, nil, 404)
	_, err := s.db.Exec(`UPDATE shares SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, expiring["id"])
	require.NoError(t, err)
	list := call("GET", "/api/v1/shares", token, nil, 200)
	require.NotContains(t, string(list), "token")
	require.NotContains(t, string(list), "url")
	require.NotContains(t, string(list), expiring["id"].(string))
	require.Contains(t, string(list), "first.txt")
	require.Contains(t, string(list), "created_at")
	require.JSONEq(t, `{"items":[]}`, string(call("GET", "/api/v1/shares", other, nil, 200)))
	call("DELETE", "/api/v1/shares/"+revoked["id"].(string), other, nil, 404)
	call("GET", "/s/"+revoked["token"].(string), "", nil, 200)
	call("DELETE", "/api/v1/shares/"+revoked["id"].(string), token, nil, 204)
	call("GET", "/s/"+revoked["token"].(string), "", nil, 404)
	call("GET", "/s/"+expiring["token"].(string), "", nil, 404)

	before := call("GET", "/api/v1/me", token, nil, 200)
	call("DELETE", "/api/v1/files/"+second, token, nil, 204)
	call("DELETE", "/api/v1/folders/"+prior, token, nil, 204)
	call("DELETE", "/api/v1/folders/"+tree, token, nil, 204)
	call("PATCH", "/api/v1/folders/"+parent, token, map[string]string{"name": "Renamed"}, 200)
	call("GET", "/s/"+kept["token"].(string), "", nil, 404)
	call("GET", "/api/v1/files/"+first, token, nil, 404)
	require.JSONEq(t, string(before), string(call("GET", "/api/v1/me", token, nil, 200)))
	require.JSONEq(t, `{"items":[]}`, string(call("GET", "/api/v1/trash", other, nil, 200)))
	restore("folder", tree, other, nil, 404)
	items := map[string]files.TrashItem{}
	cursor := ""
	for {
		page := decodeJSON[beta5Page[files.TrashItem]](t, call("GET", "/api/v1/trash?limit=2&cursor="+cursor, token, nil, 200))
		require.LessOrEqual(t, len(page.Items), 2)
		for _, item := range page.Items {
			items[item.ID.String()] = item
			require.True(t, item.Restorable)
			require.Equal(t, 168*time.Hour, item.ExpiresAt.Sub(item.DeletedAt))
		}
		cursor = page.Next
		if cursor == "" {
			break
		}
		require.Less(t, len(items), 7)
	}
	require.Len(t, items, 6)
	require.Equal(t, "/Original/Tree/Nested/first.txt", items[first].Path)
	require.Equal(t, "/Original/Tree/Nested/earlier.txt", items[second].Path)
	h.createFolder(t, token, "tree", parent)
	restore("folder", tree, token, nil, 409)
	call("GET", "/api/v1/files/"+first, token, nil, 404)
	call("DELETE", "/api/v1/folders/"+parent, token, nil, 204)
	body := restore("folder", tree, token, nil, 409)
	require.Equal(t, "restore_destination_required", errorCode(t, body))
	restore("folder", tree, token, map[string]string{"destination_id": parent}, 404)
	restore("folder", tree, token, map[string]string{"destination_id": target}, 204)
	call("GET", "/api/v1/folders/"+nested, token, nil, 200)
	call("GET", "/api/v1/folders/"+prior, token, nil, 404)
	call("GET", "/api/v1/files/"+second, token, nil, 404)
	call("GET", "/s/"+kept["token"].(string), "", nil, 404)
	call("GET", "/api/v1/files/"+first+"/content", token, nil, 200)
	restore("file", second, token, nil, 204)
	require.Equal(t, "earlier.txt", string(call("GET", "/api/v1/files/"+second+"/content", token, nil, 200)))
	require.JSONEq(t, string(before), string(call("GET", "/api/v1/me", token, nil, 200)))

	// Keyset pages are bounded even when one file has several active links.
	_, err = s.db.Exec(`INSERT INTO shares(file_id,token_hash,expires_at)
		SELECT $1,decode(md5(i::text)||md5(i::text),'hex'),statement_timestamp()+interval '1 hour'
		FROM generate_series(1,51) i`, first)
	require.NoError(t, err)
	page := decodeJSON[beta5Page[map[string]any]](t, call("GET", "/api/v1/shares", token, nil, 200))
	require.Len(t, page.Items, 50)
	require.NotEmpty(t, page.Next)
	last := decodeJSON[beta5Page[map[string]any]](t, call("GET", "/api/v1/shares?cursor="+page.Next, token, nil, 200))
	require.Len(t, last.Items, 1)
	require.Empty(t, last.Next)
	for _, share := range page.Items {
		require.NotEqual(t, last.Items[0]["id"], share["id"])
	}
}

func TestBeta5FolderBreadcrumbResolvesOwnerPath(t *testing.T) {
	s := newRecoveryFixture(t)
	h := newDBHarness(t, s.db, s.blobs, nil, false)
	_, token := h.userToken(t, 1<<20)
	_, other := h.userToken(t, 1<<20)
	parent := h.createFolder(t, token, "Parent", "")
	child := h.createFolder(t, token, "Child", parent.ID.String())
	leaf := h.createFolder(t, token, "Leaf", child.ID.String())
	call := func(method, path, auth string, value any, expect int) []byte {
		t.Helper()
		status, body := h.json(t, method, path, auth, value)
		require.Equal(t, expect, status, string(body))
		return body
	}
	path := "/api/v1/folders/" + leaf.ID.String() + "/path"
	call("GET", path, "", nil, 401)
	call("GET", path, other, nil, 404)
	crumbs := decodeJSON[[]files.FolderCrumb](t, call("GET", path, token, nil, 200))
	require.Equal(t, []files.FolderCrumb{
		{ID: parent.ID, Name: "Parent"}, {ID: child.ID, Name: "Child"}, {ID: leaf.ID, Name: "Leaf"},
	}, crumbs)
	destination := h.createFolder(t, token, "Destination", "")
	call("PATCH", "/api/v1/folders/"+child.ID.String(), token,
		map[string]string{"parent_id": destination.ID.String(), "name": "Moved"}, 200)
	crumbs = decodeJSON[[]files.FolderCrumb](t, call("GET", path, token, nil, 200))
	require.Equal(t, []files.FolderCrumb{
		{ID: destination.ID, Name: "Destination"}, {ID: child.ID, Name: "Moved"}, {ID: leaf.ID, Name: "Leaf"},
	}, crumbs)
	call("DELETE", "/api/v1/folders/"+destination.ID.String(), token, nil, 204)
	call("GET", path, token, nil, 404)
}
