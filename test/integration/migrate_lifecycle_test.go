//go:build integration

package integration

import (
	"context"
	"database/sql"
	"net/url"
	"runtime"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
)

// The harness uses a disposable schema. Migration helpers borrow its pool;
// none may close it, including after an error or a cancelled call.
func TestMigrationHelpersPreserveCallerDB(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	v, dirty, err := database.Version(ctx, h.db)
	require.NoError(t, err)
	require.False(t, dirty)
	require.GreaterOrEqual(t, v, uint(9))
	require.NoError(t, database.Up(ctx, h.db))
	require.NoError(t, h.db.PingContext(ctx))
	cancelled, stop := context.WithCancel(t.Context())
	stop()
	_, _, err = database.Version(cancelled, h.db)
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, h.db.PingContext(t.Context()))
}

func TestMigrationLockDeadlineCannotAcquireLater(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var dbName, schema string
	require.NoError(t, testDB.QueryRowContext(ctx, "SELECT current_database(), current_schema()").Scan(&dbName, &schema))
	require.Equal(t, "gocloud_integration", dbName)
	require.Equal(t, "public", schema)
	const lockID int64 = 2901289567 // Frozen legacy key, independent of the new runner.
	baseline := testDB.Stats().InUse
	beforeGoroutines := runtime.NumGoroutine()
	waiters := func() int {
		var n int
		require.NoError(t, testDB.QueryRowContext(ctx,
			"SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND wait_event='advisory'").Scan(&n))
		return n
	}
	for i := range 4 {
		holder, err := testDB.Conn(ctx)
		require.NoError(t, err)
		_, err = holder.ExecContext(ctx, "SELECT pg_advisory_lock($1)", lockID)
		require.NoError(t, err)
		waitCtx, stop := context.WithTimeout(ctx, 2*time.Second)
		result := make(chan error, 1)
		go func() { result <- database.Up(waitCtx, testDB) }()
		require.Eventually(t, func() bool { return waiters() > 0 }, 1800*time.Millisecond, 5*time.Millisecond,
			"second migration never reached the held advisory lock")
		err = <-result
		stop()
		require.Error(t, err, "iteration %d", i)
		require.ErrorContains(t, err, "statement timeout")
		require.Zero(t, waiters(), "timed-out session is still waiting for the advisory lock")
		var released bool
		require.NoError(t, holder.QueryRowContext(ctx, "SELECT pg_advisory_unlock($1)", lockID).Scan(&released))
		require.True(t, released)
		require.NoError(t, holder.Close())
		// No waiter exists before release; the old non-joining timer leaves one.
		third, err := testDB.Conn(ctx)
		require.NoError(t, err)
		var acquired bool
		require.NoError(t, third.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", lockID).Scan(&acquired))
		require.True(t, acquired, "late second session captured advisory lock")
		require.NoError(t, third.QueryRowContext(ctx, "SELECT pg_advisory_unlock($1)", lockID).Scan(&released))
		require.True(t, released)
		require.NoError(t, third.Close())
		runCtx, stopRun := context.WithTimeout(ctx, 3*time.Second)
		require.NoError(t, database.Up(runCtx, testDB))
		stopRun()
		require.Equal(t, baseline, testDB.Stats().InUse)
	}
	require.NoError(t, testDB.PingContext(ctx))
	require.LessOrEqual(t, runtime.NumGoroutine(), beforeGoroutines+4)
}

func isolatedMigrationDB(t *testing.T) *sql.DB {
	t.Helper()
	schema := "b1_migration_" + uuid.NewString()[:8]
	_, err := testDB.ExecContext(t.Context(), "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, err := testDB.Exec("DROP SCHEMA " + schema + " CASCADE"); require.NoError(t, err) })
	u, err := url.Parse(testDSN)
	require.NoError(t, err)
	q := u.Query()
	q.Set("search_path", schema)
	q.Set("application_name", schema)
	u.RawQuery = q.Encode()
	db, err := database.Open(t.Context(), u.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func TestMigrationSQLFailureDirtyAndResources(t *testing.T) {
	success := isolatedMigrationDB(t)
	require.NoError(t, database.Up(t.Context(), success))
	v, dirty, err := database.Version(t.Context(), success)
	require.NoError(t, err)
	require.Equal(t, uint(17), v)
	require.False(t, dirty)
	require.NoError(t, success.PingContext(t.Context()))

	broken := isolatedMigrationDB(t)
	_, err = broken.ExecContext(t.Context(), "CREATE TABLE users (id integer)")
	require.NoError(t, err)
	err = database.Up(t.Context(), broken)
	require.Error(t, err)
	v, dirty, err = database.Version(t.Context(), broken)
	require.NoError(t, err)
	require.Equal(t, uint(1), v)
	require.True(t, dirty)
	var dirtyErr database.DirtyMigrationError
	require.ErrorAs(t, database.Up(t.Context(), broken), &dirtyErr)
	require.NoError(t, broken.PingContext(t.Context()))
	cancelled, stop := context.WithCancel(t.Context())
	stop()
	require.ErrorIs(t, database.Up(cancelled, broken), context.Canceled)
	require.NoError(t, broken.PingContext(t.Context()))
}

func TestMigrationSQLCanOutlastAdvisoryLockBudget(t *testing.T) {
	db := isolatedMigrationDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	require.NoError(t, database.Up(ctx, db))
	version, _, err := database.Version(ctx, db)
	require.NoError(t, err)
	for ; version > 11; version-- {
		require.NoError(t, database.Down(ctx, db))
	}
	// Migration 12 creates the index watched by the lock assertion below.
	version, dirty, err := database.Version(ctx, db)
	require.NoError(t, err)
	require.Equal(t, uint(11), version)
	require.False(t, dirty)
	baseline := db.Stats().InUse

	holder, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback() })
	var holderPID int
	require.NoError(t, holder.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holderPID))
	_, err = holder.ExecContext(ctx, "LOCK TABLE folders IN ACCESS EXCLUSIVE MODE")
	require.NoError(t, err)

	result := make(chan error, 1)
	go func() { result <- database.Up(ctx, db) }()
	// The migration SQL, rather than advisory-lock acquisition, must be blocked.
	require.Eventually(t, func() bool {
		var waiting int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock'
			AND query LIKE '%CREATE INDEX folders_parent_all_idx%'
			AND $1=ANY(pg_blocking_pids(pid))`, holderPID).Scan(&waiting)
		return err == nil && waiting > 0
	}, 5*time.Second, 10*time.Millisecond, "migration SQL did not wait on the held table lock")
	// The startup lock budget is 15s. A migration blocked for 16s must still
	// succeed under its separate 30s SQL budget.
	time.Sleep(16 * time.Second)
	require.NoError(t, holder.Commit())
	require.NoError(t, <-result)
	version, dirty, err = database.Version(ctx, db)
	require.NoError(t, err)
	require.Equal(t, uint(17), version)
	require.False(t, dirty)
	require.NoError(t, db.PingContext(ctx))
	require.Equal(t, baseline, db.Stats().InUse)
}
