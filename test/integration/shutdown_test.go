//go:build integration && linux

package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

// Two otherwise sub-millisecond windows need a barrier. Build the actual
// serve command with a test-only -overlay: stall at the existing storage
// boundary until the application's own context is cancelled by SIGTERM.
// No injected errors, signal handlers, cancellation or changes to the tree.
func shutdownBarrierBuild(t *testing.T) string {
	dir := t.TempDir()
	replacements := map[string]string{}
	inject := func(name, before, after string) {
		src, err := filepath.Abs("../../internal/storage/" + name)
		require.NoError(t, err)
		b, err := os.ReadFile(src)
		require.NoError(t, err)
		require.Equal(t, 1, strings.Count(string(b), before))
		dst := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(dst, []byte(strings.Replace(string(b), before, after, 1)), 0600))
		replacements[src] = dst
	}
	inject("local.go", "return r.r.Read(p)", `n, err := r.r.Read(p)
 if n > 0 && os.Getenv("T04_BARRIER") == "copy" {
 println("T04 copy bytes read")
 <-r.ctx.Done()
 println("T04 copy cancelled")
 }
 return n, err`)
	const publish = "func (l *Local) PublishUploadStage(ctx context.Context, id UploadIdentity, f *os.File, published bool) error {"
	inject("upload_parts.go", publish, publish+`
 if os.Getenv("T04_BARRIER") == "chunk" {
 println("T04 chunk verified")
 <-ctx.Done()
 println("T04 chunk cancelled")
 }`)
	overlay, err := json.Marshal(map[string]any{"Replace": replacements})
	require.NoError(t, err)
	spec := filepath.Join(dir, "overlay.json")
	require.NoError(t, os.WriteFile(spec, overlay, 0600))
	bin := filepath.Join(dir, "app")
	out, err := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-p=2", "-overlay", spec, "-o", bin, "../../cmd/app").CombinedOutput()
	require.NoError(t, err, string(out))
	return bin
}

type shutdownApp struct {
	cmd         *exec.Cmd
	log         rc34Log
	done        chan struct{}
	addr, token string
	client      *http.Client
}

func startShutdownApp(t *testing.T, f *recoveryFixture, bin, dsn, barrier string) *shutdownApp {
	t.Helper()
	v, dirty, err := database.Version(t.Context(), f.db)
	require.NoError(t, err)
	require.False(t, dirty)
	require.EqualValues(t, 20, v)
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	q := u.Query()
	q.Set("application_name", "t04")
	u.RawQuery = q.Encode()
	cmd := exec.Command(bin, "serve")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"GOMAXPROCS=2", "APP_ADDR=127.0.0.1:0", "DATABASE_URL=" + u.String(), "STORAGE_ROOT=" + f.root,
		"JWT_SECRET=" + testJWTSecret, "UPLOAD_ROLLOUT_ENABLED=true", "UPLOAD_JOURNAL_MAX_BYTES=1073741824",
		"SHUTDOWN_TIMEOUT=1s", "T04_BARRIER=" + barrier}
	p := &shutdownApp{cmd: cmd, done: make(chan struct{}), token: rc3Session(t, f.db, f.owner).AccessToken,
		client: &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}}
	cmd.Stdout, cmd.Stderr = &p.log, &p.log
	require.NoError(t, cmd.Start())
	go func() { _ = cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = cmd.Process.Kill()
			<-p.done
		}
	})
	listen := regexp.MustCompile(`"addr":"(127\.0\.0\.1:[0-9]+)"`)
	require.Eventually(t, func() bool {
		m := listen.FindStringSubmatch(p.log.String())
		if m == nil {
			return false
		}
		p.addr = m[1]
		res, e := p.client.Get("http://" + p.addr + "/readyz")
		if e != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == 200
	}, 6*time.Second, 10*time.Millisecond, "app not ready")
	return p
}

func (p *shutdownApp) signal(t *testing.T) {
	t.Helper()
	require.NoError(t, p.cmd.Process.Signal(syscall.SIGTERM))
	// Listener closure is the witness that this process handled SIGTERM.
	require.Eventually(t, func() bool {
		c, err := net.DialTimeout("tcp", p.addr, 100*time.Millisecond)
		if err == nil {
			c.Close()
		}
		return errors.Is(err, syscall.ECONNREFUSED)
	}, 3*time.Second, 5*time.Millisecond)
}

