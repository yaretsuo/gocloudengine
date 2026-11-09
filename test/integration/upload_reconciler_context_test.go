//go:build integration

package integration

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
)

// This is real PostgreSQL + pgx, not a mocked executor. An advisory gate proves
// a query on the pinned session is in flight before cancellation/completion.
func TestUploadHeartbeatQueryContextLifetime(t *testing.T) {
	for _, cancelInFlight := range []bool{true, false} {
		t.Run(map[bool]string{true: "cancel_in_flight", false: "join_before_cancel"}[cancelInFlight], func(t *testing.T) {
			s := newRecoveryFixture(t)
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			gate, err := s.db.Conn(ctx)
			require.NoError(t, err)
			// Discard these test-owned sessions even on failure; never put a
			// session with an outstanding advisory lock back into the pool.
			defer func() {
				_ = gate.Raw(func(any) error { return driver.ErrBadConn })
				_ = gate.Close()
			}()
			leader, err := s.db.Conn(ctx)
			require.NoError(t, err)
			defer func() {
				_ = leader.Raw(func(any) error { return driver.ErrBadConn })
				_ = leader.Close()
			}()
			const heldKey, gateKey = int64(0x47435560), int64(0x47435561)
			_, err = gate.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, gateKey)
			require.NoError(t, err)
			_, err = leader.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, heldKey)
			require.NoError(t, err)
			var pid int
			require.NoError(t, leader.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
			queryCtx, cancelQuery := context.WithCancel(ctx)
			defer cancelQuery()
			done := make(chan error, 1)
			go func() {
				var ignored any
				done <- leader.QueryRowContext(queryCtx, `SELECT pg_advisory_lock($1)`, gateKey).Scan(&ignored)
			}()
			require.Eventually(t, func() bool {
				var waiting bool
				return s.db.QueryRowContext(ctx, `SELECT wait_event_type='Lock' AND wait_event='advisory' FROM pg_stat_activity WHERE pid=$1`, pid).Scan(&waiting) == nil && waiting
			}, 5*time.Second, 5*time.Millisecond, "query must reach the real PostgreSQL lock barrier")
			if cancelInFlight {
				cancelQuery() // Reproduces the former normal-pass heartbeat teardown.
				select {
				case err = <-done:
					require.Error(t, err)
				case <-ctx.Done():
					t.Fatal("cancelled pgx query did not stop")
				}
				var ignored int
				err = leader.QueryRowContext(ctx, `SELECT 1`).Scan(&ignored)
				require.True(t, errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone), "cancelled pinned session must be invalid, error type=%T", err)
			}
			_, err = gate.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, gateKey)
			require.NoError(t, err)
			if !cancelInFlight {
				select {
				case err = <-done:
					require.NoError(t, err)
				case <-ctx.Done():
					t.Fatal("heartbeat did not complete after releasing gate")
				}
				cancelQuery() // Completed queries no longer watch this context.
				var unlocked bool
				require.NoError(t, leader.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1)`, heldKey).Scan(&unlocked))
				require.True(t, unlocked)
				var samePID int
				require.NoError(t, leader.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&samePID))
				require.Equal(t, pid, samePID, "same pinned session survives graceful heartbeat completion")
			}
		})
	}
}

func logFailedRecovery(t *testing.T, db *sql.DB, worker *maintenance.UploadReconciler) {
	t.Helper()
	if !t.Failed() {
		return
	}
	t.Logf("recovery metrics=%+v pool=%+v", worker.Metrics(), db.Stats())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, `WITH n AS (SELECT clock_timestamp() AS ts)
		SELECT state,count(*),count(*) FILTER(WHERE state='pending' AND GREATEST(expires_at,reconcile_next_at)<=n.ts),
		COALESCE(sum(cleanup_rechecks),0),COALESCE(sum(reconcile_failures),0)
		FROM upload_operations CROSS JOIN n GROUP BY state ORDER BY state`)
	if err != nil {
		t.Logf("recovery snapshot unavailable: error type=%T", err)
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var state string
		var count, due, rechecks, retries int64
		if err := rows.Scan(&state, &count, &due, &rechecks, &retries); err != nil {
			t.Logf("recovery snapshot scan failed: error type=%T", err)
			return
		}
		t.Logf("recovery state=%s rows=%d pending_due=%d rechecks=%d retry_failures=%d", state, count, due, rechecks, retries)
	}
	if err := rows.Err(); err != nil {
		t.Logf("recovery snapshot iteration failed: error type=%T", err)
	}
}
