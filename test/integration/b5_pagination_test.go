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

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

type b5FolderPage struct {
	Items      []folderJSON `json:"items"`
	NextCursor *string      `json:"next_cursor"`
	HasMore    bool         `json:"has_more"`
}

func b5SeedFolders(t *testing.T, s *recoveryFixture, parent any, n int) {
	t.Helper()
	_, err := s.db.Exec(`INSERT INTO folders(owner_id,parent_id,name) SELECT $1,$2,'Folder-'||lpad(i::text,6,'0') FROM generate_series(1,$3::int) i`, s.owner, parent, n)
	require.NoError(t, err)
}
func TestB5FolderPaginationLargeRootAndChildren(t *testing.T) {
	for _, n := range []int{1001, 5000, 5001} {
		for _, nested := range []bool{false, true} {
			t.Run(fmt.Sprintf("n=%d/nested=%t", n, nested), func(t *testing.T) {
				s := newRecoveryFixture(t)
				h := newDBHarness(t, s.db, s.blobs, nil, false)
				token := fixtureAccessToken(t, s.db, s.owner)
				parentQuery := ""
				var parent any
				if nested {
					f := h.createFolder(t, token, "parent", "")
					parent = f.ID
					parentQuery = f.ID.String()
				}
				b5SeedFolders(t, s, parent, n)
				// A soft-deleted sibling never appears in a page or continuation.
				_, err := s.db.Exec(`INSERT INTO folders(owner_id,parent_id,name,deleted_at) VALUES($1,$2,'deleted',clock_timestamp())`, s.owner, parent)
				require.NoError(t, err)
				other, otherToken := h.userToken(t, 1<<20)
				_ = other
				status, body := h.json(t, http.MethodGet, "/api/v1/folders?parent_id="+parentQuery, otherToken, nil)
				if nested {
					require.Equal(t, 404, status, string(body))
				} else {
					require.Equal(t, 200, status, string(body))
					require.Empty(t, decodeJSON[b5FolderPage](t, body).Items)
				}
				cursor := ""
				seen := map[uuid.UUID]bool{}
				count := 0
				last := ""
				for {
					query := url.Values{"parent_id": {parentQuery}, "limit": {"137"}}
					if cursor != "" {
						query.Set("cursor", cursor)
					}
					status, body = h.json(t, http.MethodGet, "/api/v1/folders?"+query.Encode(), token, nil)
					require.Equal(t, 200, status, string(body))
					page := decodeJSON[b5FolderPage](t, body)
					require.LessOrEqual(t, len(page.Items), 137)
					require.Equal(t, page.NextCursor != nil, page.HasMore)
					for _, f := range page.Items {
						require.False(t, seen[f.ID])
						seen[f.ID] = true
						require.Greater(t, strings.ToLower(f.Name), last)
						last = strings.ToLower(f.Name)
						count++
					}
					if !page.HasMore {
						break
					}
					require.NotEmpty(t, page.Items)
					require.NotEqual(t, cursor, *page.NextCursor)
					cursor = *page.NextCursor
					require.LessOrEqual(t, count, n)
				}
				require.Equal(t, n, count)
				// Legacy clients retain the old successful no-limit response size.
				status, body = h.json(t, http.MethodGet, "/api/v1/folders?parent_id="+parentQuery, token, nil)
				require.Equal(t, 200, status, string(body))
				page := decodeJSON[b5FolderPage](t, body)
				require.Len(t, page.Items, 1000)
				require.True(t, page.HasMore)
			})
		}
	}
}
func TestB5FolderCursorScopeNamesAndLivePages(t *testing.T) {
	s := newRecoveryFixture(t)
	h := newDBHarness(t, s.db, s.blobs, nil, false)
	token := fixtureAccessToken(t, s.db, s.owner)
	alpha := h.createFolder(t, token, "Alpha", "")
	h.createFolder(t, token, "Charlie", "")
	h.createFolder(t, token, "Echo", "")
	status, body := h.json(t, http.MethodPost, "/api/v1/folders", token, map[string]string{"name": "ALPHA"})
	require.Equal(t, 409, status, string(body))
	status, body = h.json(t, http.MethodGet, "/api/v1/folders?limit=1", token, nil)
	require.Equal(t, 200, status, string(body))
	first := decodeJSON[b5FolderPage](t, body)
	require.Equal(t, alpha.ID, first.Items[0].ID)
	cursor := *first.NextCursor
	// Changes occur strictly between requests, including deletion of the cursor
	// anchor. Keyset continuation neither needs that row nor promises a snapshot.
	_, err := s.db.Exec(`UPDATE folders SET deleted_at=clock_timestamp() WHERE owner_id=$1 AND name IN('Alpha','Charlie')`, s.owner)
	require.NoError(t, err)
	h.createFolder(t, token, "Aardvark", "")
	h.createFolder(t, token, "Bravo", "")
	status, body = h.json(t, http.MethodGet, "/api/v1/folders?limit=10&cursor="+url.QueryEscape(cursor), token, nil)
	require.Equal(t, 200, status, string(body))
	page := decodeJSON[b5FolderPage](t, body)
	require.Len(t, page.Items, 2)
	require.Equal(t, "Bravo", page.Items[0].Name)
	require.Equal(t, "Echo", page.Items[1].Name)
	require.False(t, page.HasMore)
	parent := h.createFolder(t, token, "Parent", "")
	h.createFolder(t, token, "alpha", parent.ID.String()) // different parent remains legal
	_, foreignToken := h.userToken(t, 1<<20)
	for _, tc := range []struct {
		query, token string
		status       int
	}{
		{"limit=0", token, 400}, {"limit=-1", token, 400}, {"limit=1001", token, 400}, {"limit=999999999999999999999", token, 400}, {"limit=bad", token, 400},
		{"cursor=!", token, 400}, {"cursor=" + url.QueryEscape(strings.Repeat("x", 4097)), token, 400},
		{"cursor=" + url.QueryEscape(cursor), foreignToken, 400},
		{"parent_id=" + parent.ID.String() + "&cursor=" + url.QueryEscape(cursor), token, 400},
	} {
		status, body = h.json(t, http.MethodGet, "/api/v1/folders?"+tc.query, tc.token, nil)
		require.Equal(t, tc.status, status, string(body))
	}
	status, body = h.json(t, http.MethodDelete, "/api/v1/folders/"+parent.ID.String(), token, nil)
	require.Equal(t, 204, status, string(body))
	status, body = h.json(t, http.MethodGet, "/api/v1/folders?parent_id="+parent.ID.String(), token, nil)
	require.Equal(t, 404, status, string(body))
}