func (p *shutdownApp) wait(t *testing.T, expired bool) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(9 * time.Second):
		t.Fatal("shutdown failed to join")
	}
	code := 0
	if expired {
		code = 1
		require.Contains(t, p.log.String(), "context deadline exceeded")
	}
	require.Equal(t, code, p.cmd.ProcessState.ExitCode())
	require.Contains(t, p.log.String(), "server and maintenance stopped")
	t.Logf("App PID %d handled SIGTERM, exit %d", p.cmd.Process.Pid, code)
}

func (p *shutdownApp) request(t *testing.T, method, path string, payload any) *http.Request {
	t.Helper()
	var body io.Reader
	ct := "application/json"
	if b, ok := payload.([]byte); ok {
		body = bytes.NewReader(b)
		ct = "application/octet-stream"
	} else if payload != nil {
		b, err := json.Marshal(payload)
		require.NoError(t, err)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, "http://"+p.addr+path, body)
	require.NoError(t, err)
	if body != nil {
		req.Header.Set("Content-Type", ct)
	}
	if strings.HasPrefix(path, "/api/") {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	return req
}

func (p *shutdownApp) call(t *testing.T, method, path string, payload any, want int) []byte {
	t.Helper()
	res, err := p.client.Do(p.request(t, method, path, payload))
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, want, res.StatusCode)
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return b
}

type shutdownFile struct {
	id   uuid.UUID
	key  string
	data []byte
}

func seedShutdownFile(t *testing.T, f *recoveryFixture, h *harness, token, name string, data []byte) shutdownFile {
	id := batchFile(t, h, token, name, string(data), "").ID
	var key string
	require.NoError(t, f.db.QueryRow("SELECT storage_key FROM files WHERE id=$1", id).Scan(&key))
	return shutdownFile{id, key, data}
}

// Inspect PostgreSQL independently of the child. Require exact agreement
// between committed journal entries, visible rows, quota and local bytes.
func shutdownState(t *testing.T, f *recoveryFixture, pending int, staged int, want ...shutdownFile) {
	t.Helper()
	var count, open, committed int
	require.NoError(t, f.db.QueryRow("SELECT count(*) FROM files").Scan(&count))
	require.Equal(t, len(want), count)
	require.NoError(t, f.db.QueryRow("SELECT count(*) FILTER(WHERE state='pending'),count(*) FILTER(WHERE state='committed') FROM upload_operations").Scan(&open, &committed))
	require.Equal(t, pending, open)
	require.Equal(t, len(want), committed)
	var total int64
	for _, file := range want {
		sum := sha256.Sum256(file.data)
		var match bool
		require.NoError(t, f.db.QueryRow(`SELECT EXISTS(SELECT FROM files f JOIN upload_operations o ON o.id=f.upload_operation_id
 WHERE f.owner_id=$1 AND f.id=$2 AND f.storage_key=$3 AND f.size=$4 AND f.sha256=$5
 AND f.folder_id IS NULL AND o.owner_id=f.owner_id AND o.file_id=f.id AND o.storage_key=f.storage_key
 AND o.state='committed' AND o.size=f.size AND o.sha256=f.sha256 AND o.reserved_bytes=0 AND o.disk_reserved_bytes IS NULL)`,
			f.owner, file.id, file.key, len(file.data), sum[:]).Scan(&match))
		require.True(t, match)
		b, err := os.ReadFile(filepath.Join(f.root, "objects", file.key))
		require.NoError(t, err)
		require.Equal(t, len(file.data), len(b))
		require.Equal(t, sum, sha256.Sum256(b))
		total += int64(len(b))
	}
	_, used, err := files.NewPostgresRepository(f.db).QuotaUsage(t.Context(), f.owner)
	require.NoError(t, err)
	require.Equal(t, total, used)
	var temps int
	require.NoError(t, filepath.WalkDir(filepath.Join(f.root, "objects", ".tmp"), func(_ string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() && d.Name() != "upload-locks" {
			temps++
		}
		return e
	}))
	require.Equal(t, staged, temps)
}

func shutdownReaders(t *testing.T, p *shutdownApp, f *recoveryFixture, want []shutdownFile) int {
	root := fmt.Sprintf("/proc/%d/fd", p.cmd.Process.Pid)
	files, err := os.ReadDir(root)
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, fd := range files {
		path, _ := os.Readlink(filepath.Join(root, fd.Name()))
		for _, file := range want {
			if path == filepath.Join(f.root, "objects", file.key) {
				seen[path] = true
			}
		}
	}
	return len(seen)
}

