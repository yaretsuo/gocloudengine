//go:build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"net"
	"net/url"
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
)

// Test setup executes historical SQL directly, independently of the new planner
// and state writer. No old engine/fork is retained as a dependency or fixture.
func legacyMigrationFixture(t *testing.T, version int) (*sql.DB, uuid.UUID) {
	t.Helper()
	db := isolatedMigrationDB(t)
	owner := uuid.New()
	for v := 1; v <= version; v++ {
		paths, err := filepath.Glob(fmt.Sprintf("../../internal/database/migrations/%06d_*.up.sql", v))
		require.NoError(t, err)
		require.Len(t, paths, 1)
		body, err := os.ReadFile(paths[0])
		require.NoError(t, err)
		_, err = db.ExecContext(t.Context(), string(body))
		require.NoError(t, err)
		switch v {
		case 1:
			_, err = db.ExecContext(t.Context(), `INSERT INTO users(id,email,password_hash,quota_bytes) VALUES($1,'migration@test.invalid','fixture',4096)`, owner)
		case 2:
			_, err = db.ExecContext(t.Context(), `INSERT INTO refresh_tokens(user_id,family_id,token_hash,expires_at) VALUES($1,$2,decode(repeat('ab',32),'hex'),clock_timestamp()+interval '1 hour')`, owner, uuid.New())
		case 3:
			_, err = db.ExecContext(t.Context(), `INSERT INTO files(owner_id,name,size,mime,sha256,storage_key) VALUES($1,'legacy',0,'text/plain',decode(repeat('cd',32),'hex'),$2)`, owner, "00/00/"+uuid.NewString())
		case 5:
			_, err = db.ExecContext(t.Context(), `UPDATE users SET otp_secret='JBSWY3DPEHPK3PXP' WHERE id=$1`, owner)
		}
		require.NoError(t, err)
	}
	_, err := db.ExecContext(t.Context(), `CREATE TABLE schema_migrations(version bigint NOT NULL PRIMARY KEY,dirty boolean NOT NULL)`)
	if version > 0 {
		require.NoError(t, err)
		_, err = db.ExecContext(t.Context(), `INSERT INTO schema_migrations VALUES($1,false)`, version)
	}
	require.NoError(t, err)
	return db, owner
}

func TestMigrationRunnerLegacyVersions(t *testing.T) {
	for version := 1; version <= 14; version++ {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			db, owner := legacyMigrationFixture(t, version)
			require.NoError(t, database.Up(t.Context(), db))
			v, dirty, err := database.Version(t.Context(), db)
			require.NoError(t, err)
			require.Equal(t, uint(21), v)
			require.False(t, dirty)
			var quota int64
			var secret sql.NullString
			require.NoError(t, db.QueryRow(`SELECT quota_bytes,otp_secret FROM users WHERE id=$1`, owner).Scan(&quota, &secret))
			require.Equal(t, int64(4096), quota)
			if version >= 5 {
				require.Equal(t, "JBSWY3DPEHPK3PXP", secret.String)
			} else {
				require.False(t, secret.Valid)
			}
			var count int
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM files WHERE owner_id=$1 AND name='legacy' AND size=0 AND sha256=decode(repeat('cd',32),'hex')`, owner).Scan(&count))
			if version >= 3 {
				require.Equal(t, 1, count)
			} else {
				require.Zero(t, count)
			}
			var before, after string
			require.NoError(t, db.QueryRow(`SELECT xmin::text FROM schema_migrations`).Scan(&before))
			var revoked sql.NullTime
			if version >= 2 {
				require.NoError(t, db.QueryRow(`SELECT revoked_at FROM refresh_tokens WHERE user_id=$1`, owner).Scan(&revoked))
				require.True(t, revoked.Valid)
			}
			require.NoError(t, database.Up(t.Context(), db))
			require.NoError(t, db.QueryRow(`SELECT xmin::text FROM schema_migrations`).Scan(&after))
			require.Equal(t, before, after, "no state rewrite on repeated Up")
			if version >= 2 {
				var stillRevoked sql.NullTime
				require.NoError(t, db.QueryRow(`SELECT revoked_at FROM refresh_tokens WHERE user_id=$1`, owner).Scan(&stillRevoked))
				require.Equal(t, revoked, stillRevoked, "v11 must not run twice")
			}
		})
	}
}

func TestMigrationRunnerFreshAndReset(t *testing.T) {
	db := isolatedMigrationDB(t)
	v, dirty, err := database.Version(t.Context(), db)
	require.NoError(t, err)
	require.Zero(t, v)
	require.False(t, dirty)
	require.ErrorIs(t, database.Down(t.Context(), db), os.ErrNotExist)
	require.NoError(t, database.Reset(t.Context(), db))
	require.NoError(t, database.Up(t.Context(), db))
	require.NoError(t, database.Reset(t.Context(), db))
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&count))
	require.Zero(t, count)
	var users bool
	require.NoError(t, db.QueryRow(`SELECT to_regclass('users') IS NOT NULL`).Scan(&users))
	require.False(t, users)
	require.NoError(t, database.Up(t.Context(), db))
}

func TestMigrationPreservesZeroQuota(t *testing.T) {
	db, owner := legacyMigrationFixture(t, 14)
	_, err := db.ExecContext(t.Context(), `UPDATE users SET quota_bytes=0 WHERE id=$1`, owner)
	require.NoError(t, err)
	require.NoError(t, database.Up(t.Context(), db))
	var quota int64
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT quota_bytes FROM users WHERE id=$1`, owner).Scan(&quota))
	require.Zero(t, quota)
}

