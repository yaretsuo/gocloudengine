//go:build integration

package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

const archiveAPI = "/api/v1/archives/download-ticket"

type archiveItem struct {
	Kind string    `json:"kind"`
	ID   uuid.UUID `json:"id"`
}
type archiveTicket struct {
	URL, Filename string
	Count         int    `json:"entry_count"`
	Size          string `json:"size_exact"`
}

func archiveIssue(t *testing.T, h *harness, token string, want int, items ...archiveItem) archiveTicket {
	t.Helper()
	code, b := h.json(t, "POST", archiveAPI, token, map[string]any{"items": items})
	require.Equal(t, want, code, string(b))
	if code != 201 {
		return archiveTicket{}
	}
	ticket := decodeJSON[archiveTicket](t, b)
	require.Regexp(t, "^/dl/archives/[a-zA-Z0-9_-]{43}$", ticket.URL)
	return ticket
}
func archiveContents(t *testing.T, b []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	require.NoError(t, err)
	result := map[string]string{}
	for _, f := range z.File {
		require.Equal(t, uint16(zip.Store), f.Method)
		require.NotContains(t, result, f.Name)
		r, err := f.Open()
		require.NoError(t, err)
		data, err := io.ReadAll(r)
		require.NoError(t, err)
		require.NoError(t, r.Close())
		result[f.Name] = string(data)
	}
	return result
}

func TestArchiveEndToEnd(t *testing.T) {
	h := newHarness(t)
	_, token := h.userToken(t, 4096)
	_, other := h.userToken(t, 4096)
	folder := h.createFolder(t, token, "Проект", "")
	empty := h.createFolder(t, token, "空", folder.ID.String())
	doc := batchFile(t, h, token, "Résumé.txt", "Hello, 世界!", folder.ID.String())
	blank := batchFile(t, h, token, "empty.txt", "", "")
	sibling := h.createFolder(t, token, "Photos", "")
	a, b, c, d, e := archiveItem{"folder", folder.ID}, archiveItem{"file", doc.ID}, archiveItem{"file", blank.ID}, archiveItem{"folder", empty.ID}, archiveItem{"folder", sibling.ID}
	archiveIssue(t, h, "", 401, a)
	archiveIssue(t, h, other, 404, b)
	archiveIssue(t, h, token, 404, a, archiveItem{"folder", h.createFolder(t, other, "Private", "").ID})
	archiveIssue(t, h, token, 400, a, a)
	tooMany := make([]archiveItem, 101)
	for i := range tooMany {
		tooMany[i] = archiveItem{"file", uuid.New()}
	}
	archiveIssue(t, h, token, 413, tooMany...)
	archiveIssue(t, h, token, 400, archiveItem{"link", doc.ID})
	archiveIssue(t, h, token, 400)
	ticket := archiveIssue(t, h, token, 201, d, a, b, c, e)
	require.Equal(t, "GoCloudEngine.zip", ticket.Filename)
	require.Equal(t, 5, ticket.Count)
	require.Equal(t, "14", ticket.Size)
	require.Equal(t, 405, h.call(t, "HEAD", ticket.URL, "", nil, "").Status)
	require.Equal(t, 400, h.call(t, "GET", ticket.URL, "", strings.NewReader("bad"), "text/plain").Status)
	req, err := http.NewRequestWithContext(t.Context(), "GET", h.server.URL+ticket.URL, nil)
	require.NoError(t, err)
	req.Header.Set("Range", "bytes=0-1")
	res, err := h.server.Client().Do(req)
	require.NoError(t, err)
	res.Body.Close()
	require.Equal(t, 416, res.StatusCode)
	out := h.call(t, "GET", ticket.URL, "", nil, "")
	require.Equal(t, 200, out.Status, string(out.Body))
	require.Equal(t, "application/zip", out.Header.Get("Content-Type"))
	require.Equal(t, "no-store", out.Header.Get("Cache-Control"))
	require.Equal(t, "no-referrer", out.Header.Get("Referrer-Policy"))
	require.Contains(t, out.Header.Get("Content-Disposition"), ticket.Filename)
	require.Equal(t, map[string]string{"Проект/": "", "Проект/空/": "", "Проект/Résumé.txt": "Hello, 世界!", "empty.txt": "", "Photos/": ""}, archiveContents(t, out.Body))
	if artifact := os.Getenv("GCE_TEST_ZIP"); artifact != "" {
		require.NoError(t, os.WriteFile(artifact, out.Body, 0600))
	}
	require.Equal(t, 404, h.call(t, "GET", ticket.URL, "", nil, "").Status)
	for _, selection := range [][]archiveItem{{a}, {a, e}, {b, c}} {
		ticket = archiveIssue(t, h, token, 201, selection...)
		require.Len(t, archiveContents(t, h.call(t, "GET", ticket.URL, "", nil, "").Body), ticket.Count)
	}
}