// Hold the actual INSERT after publication, or hold the independent
// resolver after the driver loses a successful T2 response.
func shutdownLock(t *testing.T, f *recoveryFixture, w *shutdownWire) *sql.Tx {
	t.Helper()
	if w != nil {
		select {
		case <-w.committed:
		case <-time.After(6 * time.Second):
			t.Fatal("missing T2 COMMIT acknowledgement")
		}
	}
	tx, err := f.db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	if w == nil {
		_, err = tx.Exec("LOCK TABLE files IN SHARE MODE")
		require.NoError(t, err)
	} else {
		var id uuid.UUID
		require.NoError(t, tx.QueryRow("SELECT id FROM users WHERE id=$1 FOR UPDATE", f.owner).Scan(&id))
		close(w.deliverEOF)
		// Record exactly which PostgreSQL backend is waiting for us.
		// Its COMMIT cannot occur until we release the lock after SIGTERM.
		var blocker, pid uint32
		require.NoError(t, tx.QueryRow("SELECT pg_backend_pid()").Scan(&blocker))
		require.Eventually(t, func() bool {
			return f.db.QueryRow(`SELECT pid FROM pg_stat_activity WHERE application_name='t04'
				AND query LIKE '%SELECT quota_bytes FROM users%FOR UPDATE%'
				AND $1=ANY(pg_blocking_pids(pid))`, blocker).Scan(&pid) == nil
		}, 3*time.Second, 5*time.Millisecond)
		w.resolver.Store(pid)
	}
	return tx
}

