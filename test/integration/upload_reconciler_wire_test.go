//go:build integration

package integration

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

// This uses the stage-5 pgwire shim, not an executor error. The server commits
// before the shim suppresses its reply and pgx actually receives transport EOF.
func TestUploadReconcilerWireCommitEOF(t *testing.T) {
	for _, phase := range []string{"expiry", "confirmation", "bookkeeping"} {
		t.Run(phase, func(t *testing.T) {
			s := newRecoveryFixture(t)
			var op files.UploadOperation
			if phase == "expiry" {
				op = s.intent(t, time.Millisecond)
				waitRecoveryExpiry(t, s.db, op.ExpiresAt)
			} else {
				op = s.aborted(t)
			}
			s.put(t, op)
			cfg, err := pgx.ParseConfig(s.dsn)
			require.NoError(t, err)
			cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
			var commits atomic.Int32
			var dropped atomic.Bool
			dropAt := int32(1)
			if phase == "bookkeeping" {
				dropAt = 2
			}
			cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
				if err != nil {
					return nil, err
				}
				return &commitReplyDropConn{Conn: conn, commits: &commits, dropped: &dropped, dropAt: dropAt}, nil
			}
			db := stdlib.OpenDB(*cfg)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			spy := &recoveryStore{UploadCleanupStorage: s.blobs}
			err = s.worker(t, files.NewUploadOperations(db), spy, recoveryPolicy()).RunOnce(t.Context())
			require.True(t, dropped.Load())
			require.Error(t, err)
			if phase == "bookkeeping" {
				require.Equal(t, int32(1), spy.calls.Load())
				s.state(t, op, files.UploadAborted, false)
			} else {
				require.Zero(t, spy.calls.Load())
				s.state(t, op, files.UploadAborted, true)
			}
			s.due(t, op.ID)
			require.NoError(t, s.worker(t, s.repo, s.blobs, recoveryPolicy()).RunOnce(t.Context()))
			s.state(t, op, files.UploadAborted, false)
		})
	}
}