func TestArchiveRevalidationAndLimits(t *testing.T) {
	h := newHarness(t)
	owner := h.createUser(t, 4096)
	pair := h.login(t, owner.Email)
	token := pair.AccessToken
	folder := h.createFolder(t, token, "Original", "")
	root := archiveItem{"folder", folder.ID}
	file := batchFile(t, h, token, "tiny.txt", "tiny", folder.ID.String())
	mint := func() string { return archiveIssue(t, h, token, 201, root).URL }
	url := mint()
	code, _ := h.json(t, "PATCH", "/api/v1/files/"+file.ID.String(), token, map[string]any{"name": "new.txt"})
	require.Equal(t, 200, code)
	require.Equal(t, 409, h.call(t, "GET", url, "", nil, "").Status)
	url = mint()
	code, _ = h.json(t, "POST", "/api/v1/auth/logout", "", map[string]string{"refresh_token": pair.RefreshToken})
	require.Equal(t, 204, code)
	require.Equal(t, 404, h.call(t, "GET", url, "", nil, "").Status)
	token = h.login(t, owner.Email).AccessToken
	_, err := h.db.Exec("UPDATE files SET name='AUX.txt' WHERE id=$1", file.ID)
	require.NoError(t, err)
	archiveIssue(t, h, token, 409, root)
	_, err = h.db.Exec("UPDATE files SET name='normal.txt' WHERE id=$1", file.ID)
	require.NoError(t, err)
	_, err = h.db.Exec(`INSERT INTO files(owner_id,folder_id,name,size,mime,sha256,storage_key)
 VALUES($1,$2,'oversize',$3,'text/plain',decode(repeat('00',32),'hex'),gen_random_uuid()::text)`, owner.ID, folder.ID, int64(64<<30)+1)
	require.NoError(t, err)
	archiveIssue(t, h, token, 413, root)
	_, err = h.db.Exec("DELETE FROM files WHERE folder_id=$1 AND name='oversize'", folder.ID)
	require.NoError(t, err)
	_, err = h.db.Exec("INSERT INTO folders(owner_id,parent_id,name) SELECT $1,$2,'test-'||i FROM generate_series(1,520) i", owner.ID, folder.ID)
	require.NoError(t, err)
	archiveIssue(t, h, token, 413, root)
	deep := h.createFolder(t, token, "deep", "")
	_, err = h.db.Exec(`WITH chain AS (SELECT i,gen_random_uuid() AS id FROM generate_series(1,32) i)
 INSERT INTO folders(id,owner_id,parent_id,name) SELECT id,$1,coalesce(lag(id) OVER(ORDER BY i),$2),'deep' FROM chain`, owner.ID, deep.ID)
	require.NoError(t, err)
	archiveIssue(t, h, token, 413, archiveItem{"folder", deep.ID})
	long := h.createFolder(t, token, "long", "")
	parent := long.ID
	for range 5 {
		parent = h.createFolder(t, token, strings.Repeat("x", 220), parent.String()).ID
	}
	archiveIssue(t, h, token, 413, archiveItem{"folder", long.ID})
}

type archiveProbe struct {
	storage.Storage
	opens, closed atomic.Int32
	read          func(io.Reader, []byte) (int, error)
}
type archiveBody struct {
	io.ReadSeekCloser
	probe *archiveProbe
}

func (b *archiveBody) Read(p []byte) (int, error) { return b.probe.read(b.ReadSeekCloser, p) }
func (b *archiveBody) Close() error {
	err := b.ReadSeekCloser.Close()
	b.probe.closed.Add(1)
	return err
}
func (s *archiveProbe) Open(ctx context.Context, key string) (io.ReadSeekCloser, int64, error) {
	s.opens.Add(1)
	body, n, err := s.Storage.Open(ctx, key)
	if err != nil {
		return nil, 0, err
	}
	return &archiveBody{body, s}, n, nil
}
func archiveHarness(t *testing.T, s *archiveProbe, logs io.Writer) *harness {
	return newConfiguredDBHarness(t, testDB, nil, nil, false, func(d *httpapi.Deps, _ *auth.Service) {
		s.Storage = d.Storage
		d.Storage = s
		d.Log = slog.New(slog.NewTextHandler(logs, nil))
	})
}

// Keep assertions on the test goroutine, including when a peer aborts.
type archiveResult struct {
	status int
	data   []byte
	err    error
}

