//go:build integration

package integration

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

// Unlike completionExecutor, this fault is below pgx at the pgwire transport.
// It consumes the server's COMMIT + ReadyForQuery replies and closes the socket
// WITHOUT delivering them to the driver. PostgreSQL has really committed; pgx
// receives EOF from Read. SSL is disabled only in the disposable test database.
type commitReplyDropConn struct {
	net.Conn
	commits *atomic.Int32
	dropped *atomic.Bool
	dropAt  int32
	armed   atomic.Bool
}

func (c *commitReplyDropConn) Write(p []byte) (int, error) {
	// Test config forces simple query protocol, so COMMIT is one Q frame.
	commit := len(p) >= 6 && p[0] == 'Q' && int(binary.BigEndian.Uint32(p[1:5])) == len(p)-1 &&
		strings.EqualFold(strings.TrimSpace(string(p[5:len(p)-1])), "commit")
	n, err := c.Conn.Write(p)
	if commit && err == nil && n == len(p) && c.commits.Add(1) == c.dropAt {
		c.armed.Store(true)
	}
	return n, err
}

func (c *commitReplyDropConn) Read(p []byte) (int, error) {
	if !c.armed.Swap(false) {
		return c.Conn.Read(p)
	}
	committed := false
	for {
		var header [5]byte
		if _, err := io.ReadFull(c.Conn, header[:]); err != nil {
			return 0, err
		}
		n := int(binary.BigEndian.Uint32(header[1:])) - 4
		if n < 0 || n > 1<<20 {
			return 0, fmt.Errorf("unexpected pgwire frame length %d", n)
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(c.Conn, payload); err != nil {
			return 0, err
		}
		if header[0] == 'C' && string(payload) == "COMMIT\x00" {
			committed = true
		}
		if header[0] == 'Z' {
			if !committed {
				return 0, fmt.Errorf("expected real COMMIT before dropping response")
			}
			c.dropped.Store(true)
			_ = c.Conn.Close()
			return 0, io.EOF
		}
	}
}

func TestUploadCompletionWireCommitEOF(t *testing.T) {
	for _, abort := range []bool{false, true} {
		t.Run(fmt.Sprintf("abort=%v", abort), func(t *testing.T) { testUploadWireCommitEOF(t, abort) })
	}
}

func testUploadWireCommitEOF(t *testing.T, abort bool) {
	s := stagedFixture(t)
	cfg, err := pgx.ParseConfig(testDSN)
	require.NoError(t, err)
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	var commits atomic.Int32
	var dropped atomic.Bool
	dropAt := int32(2) // preflight COMMIT followed by T2 COMMIT
	if abort {
		dropAt = 1
	} // Cancel starts directly with T3.
	cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &commitReplyDropConn{Conn: conn, commits: &commits, dropped: &dropped, dropAt: dropAt}, nil
	}
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	repo := files.NewUploadOperations(db)
	// No executor fault injection: the ordinary executor sees the driver's real
	// connection failure, then resolution acquires a fresh primary connection.
	f := s.finalizer(t, repo, s.blobs, 10*time.Second)
	if abort {
		out, err := f.Cancel(t.Context(), s.owner, s.id)
		require.True(t, dropped.Load())
		require.Error(t, err)
		require.Empty(t, out.State)
		s.check(t, files.UploadAborted, 0)
		out, err = f.Resolve(t.Context(), s.owner, s.id)
		require.NoError(t, err)
		require.Equal(t, files.UploadAborted, out.State)
		s.check(t, files.UploadAborted, 0)
		return
	}
	out, err := f.Finalize(t.Context(), s.owner, s.id, s.content)
	require.True(t, dropped.Load(), "COMMIT response must actually be suppressed on the transport")
	require.NoError(t, err)
	require.Equal(t, files.UploadCommitted, out.State)
	require.Equal(t, s.op.FileID, out.File.ID)
	s.check(t, files.UploadCommitted, 1)
}