func TestShutdownSIGTERM(t *testing.T) {
	app := rc33BuildCLI(t)
	instrumented := shutdownBarrierBuild(t)
	for _, phase := range []string{"verified", "published", "resolution"} {
		t.Run("chunk_"+phase, func(t *testing.T) {
			f := newRecoveryFixture(t)
			bin, dsn, barrier := app, f.dsn, ""
			var wire *shutdownWire
			var lock *sql.Tx
			switch phase {
			case "verified":
				bin, barrier = instrumented, "chunk"
			case "resolution":
				wire = newShutdownWire(t, dsn)
				dsn = wire.dsn
			}
			p := startShutdownApp(t, f, bin, dsn, barrier)
			data := bytes.Repeat([]byte("chunk"), 12345)
			view := decodeJSON[sessionView](t, p.call(t, "POST", sessionAPI, map[string]any{"request_id": uuid.New(), "name": "chunk.bin", "size": len(data)}, 201))
			path := sessionAPI + "/" + view.ID.String()
			p.call(t, "PUT", path+"/parts/0", data, 200)
			session, err := f.repo.ReadSession(t.Context(), f.owner, view.ID)
			require.NoError(t, err)
			file := shutdownFile{session.FileID, session.StorageKey, data}
			if phase == "published" {
				lock = shutdownLock(t, f, nil)
			}
			p.call(t, "POST", path+"/finalize", nil, 202)
			switch phase {
			case "verified":
				require.Eventually(t, func() bool { return strings.Contains(p.log.String(), "T04 chunk verified") }, 4*time.Second, 5*time.Millisecond)
			case "published":
				rc33WaitBlocked(t, f.db, "t04", "%INSERT INTO files%")
			case "resolution":
				lock = shutdownLock(t, f, wire)
				shutdownState(t, f, 0, 0, file)
			}
			p.signal(t)
			if lock != nil {
				require.NoError(t, lock.Rollback())
			}
			p.wait(t, false)
			if wire != nil {
				require.True(t, wire.resolved.Load(), "resolver did not commit during shutdown")
			}
			if phase == "verified" {
				require.Contains(t, p.log.String(), "T04 chunk cancelled")
			}
			state, err := f.repo.ReadSession(t.Context(), f.owner, view.ID)
			require.NoError(t, err)
			require.Equal(t, session.FileID, state.FileID)
			require.Equal(t, session.StorageKey, state.StorageKey)
			require.EqualValues(t, len(data), state.ConfirmedBytes)
			if phase == "resolution" {
				require.Equal(t, files.UploadCommitted, state.State)
				shutdownState(t, f, 0, 0, file)
			} else {
				require.Equal(t, files.UploadPending, state.State)
				var size, disk int
				require.NoError(t, f.db.QueryRow("SELECT reserved_bytes,disk_reserved_bytes FROM upload_operations WHERE id=$1", view.ID).Scan(&size, &disk))
				require.Equal(t, len(data), size)
				require.Equal(t, size, disk)
				stage, published, _, err := f.blobs.OpenUploadStage(t.Context(), state.Identity(), true)
				require.NoError(t, err)
				got, err := io.ReadAll(stage)
				require.NoError(t, stage.Close())
				require.NoError(t, err)
				require.Equal(t, sha256.Sum256(data), sha256.Sum256(got))
				require.Equal(t, phase == "published", published)
				temps := 1
				if published {
					temps = 0
				} else {
					require.NoFileExists(t, filepath.Join(f.root, "objects", file.key))
				}
				shutdownState(t, f, 1, temps)
			}
			next := startShutdownApp(t, f, app, f.dsn, "")
			status := decodeJSON[sessionView](t, next.call(t, "GET", path, nil, 200))
			if phase == "resolution" {
				require.Equal(t, "committed", status.State)
				require.Equal(t, file.id, status.FileID)
			} else {
				// A pending journal row with the full prefix is "ready" on the wire.
				require.Equal(t, "ready", status.State)
				require.Equal(t, state.ConfirmedBytes, status.ConfirmedBytes)
				// A still-live resumable upload is explicitly finalized, not auto-replayed.
				next.call(t, "POST", path+"/finalize", nil, 202)
				require.Eventually(t, func() bool {
					s, e := f.repo.ReadSession(t.Context(), f.owner, view.ID)
					return e == nil && s.State == files.UploadCommitted
				}, 5*time.Second, 10*time.Millisecond)
			}
			final := decodeJSON[sessionView](t, next.call(t, "POST", path+"/finalize", nil, 200))
			require.Equal(t, file.id, final.FileID)
			next.signal(t)
			next.wait(t, false)
			shutdownState(t, f, 0, 0, file)
		})
	}
	for _, phase := range []string{"stream", "drain", "resolution"} {
		t.Run("copy_"+phase, func(t *testing.T) {
			f := newRecoveryFixture(t)
			seed := newDBHarness(t, f.db, f.blobs, nil, false)
			file := seedShutdownFile(t, f, seed, rc3Session(t, f.db, f.owner).AccessToken, "original.bin", bytes.Repeat([]byte("copy"), 65536))
			seed.server.Close()
			bin, dsn, barrier := app, f.dsn, ""
			var wire *shutdownWire
			var lock *sql.Tx
			switch phase {
			case "stream":
				bin, barrier = instrumented, "copy"
			case "drain":
				lock = shutdownLock(t, f, nil)
			case "resolution":
				wire = newShutdownWire(t, dsn)
				dsn = wire.dsn
			}
			p := startShutdownApp(t, f, bin, dsn, barrier)
			req := p.request(t, "POST", "/api/v1/files/"+file.id.String()+"/copy", map[string]any{"destination_id": nil})
			response := make(chan *http.Response, 1)
			go func() { res, _ := p.client.Do(req); response <- res }()
			switch phase {
			case "stream":
				require.Eventually(t, func() bool { return strings.Contains(p.log.String(), "T04 copy bytes read") }, 4*time.Second, 5*time.Millisecond)
				require.Equal(t, 1, shutdownReaders(t, p, f, []shutdownFile{file}))
			case "drain":
				rc33WaitBlocked(t, f.db, "t04", "%INSERT INTO files%")
			case "resolution":
				lock = shutdownLock(t, f, wire)
			}
			var dest shutdownFile
			dest.data = file.data
			var reserved int
			require.NoError(t, f.db.QueryRow("SELECT file_id,storage_key,reserved_bytes FROM upload_operations WHERE file_id<>$1", file.id).Scan(&dest.id, &dest.key, &reserved))
			require.NotEqual(t, file.key, dest.key)
			if phase != "resolution" {
				require.Equal(t, len(file.data), reserved)
			}
			p.signal(t)
			if lock != nil {
				require.NoError(t, lock.Rollback())
			}
			p.wait(t, phase == "stream")
			if wire != nil {
				require.True(t, wire.resolved.Load(), "resolver did not commit during shutdown")
			}
			res := <-response
			if res != nil {
				defer res.Body.Close()
			}
			want := []shutdownFile{file}
			if phase == "stream" {
				require.Contains(t, p.log.String(), "T04 copy cancelled")
				require.True(t, res == nil || res.StatusCode >= 400)
				var aborted bool
				require.NoError(t, f.db.QueryRow("SELECT state='aborted' AND reserved_bytes=0 AND cleanup_next_at IS NOT NULL FROM upload_operations WHERE file_id=$1", dest.id).Scan(&aborted))
				require.True(t, aborted)
				require.NoFileExists(t, filepath.Join(f.root, "objects", dest.key))
			} else {
				require.NotNil(t, res)
				require.Equal(t, 201, res.StatusCode)
				var dto fileJSON
				require.NoError(t, json.NewDecoder(res.Body).Decode(&dto))
				require.Equal(t, dest.id, dto.ID)
				want = append(want, dest)
			}
			shutdownState(t, f, 0, 0, want...)
			next := startShutdownApp(t, f, app, f.dsn, "")
			if phase == "stream" {
				require.Eventually(t, func() bool {
					var clean bool
					err := f.db.QueryRow("SELECT cleanup_rechecks>0 AND disk_reserved_bytes IS NULL FROM upload_operations WHERE file_id=$1", dest.id).Scan(&clean)
					return err == nil && clean
				}, 5*time.Second, 20*time.Millisecond)
			}
			next.signal(t)
			next.wait(t, false)
			shutdownState(t, f, 0, 0, want...)
		})
	}
	t.Run("zip", func(t *testing.T) { shutdownZIP(t, app) })
}