func TestMigrationRunnerDirtyAndInvalidStates(t *testing.T) {
	for version := -1; version <= 21; version++ {
		if version == 0 {
			continue
		}
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			db, _ := legacyMigrationFixture(t, 0)
			_, err := db.Exec(`INSERT INTO schema_migrations VALUES($1,true)`, version)
			require.NoError(t, err)
			for _, run := range []func(context.Context, *sql.DB) error{database.Up, database.Down, database.Reset} {
				var dirty database.DirtyMigrationError
				require.ErrorAs(t, run(t.Context(), db), &dirty)
				require.Equal(t, int64(version), dirty.Version)
			}
			v, dirty, err := database.Version(t.Context(), db)
			require.True(t, dirty)
			if version == -1 {
				require.Error(t, err)
				require.Zero(t, v)
			} else {
				require.NoError(t, err)
				require.Equal(t, uint(version), v)
			}
			var count int
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM information_schema.tables WHERE table_schema=current_schema()`).Scan(&count))
			require.Equal(t, 1, count, "dirty must not execute application DDL")
		})
	}
	futureVersion := fmt.Sprintf("(%d,false)", math.MaxInt64)
	for _, rows := range []string{"(0,false)", "(-1,false)", "(-2,true)", "(1,false),(2,false)", futureVersion} {
		t.Run(rows, func(t *testing.T) {
			db, _ := legacyMigrationFixture(t, 0)
			_, err := db.Exec(`INSERT INTO schema_migrations VALUES` + rows)
			require.NoError(t, err)
			require.Error(t, database.Up(t.Context(), db))
			var count int
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM information_schema.tables WHERE table_schema=current_schema()`).Scan(&count))
			require.Equal(t, 1, count)
		})
	}
}

func TestMigrationRunnerFailedDownSentinel(t *testing.T) {
	db, _ := legacyMigrationFixture(t, 1)
	_, err := db.Exec(`CREATE TABLE blocker(user_id uuid REFERENCES users(id))`)
	require.NoError(t, err)
	require.Error(t, database.Down(t.Context(), db))
	var raw int64
	var dirty bool
	require.NoError(t, db.QueryRow(`SELECT version,dirty FROM schema_migrations`).Scan(&raw, &dirty))
	require.Equal(t, int64(-1), raw)
	require.True(t, dirty)
	_, dirty, err = database.Version(t.Context(), db)
	var fault database.DirtyMigrationError
	require.ErrorAs(t, err, &fault)
	require.True(t, dirty)
	require.Equal(t, int64(-1), fault.Version)
	require.ErrorAs(t, database.Up(t.Context(), db), &fault)
}

func TestMigrationRunnerFileRollback(t *testing.T) {
	t.Run("failed_down", func(t *testing.T) {
		db, _ := legacyMigrationFixture(t, 12)
		_, err := db.Exec(`DROP INDEX files_folder_all_idx`)
		require.NoError(t, err)
		require.Error(t, database.Down(t.Context(), db))
		var firstIndex bool
		require.NoError(t, db.QueryRow(`SELECT to_regclass('folders_parent_all_idx') IS NOT NULL`).Scan(&firstIndex))
		require.True(t, firstIndex, "first DROP must roll back when second statement fails")
		v, dirty, err := database.Version(t.Context(), db)
		require.NoError(t, err)
		require.Equal(t, uint(11), v, "persisted version is the failed Down TARGET")
		require.True(t, dirty)
	})
	db, _ := legacyMigrationFixture(t, 11)
	_, err := db.Exec(`CREATE INDEX files_folder_all_idx ON files(folder_id)`)
	require.NoError(t, err)
	require.Error(t, database.Up(t.Context(), db))
	var firstIndex bool
	require.NoError(t, db.QueryRow(`SELECT to_regclass('folders_parent_all_idx') IS NOT NULL`).Scan(&firstIndex))
	require.False(t, firstIndex, "first DDL must roll back when second statement fails")
	v, dirty, err := database.Version(t.Context(), db)
	require.NoError(t, err)
	require.Equal(t, uint(12), v)
	require.True(t, dirty)
}

