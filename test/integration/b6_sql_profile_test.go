//go:build integration

package integration

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Read-only plans plus rolled-back DELETE/FK plans on a disposable schema.
// B6_SQL_PROFILE_DIR optionally stores complete EXPLAIN ANALYZE BUFFERS JSON.
func TestB6SQLProfile(t *testing.T) {
	s := newRecoveryFixture(t)
	if os.Getenv("B6_SQL_BASELINE") == "1" {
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
		require.NoError(t, database.Down(t.Context(), s.db))
	}
	_, err := s.db.Exec(`INSERT INTO folders(id,owner_id,parent_id,name,deleted_at)
 SELECT md5('b6folder'||i)::uuid,$1,CASE WHEN i>1000 THEN md5('b6folder'||(i%1000+1))::uuid END,'folder-'||i,'2026-01-01'::timestamptz FROM generate_series(1,20000)i`, s.owner)
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO files(owner_id,folder_id,name,size,mime,sha256,storage_key,deleted_at)
 SELECT $1,md5('b6folder'||(i%1000+1))::uuid,'file-'||i,0,'text/plain',decode(repeat('00',32),'hex'),
 '00/00/'||md5('b6key'||i)::uuid::text,'2026-01-01'::timestamptz FROM generate_series(1,30000)i`, s.owner)
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO refresh_tokens(user_id,family_id,token_hash,expires_at,family_expires_at,security_version)
 SELECT $1,md5('b6family'||i)::uuid,decode(md5(i::text)||md5(i::text),'hex'),clock_timestamp()-interval '2 days',CASE WHEN i<=100 THEN clock_timestamp()-interval '1 day' ELSE clock_timestamp()+interval '1 day' END,1 FROM generate_series(1,20000)i`, s.owner)
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO upload_operations(id,owner_id,file_id,storage_key,name,state,created_at,updated_at,expires_at,completed_at,failure_code,cleanup_next_at)
 SELECT md5('operation'||i)::uuid,$1,md5('opfile'||i)::uuid,'00/00/'||md5('opkey'||i)::uuid::text,'upload',CASE WHEN i%2=0 THEN 'pending' ELSE 'aborted' END,
 '2026-01-01'::timestamptz,'2026-01-01'::timestamptz,'2026-01-02'::timestamptz,
 CASE WHEN i%2=1 THEN '2026-01-02'::timestamptz END,CASE WHEN i%2=1 THEN 'test' END,CASE WHEN i%2=1 THEN '2026-01-02'::timestamptz END FROM generate_series(1,20000)i`, s.owner)
	require.NoError(t, err)
	_, err = s.db.Exec(`ANALYZE files; ANALYZE folders; ANALYZE refresh_tokens; ANALYZE upload_operations`)
	require.NoError(t, err)
	cases := []struct {
		name, query string
		args        []any
	}{
		{"quota_sum", `SELECT COALESCE(sum(size),0)::bigint FROM files WHERE owner_id=$1`, []any{s.owner}},
		{"deleted_children", `SELECT id FROM folders WHERE parent_id=md5('b6folder1')::uuid`, nil},
		{"file_folder_fk", `SELECT id FROM files WHERE folder_id=md5('b6folder1')::uuid`, nil},
		{"folder_candidates", `SELECT f.id FROM folders f WHERE f.deleted_at IS NOT NULL AND f.deleted_at<'2026-11-01'::timestamptz AND NOT EXISTS(SELECT 1 FROM folders child WHERE child.parent_id=f.id) ORDER BY f.deleted_at,f.id LIMIT 100`, nil},
		{"file_candidates", `SELECT id,storage_key FROM files WHERE deleted_at IS NOT NULL AND deleted_at<'2026-11-01'::timestamptz ORDER BY deleted_at,id LIMIT 100 FOR UPDATE SKIP LOCKED`, nil},
		{"folder_fk_delete", `DELETE FROM folders WHERE id=md5('b6folder1001')::uuid`, nil},
		{"refresh_cleanup", `DELETE FROM refresh_tokens WHERE family_expires_at<LEAST($1,clock_timestamp())`, []any{time.Now()}},
		{"refresh_bounded", `WITH victims AS(SELECT id FROM refresh_tokens WHERE family_expires_at<clock_timestamp() LIMIT 1000 FOR UPDATE SKIP LOCKED) DELETE FROM refresh_tokens t USING victims v WHERE t.id=v.id`, nil},
		{"upload_cleanup", `SELECT owner_id,id,cleanup_next_at FROM upload_operations WHERE state='aborted' AND cleanup_next_at<=now() ORDER BY cleanup_next_at,id LIMIT 100`, nil},
		{"upload_due", `SELECT owner_id,id,GREATEST(expires_at,reconcile_next_at) FROM upload_operations WHERE state='pending' AND GREATEST(expires_at,reconcile_next_at)<=now() ORDER BY GREATEST(expires_at,reconcile_next_at),id LIMIT 100`, nil},
	}
	cases = append(cases,
		struct {
			name, query string
			args        []any
		}{"insert_folders_1000", `INSERT INTO folders(id,owner_id,parent_id,name) SELECT md5('insertfolder'||i)::uuid,$1,md5('b6folder1')::uuid,'new-'||i FROM generate_series(1,1000)i`, []any{s.owner}},
		struct {
			name, query string
			args        []any
		}{"insert_files_1000", `INSERT INTO files(owner_id,folder_id,name,size,mime,sha256,storage_key) SELECT $1,md5('b6folder1')::uuid,'new',0,'text/plain',decode(repeat('00',32),'hex'),'00/00/'||md5('insertkey'||i)::uuid::text FROM generate_series(1,1000)i`, []any{s.owner}},
		struct {
			name, query string
			args        []any
		}{"update_trash_1000", `UPDATE files SET deleted_at='2026-01-02' WHERE id IN(SELECT id FROM files ORDER BY id LIMIT 1000)`, nil},
	)

	capture := &b5QueryCapture{Querier: s.db}
	maint := maintenance.NewPostgresStore(capture)
	cutoff := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	_, err = maint.ExpiredFiles(t.Context(), cutoff, nil, 100)
	require.NoError(t, err)
	cases = append(cases, struct {
		name, query string
		args        []any
	}{"actual_file_candidates", capture.query, append([]any(nil), capture.args...)})
	_, err = maint.ExpiredFolders(t.Context(), cutoff, nil, 100)
	require.NoError(t, err)
	cases = append(cases, struct {
		name, query string
		args        []any
	}{"actual_folder_candidates", capture.query, append([]any(nil), capture.args...)})

	expiryCapture := &b6ExecCapture{Querier: s.db}
	_, err = auth.NewPostgresTokenStore(expiryCapture).DeleteExpired(t.Context(), time.Now())
	require.NoError(t, err)
	cases = append(cases, struct {
		name, query string
		args        []any
	}{"refresh_actual", expiryCapture.query, expiryCapture.args})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := s.db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer tx.Rollback()
			var raw string
			require.NoError(t, tx.QueryRowContext(t.Context(), `EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) `+tc.query, tc.args...).Scan(&raw))
			if tc.name == "refresh_actual" {
				require.Contains(t, raw, "refresh_tokens_family_expiry_idx")
				require.NotContains(t, raw, `"Node Type": "Seq Scan"`)
			}
			var plan []map[string]any
			require.NoError(t, json.Unmarshal([]byte(raw), &plan))
			t.Logf("execution_ms=%v plan=%v", plan[0]["Execution Time"], plan[0]["Plan"].(map[string]any)["Node Type"])
			if dir := os.Getenv("B6_SQL_PROFILE_DIR"); dir != "" {
				require.NoError(t, os.MkdirAll(dir, 0700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, strings.ReplaceAll(tc.name, "/", "_")+".json"), []byte(raw), 0600))
			}
		})
	}
}

type b6ExecCapture struct {
	database.Querier
	query string
	args  []any
}

func (c *b6ExecCapture) ExecContext(_ context.Context, q string, args ...any) (sql.Result, error) {
	c.query = q
	c.args = args
	return driver.RowsAffected(0), nil
}