func shutdownZIP(t *testing.T, app string) {
	f := newRecoveryFixture(t)
	h := newDBHarness(t, f.db, f.blobs, nil, false)
	token := rc3Session(t, f.db, f.owner).AccessToken
	var items []archiveItem
	var originals []shutdownFile
	for i := range 3 {
		file := seedShutdownFile(t, f, h, token, fmt.Sprintf("zip-%d.bin", i), bytes.Repeat([]byte{byte(i + 1)}, 3<<20))
		originals = append(originals, file)
		items = append(items, archiveItem{"file", file.id})
	}
	h.server.Close()
	issue := func(p *shutdownApp) string {
		return decodeJSON[archiveTicket](t, p.call(t, "POST", archiveAPI, map[string]any{"items": items}, 201)).URL
	}
	p := startShutdownApp(t, f, app, f.dsn, "")
	ticket := issue(p)
	// Hold back reads after actual body bytes. A small receive window keeps
	// the archive larger than the loopback socket queues.
	slow := &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err == nil {
			err = c.(*net.TCPConn).SetReadBuffer(64 << 10)
			if err != nil {
				c.Close()
			}
		}
		return c, err
	}}}
	res, err := slow.Do(p.request(t, "GET", ticket, nil))
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, 200, res.StatusCode)
	prefix := make([]byte, 1024)
	_, err = io.ReadFull(res.Body, prefix)
	require.NoError(t, err)
	require.Equal(t, "PK\x03\x04", string(prefix[:4]))
	p.call(t, "GET", ticket, nil, 404)
	p.call(t, "GET", issue(p), nil, 503)
	readers := shutdownReaders(t, p, f, originals)
	require.GreaterOrEqual(t, readers, 2)
	t.Logf("ZIP: %d body bytes received, %d distinct readers open before signal", len(prefix), readers)
	p.signal(t)
	p.wait(t, true)
	require.Contains(t, p.log.String(), "archive stream aborted")
	tail, err := io.ReadAll(res.Body)
	require.Error(t, err)
	truncated := append(prefix, tail...)
	_, err = zip.NewReader(bytes.NewReader(truncated), int64(len(truncated)))
	require.Error(t, err)
	shutdownState(t, f, 0, 0, originals...)
	next := startShutdownApp(t, f, app, f.dsn, "")
	next.call(t, "GET", ticket, nil, 404)
	contents := archiveContents(t, next.call(t, "GET", issue(next), nil, 200))
	require.Len(t, contents, len(originals))
	for i, file := range originals {
		require.Equal(t, sha256.Sum256(file.data), sha256.Sum256([]byte(contents[fmt.Sprintf("zip-%d.bin", i)])))
	}
	next.signal(t)
	next.wait(t, false)
	shutdownState(t, f, 0, 0, originals...)
}