func getArchive(ctx context.Context, h *harness, url string) archiveResult {
	req, err := http.NewRequestWithContext(ctx, "GET", h.server.URL+url, nil)
	if err != nil {
		return archiveResult{err: err}
	}
	res, err := h.server.Client().Do(req)
	if err != nil {
		return archiveResult{err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return archiveResult{res.StatusCode, data, err}
}

func TestArchiveSnapshotAndAdmission(t *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	var first atomic.Bool
	probe := &archiveProbe{read: func(r io.Reader, b []byte) (int, error) {
		if first.CompareAndSwap(false, true) {
			close(started)
			<-resume
		}
		return r.Read(b)
	}}
	h := archiveHarness(t, probe, io.Discard)
	owner, token := h.userToken(t, 4096)
	_, other := h.userToken(t, 4096)
	file := batchFile(t, h, token, "original.txt", "snapshot", "")
	target := h.createFolder(t, token, "target", "")
	another := h.createFolder(t, other, "empty", "")
	otherFile := batchFile(t, h, other, "other.txt", "second", another.ID.String())
	url := archiveIssue(t, h, token, 201, archiveItem{"file", file.ID}).URL
	pending := archiveIssue(t, h, other, 201, archiveItem{"folder", another.ID}).URL
	require.Zero(t, probe.opens.Load())
	result := make(chan archiveResult, 1)
	go func() { result <- getArchive(t.Context(), h, url) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("stream did not start")
	}
	require.Equal(t, 404, h.call(t, "GET", url, "", nil, "").Status)
	require.Equal(t, 503, h.call(t, "GET", pending, "", nil, "").Status)
	require.EqualValues(t, 1, probe.opens.Load())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	svc := files.NewService(files.NewPostgresRepository(h.db), database.NewTransactor(h.db), h.store, testMaxUpload, nil)
	name := "new.txt"
	_, err := svc.Update(ctx, owner.ID, file.ID, files.Update{Name: &name, MoveFolder: true, FolderID: &target.ID})
	require.NoError(t, err)
	require.NoError(t, svc.Delete(ctx, owner.ID, file.ID))
	_, err = svc.PurgeTrash(ctx, owner.ID, []files.TrashTarget{{Kind: "file", ID: file.ID}})
	require.NoError(t, err)
	_, err = maintenance.New(maintenance.NewPostgresStore(h.db), database.NewTransactor(h.db), h.store, nil, 7*24*time.Hour, nil).RunOnce(ctx)
	require.NoError(t, err)
	require.Zero(t, h.fileCount(t, owner.ID))
	close(resume)
	out := <-result
	require.NoError(t, out.err)
	require.Equal(t, 200, out.status)
	require.Equal(t, map[string]string{"original.txt": "snapshot"}, archiveContents(t, out.data))
	require.EqualValues(t, 1, probe.closed.Load())
	require.Equal(t, 200, h.call(t, "GET", pending, "", nil, "").Status)
	var key string
	require.NoError(t, h.db.QueryRow("SELECT storage_key FROM files WHERE id=$1", otherFile.ID).Scan(&key))
	url = archiveIssue(t, h, other, 201, archiveItem{"folder", another.ID}).URL
	require.NoError(t, h.store.Delete(ctx, key))
	require.Equal(t, 409, h.call(t, "GET", url, "", nil, "").Status)
}

func TestArchiveStreamFailureAndDisconnect(t *testing.T) {
	for _, mode := range []string{"read", "digest", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			logs := new(bytes.Buffer)
			var calls atomic.Int32
			blocked, resume := make(chan struct{}), make(chan struct{})
			defer func() {
				select {
				case <-resume:
				default:
					close(resume)
				}
			}()
			probe := &archiveProbe{read: func(r io.Reader, b []byte) (int, error) {
				if calls.Add(1) == 2 {
					switch mode {
					case "read":
						return 0, errors.New("private-path-must-not-log")
					case "disconnect":
						close(blocked)
						<-resume
					}
				}
				n, err := r.Read(b)
				if mode == "digest" && n > 0 {
					b[0] ^= 1
				}
				return n, err
			}}
			h := archiveHarness(t, probe, logs)
			_, token := h.userToken(t, 1<<20)
			part := strings.Repeat("x", 192<<10)
			src := batchFile(t, h, token, "private-name.txt", part, "")
			var key string
			require.NoError(t, h.db.QueryRow("SELECT storage_key FROM files WHERE id=$1", src.ID).Scan(&key))
			item := archiveItem{"file", src.ID}
			url := archiveIssue(t, h, token, 201, item).URL
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "GET", h.server.URL+url, nil)
			require.NoError(t, err)
			res, err := h.server.Client().Do(req)
			require.NoError(t, err)
			defer res.Body.Close()
			require.Equal(t, 200, res.StatusCode)
			if mode == "disconnect" {
				select {
				case <-blocked:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				cancel()
				res.Body.Close()
				other := archiveIssue(t, h, token, 201, item)
				require.Equal(t, 503, h.call(t, "GET", other.URL, "", nil, "").Status)
				require.EqualValues(t, 1, probe.opens.Load())
				require.Zero(t, probe.closed.Load())
				close(resume)
			} else {
				data, err := io.ReadAll(res.Body)
				require.Error(t, err)
				require.NotEmpty(t, data)
				require.NotContains(t, string(data), "{\"error\"")
				_, err = zip.NewReader(bytes.NewReader(data), int64(len(data)))
				require.Error(t, err)
			}
			h.server.Close()
			require.Equal(t, probe.opens.Load(), probe.closed.Load())
			for _, s := range []string{token, key, "private-name.txt", "private-path-must-not-log", strings.TrimPrefix(url, "/dl/archives/")} {
				require.NotContains(t, logs.String(), s)
			}
			require.Contains(t, logs.String(), "archive stream aborted")
		})
	}
}