type b5QueryCapture struct {
	database.Querier
	query string
	args  []any
}

func (c *b5QueryCapture) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	c.query = q
	c.args = args
	return c.Querier.QueryContext(ctx, q, args...)
}

type b5Plan struct {
	Type     string   `json:"Node Type"`
	Index    string   `json:"Index Name"`
	Rows     float64  `json:"Actual Rows"`
	Children []b5Plan `json:"Plans"`
}

func TestB5FolderPaginationUsesExistingUniqueIndex(t *testing.T) {
	s := newRecoveryFixture(t)
	b5SeedFolders(t, s, nil, 5001)
	// Locale-specific lower() and ordering must come from PostgreSQL, not Go.
	for _, name := range []string{"İstanbul", "Äpfel", "Straße", "a quote \" and colon :"} {
		_, err := s.db.Exec(`INSERT INTO folders(owner_id,name) VALUES($1,$2)`, s.owner, name)
		require.NoError(t, err)
	}
	// Seed legacy data beyond the current B3 folder-count cap: reads must still
	// work. The second sibling group also exercises the non-root index prefix.
	var parent uuid.UUID
	require.NoError(t, s.db.QueryRow(`INSERT INTO folders(owner_id,name) VALUES($1,'Parent') RETURNING id`, s.owner).Scan(&parent))
	b5SeedFolders(t, s, parent, 5001)
	_, err := s.db.Exec(`ANALYZE folders`)
	require.NoError(t, err)
	for _, scope := range []*uuid.UUID{nil, &parent} {
		capture := &b5QueryCapture{Querier: s.db}
		repo := files.NewPostgresRepository(capture)
		after := &files.FolderCursor{Name: "folder-002000"}
		items, err := repo.ListFolders(t.Context(), s.owner, scope, after, 201)
		require.NoError(t, err)
		require.Len(t, items, 201)
		var raw string
		require.NoError(t, s.db.QueryRowContext(t.Context(), `EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) `+capture.query, capture.args...).Scan(&raw))
		var plan []struct{ Plan b5Plan }
		require.NoError(t, json.Unmarshal([]byte(raw), &plan))
		found := false
		var walk func(b5Plan)
		walk = func(p b5Plan) {
			require.NotContains(t, p.Type, "Sort")
			if p.Index == "folders_unique_name_idx" {
				found = true
				require.LessOrEqual(t, p.Rows, float64(201))
			}
			for _, child := range p.Children {
				walk(child)
			}
		}
		walk(plan[0].Plan)
		require.True(t, found, raw)
	}
	t.Log("existing folders_unique_name_idx serves root and child pages without Sort")

	// Compare complete cursor traversal with the database collation, including
	// names whose lowercase mapping can differ from Go's Unicode version.
	h := newDBHarness(t, s.db, s.blobs, nil, false)
	token := fixtureAccessToken(t, s.db, s.owner)
	rows, err := s.db.Query(`SELECT id FROM folders WHERE owner_id=$1 AND deleted_at IS NULL AND parent_id IS NULL ORDER BY lower(name)`, s.owner)
	require.NoError(t, err)
	var expected []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		require.NoError(t, rows.Scan(&id))
		expected = append(expected, id)
	}
	require.NoError(t, rows.Err())
	require.NoError(t, rows.Close())
	var actual []uuid.UUID
	cursor := ""
	for {
		status, body := h.json(t, http.MethodGet, "/api/v1/folders?limit=199&cursor="+url.QueryEscape(cursor), token, nil)
		require.Equal(t, 200, status, string(body))
		page := decodeJSON[b5FolderPage](t, body)
		for _, f := range page.Items {
			actual = append(actual, f.ID)
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	require.Equal(t, expected, actual)
}
