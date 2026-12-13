//go:build integration && linux

package integration

import (
	"encoding/binary"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

// The App is a separate process, so put the existing lost-COMMIT fixture
// in a loopback relay. No changes to the App's database driver or resolver.
type shutdownWire struct {
	dsn                   string
	committed, deliverEOF chan struct{}
	resolver              atomic.Uint32
	resolved              atomic.Bool
}

func newShutdownWire(t *testing.T, dsn string) *shutdownWire {
	cfg, err := pgconn.ParseConfig(dsn)
	require.NoError(t, err)
	network, addr := pgconn.NetworkAddress(cfg.Host, cfg.Port)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	u.Host = ln.Addr().String()
	q := u.Query()
	q.Del("host")
	q.Del("port")
	q.Set("sslmode", "disable")
	q.Set("default_query_exec_mode", "simple_protocol")
	u.RawQuery = q.Encode()
	w := &shutdownWire{dsn: u.String(), committed: make(chan struct{}), deliverEOF: make(chan struct{})}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer client.Close()
				pg, err := net.DialTimeout(network, addr, 2*time.Second)
				if err != nil {
					return
				}
				defer pg.Close()
				wg.Go(func() { _, _ = io.Copy(pg, client); pg.Close() })
				w.forward(client, pg)
			})
		}
	})
	t.Cleanup(func() { ln.Close(); wg.Wait() })
	return w
}

func (w *shutdownWire) forward(client, pg net.Conn) {
	// In this isolated fixture T2 alone has INSERT(files) followed by
	// UPDATE(upload_operations) within the same transaction. Do not count
	// commits from the startup reconciler, T1 or session confirmations.
	var inserted, updated bool
	var pid uint32
	for {
		var h [5]byte
		if _, err := io.ReadFull(pg, h[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint32(h[1:])) - 4
		if n < 0 || n > 1<<20 {
			return
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(pg, b); err != nil {
			return
		}
		if _, err := client.Write(h[:]); err != nil {
			return
		}
		if _, err := client.Write(b); err != nil {
			return
		}
		switch h[0] {
		case 'K': // BackendKeyData. Only retain the backend PID.
			pid = binary.BigEndian.Uint32(b[:4])
		case 'C':
			if pid != 0 && pid == w.resolver.Load() && string(b) == "COMMIT\x00" {
				w.resolved.Store(true)
			}
			if string(b) == "INSERT 0 1\x00" {
				inserted = true
			}
			if inserted && string(b) == "UPDATE 1\x00" {
				updated = true
			}
		case 'Z':
			if string(b) != "T" {
				inserted, updated = false, false
				continue
			}
			if !updated {
				continue
			}
			var dropped atomic.Bool
			c := commitReplyDropConn{Conn: pg, dropped: &dropped}
			c.armed.Store(true)
			if _, err := c.Read(h[:]); err != io.EOF || !dropped.Load() {
				return
			}
			close(w.committed)
			// PostgreSQL has sent COMMIT and ReadyForQuery. Withhold EOF from
			// pgx until the independent observer has acquired the owner lock.
			select {
			case <-w.deliverEOF:
			case <-time.After(5 * time.Second):
			}
			return
		}
	}
}