// Exercise the maximum snapshot against real Local descriptors. The 129th
// file must be refused while the operation still has no source handles.
func TestArchiveDescriptorBound(t *testing.T) {
	var firstRead atomic.Int32
	probe := &archiveProbe{}
	probe.read = func(r io.Reader, b []byte) (int, error) {
		firstRead.CompareAndSwap(0, probe.opens.Load()-probe.closed.Load())
		return r.Read(b)
	}
	h := archiveHarness(t, probe, io.Discard)
	owner, token := h.userToken(t, 4096)
	folder := h.createFolder(t, token, "Folder", "")
	root := archiveItem{"folder", folder.ID}
	sum := sha256.Sum256(nil)
	add := func(i int) {
		key := storage.NewKey()
		_, err := h.store.Put(t.Context(), key, strings.NewReader(""))
		require.NoError(t, err)
		_, err = h.db.Exec("INSERT INTO files(owner_id,folder_id,name,size,mime,sha256,storage_key) VALUES($1,$2,$3,0,'text/plain',$4,$5)", owner.ID, folder.ID, fmt.Sprintf("file%d", i), sum[:], key)
		require.NoError(t, err)
	}
	for i := range 128 {
		add(i)
	}
	url := archiveIssue(t, h, token, 201, root).URL
	require.Zero(t, probe.opens.Load())
	out := h.call(t, "GET", url, "", nil, "")
	require.Equal(t, 200, out.Status)
	require.Len(t, archiveContents(t, out.Body), 129)
	require.EqualValues(t, 128, firstRead.Load())
	require.EqualValues(t, 128, probe.closed.Load())
	// Fail the very last Open and check closure of the previous 127.
	var last string
	require.NoError(t, h.db.QueryRow("SELECT storage_key FROM files WHERE folder_id=$1 ORDER BY id DESC LIMIT 1", folder.ID).Scan(&last))
	url = archiveIssue(t, h, token, 201, root).URL
	require.NoError(t, h.store.Delete(t.Context(), last))
	require.Equal(t, 409, h.call(t, "GET", url, "", nil, "").Status)
	require.EqualValues(t, 256, probe.opens.Load())
	require.EqualValues(t, 255, probe.closed.Load())
	add(128)
	archiveIssue(t, h, token, 413, root)
	require.EqualValues(t, 256, probe.opens.Load())
}

func TestArchiveConcurrentRedemptionAndCollision(t *testing.T) {
	h := newHarness(t)
	_, token := h.userToken(t, 4096)
	a := h.createFolder(t, token, "one", "")
	b := h.createFolder(t, token, "two", "")
	left := batchFile(t, h, token, "readme.txt", "left", a.ID.String())
	right := batchFile(t, h, token, "readme.txt", "right", b.ID.String())
	ticket := archiveIssue(t, h, token, 201, archiveItem{"file", left.ID}, archiveItem{"file", right.ID})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	start := make(chan struct{})
	results := make(chan archiveResult, 8)
	for range cap(results) {
		go func() { <-start; results <- getArchive(ctx, h, ticket.URL) }()
	}
	close(start)
	wins := 0
	for range cap(results) {
		out := <-results
		require.NoError(t, out.err)
		if out.status == 200 {
			wins++
			entries := archiveContents(t, out.data)
			require.ElementsMatch(t, []string{"left", "right"}, []string{entries["readme.txt"], entries["readme (2).txt"]})
		} else {
			require.Contains(t, []int{404, 503}, out.status)
		}
	}
	require.Equal(t, 1, wins)
}