func waitMigrationQuery(t *testing.T, db *sql.DB, wait string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var pid int
	require.Eventually(t, func() bool {
		return db.QueryRowContext(ctx, `SELECT pid FROM pg_stat_activity WHERE application_name=current_setting('application_name') AND wait_event_type='Lock' AND wait_event=$1 LIMIT 1`, wait).Scan(&pid) == nil
	}, 5*time.Second, 5*time.Millisecond, "migration must reach the PostgreSQL barrier")
	return pid
}

func migrationResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(35 * time.Second):
		t.Fatal("migration did not finish within bounded SQL timeout")
		return nil
	}
}

func TestMigrationRunnerConcurrentSerialization(t *testing.T) {
	db, _ := legacyMigrationFixture(t, 11)
	holder, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`LOCK TABLE folders IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- database.Up(t.Context(), db) }()
	waitMigrationQuery(t, db, "relation")
	go func() { second <- database.Up(t.Context(), db) }()
	waitMigrationQuery(t, db, "advisory")
	require.NoError(t, holder.Commit())
	require.NoError(t, migrationResult(t, first))
	require.NoError(t, migrationResult(t, second))
	v, dirty, err := database.Version(t.Context(), db)
	require.NoError(t, err)
	require.Equal(t, uint(21), v)
	require.False(t, dirty)
	require.Zero(t, db.Stats().InUse)
	var locked int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a ON a.pid=l.pid WHERE locktype='advisory' AND application_name=current_setting('application_name')`).Scan(&locked))
	require.Zero(t, locked)
}

func TestMigrationRunnerGracefulCancellation(t *testing.T) {
	db, _ := legacyMigrationFixture(t, 10)
	holder, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`LOCK TABLE users IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- database.Up(ctx, db) }()
	waitMigrationQuery(t, db, "relation")
	cancel()
	require.NoError(t, holder.Commit())
	require.ErrorIs(t, migrationResult(t, done), context.Canceled)
	v, dirty, err := database.Version(t.Context(), db)
	require.NoError(t, err)
	require.Equal(t, uint(11), v, "finish current file; never dispatch migration 12")
	require.False(t, dirty)
}

func TestMigrationRunnerWireCommitUnknown(t *testing.T) {
	for dropAt := int32(1); dropAt <= 3; dropAt++ {
		t.Run(fmt.Sprint(dropAt), func(t *testing.T) {
			db, _ := legacyMigrationFixture(t, 11)
			var schema string
			require.NoError(t, db.QueryRow(`SELECT current_schema()`).Scan(&schema))
			u, err := url.Parse(testDSN)
			require.NoError(t, err)
			q := u.Query()
			q.Set("search_path", schema)
			u.RawQuery = q.Encode()
			cfg, err := pgx.ParseConfig(u.String())
			require.NoError(t, err)
			cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
			var commits atomic.Int32
			var dropped atomic.Bool
			cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
				if err != nil {
					return nil, err
				}
				return &commitReplyDropConn{Conn: conn, commits: &commits, dropped: &dropped, dropAt: dropAt}, nil
			}
			faulty := stdlib.OpenDB(*cfg)
			defer func() { require.NoError(t, faulty.Close()) }()
			require.Error(t, database.Up(t.Context(), faulty))
			require.True(t, dropped.Load(), "real PostgreSQL COMMIT reply must be suppressed")
			v, dirty, err := database.Version(t.Context(), db)
			require.NoError(t, err)
			require.Equal(t, uint(12), v)
			require.Equal(t, dropAt != 3, dirty)
			var applied bool
			require.NoError(t, db.QueryRow(`SELECT to_regclass('folders_parent_all_idx') IS NOT NULL`).Scan(&applied))
			require.Equal(t, dropAt >= 2, applied)
			if dirty {
				var fault database.DirtyMigrationError
				require.ErrorAs(t, database.Up(t.Context(), db), &fault)
			} else {
				require.NoError(t, database.Up(t.Context(), db))
			}
		})
	}
}
