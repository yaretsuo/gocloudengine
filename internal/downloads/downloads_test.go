package downloads

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

type testFiles struct {
	owner, id uuid.UUID
	deleted   bool
	serve     http.HandlerFunc
}

func (f *testFiles) CheckDownload(_ context.Context, owner, id uuid.UUID) (int64, error) {
	if f.deleted || owner != f.owner || id != f.id {
		return 0, apperr.NotFound("file not found")
	}
	return 1, nil
}
func (f *testFiles) Download(w http.ResponseWriter, r *http.Request) {
	owner, _ := httpx.UserID(r.Context())
	id, _ := uuid.Parse(chi.URLParam(r, "id"))
	if _, err := f.CheckDownload(r.Context(), owner, id); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if f.serve != nil {
		f.serve(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="payload.bin"`)
	httpx.ServeDownload(w, r, "payload.bin", time.Time{}, bytes.NewReader([]byte("payload")))
}

func testHandler(t *testing.T) (*Handler, *testFiles, http.Handler, *bytes.Buffer) {
	t.Helper()
	f := &testFiles{owner: uuid.New(), id: uuid.New()}
	h := NewHandler(nil, f)
	now := time.Unix(1700000000, 0)
	h.now = func() time.Time { return now }
	h.grant = func(_ context.Context, raw string) (authorization, error) {
		if raw != "test-access" {
			return authorization{}, auth.ErrInvalidToken
		}
		return authorization{owner: f.owner, expires: now.Add(time.Hour), check: func(context.Context) error { return nil }}, nil
	}
	var logs bytes.Buffer
	r := chi.NewRouter()
	r.Use(httpx.RequestID, httpx.RequestLogger(slog.New(slog.NewJSONHandler(&logs, nil))), httpx.SecurityHeaders)
	r.Post("/api/v1/files/{id}/download-ticket", h.Issue)
	r.Get("/dl/{id}/{ticket}", h.Redeem)
	r.Head("/dl/{id}/{ticket}", h.Redeem)
	return h, f, r, &logs
}

func issue(t *testing.T, r http.Handler, id uuid.UUID) string {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/files/"+id.String()+"/download-ticket", nil)
	req.Header.Set("Authorization", "Bearer test-access")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var response struct {
		URL string `json:"url"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	return response.URL
}

func TestTicketHEADRangeReplayAndSafeLogs(t *testing.T) {
	_, f, r, logs := testHandler(t)
	url := issue(t, r, f.id)
	raw := strings.Split(url, "/")[3]
	head := httptest.NewRecorder()
	r.ServeHTTP(head, httptest.NewRequest(http.MethodHead, url, nil))
	require.Equal(t, 200, head.Code)
	require.Empty(t, head.Body.String())
	get := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, url+"?access_token=private-query", nil)
	req.Header.Set("Range", "bytes=1-3")
	r.ServeHTTP(get, req)
	require.Equal(t, 206, get.Code)
	require.Equal(t, "ayl", get.Body.String())
	require.Equal(t, "bytes 1-3/7", get.Header().Get("Content-Range"))
	require.Contains(t, get.Header().Get("Content-Disposition"), "attachment")
	require.Equal(t, "no-referrer", get.Header().Get("Referrer-Policy"))
	replay := httptest.NewRecorder()
	r.ServeHTTP(replay, httptest.NewRequest(http.MethodGet, url, nil))
	require.Equal(t, 404, replay.Code)
	for _, secret := range []string{raw, "test-access", "private-query"} {
		require.NotContains(t, logs.String(), secret)
	}
}

func TestTicketRejectsOwnerFileExpiryRevocationAndDeletion(t *testing.T) {
	for _, scenario := range []string{"foreign_file", "expired", "revoked", "deleted", "invalid"} {
		t.Run(scenario, func(t *testing.T) {
			h, f, r, _ := testHandler(t)
			url := issue(t, r, f.id)
			switch scenario {
			case "foreign_file":
				url = strings.Replace(url, f.id.String(), uuid.NewString(), 1)
			case "expired":
				now := h.now().Add(ticketTTL)
				h.now = func() time.Time { return now }
			case "revoked":
				for _, v := range h.items {
					v.auth.check = func(context.Context) error { return auth.ErrInvalidToken }
				}
			case "deleted":
				f.deleted = true
			case "invalid":
				url = "/dl/" + f.id.String() + "/" + strings.Repeat("A", 43)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
			require.Equal(t, 404, w.Code)
			require.NotContains(t, w.Body.String(), "payload")
		})
	}
	h, f, r, _ := testHandler(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/files/"+uuid.NewString()+"/download-ticket", nil)
	req.Header.Set("Authorization", "Bearer test-access")
	r.ServeHTTP(w, req)
	require.Equal(t, 404, w.Code)
	h.grant = func(context.Context, string) (authorization, error) {
		return authorization{owner: uuid.New(), expires: h.now().Add(time.Hour)}, nil
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/files/"+f.id.String()+"/download-ticket", nil)
	req.Header.Set("Authorization", "Bearer another-user")
	r.ServeHTTP(w, req)
	require.Equal(t, 404, w.Code)
}

func TestTicketCapacityExpiryAndAtomicConsumption(t *testing.T) {
	h, _, _, _ := testHandler(t)
	owner, file := uuid.New(), uuid.New()
	a := authorization{owner: owner, expires: h.now().Add(time.Hour)}
	var raw string
	for range maxOwnerTickets {
		var err error
		raw, err = h.mint(t.Context(), file, a)
		require.NoError(t, err)
	}
	_, err := h.mint(t.Context(), file, a)
	require.Error(t, err)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var winners atomic.Int32
	for range 30 {
		wg.Go(func() {
			<-start
			if h.lookup(raw, file, true) != nil {
				winners.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	require.EqualValues(t, 1, winners.Load())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = h.mint(ctx, file, a)
	require.ErrorIs(t, err, context.Canceled)
	for len(h.items) < maxTickets {
		a.owner = uuid.New()
		_, err = h.mint(t.Context(), file, a)
		require.NoError(t, err)
	}
	a.owner = uuid.New()
	_, err = h.mint(t.Context(), file, a)
	require.Error(t, err)
	now := h.now().Add(ticketTTL)
	h.now = func() time.Time { return now }
	a.expires = now.Add(time.Hour)
	_, err = h.mint(t.Context(), file, a)
	require.NoError(t, err)
	require.Len(t, h.items, 1)
	require.Len(t, h.owners, 1)
}

func TestTicketCannotOutliveAccessExpiry(t *testing.T) {
	for _, lifetime := range []time.Duration{time.Second, time.Hour} {
		t.Run(lifetime.String(), func(t *testing.T) {
			h, f, _, _ := testHandler(t)
			now := h.now()
			a := authorization{owner: f.owner, expires: now.Add(lifetime)}
			raw, err := h.mint(t.Context(), f.id, a)
			require.NoError(t, err)
			ticket := h.lookup(raw, f.id, false)
			require.NotNil(t, ticket)
			require.Equal(t, now.Add(min(lifetime, ticketTTL)), ticket.expires)
			now = ticket.expires
			h.now = func() time.Time { return now }
			require.Nil(t, h.lookup(raw, f.id, true), "expiry is exclusive, even for HEAD")
			require.Empty(t, h.items)
			require.Empty(t, h.owners)
			_, err = h.mint(t.Context(), f.id, authorization{owner: f.owner, expires: now})
			require.Error(t, err, "expired access cannot mint a ticket")
		})
	}
}

type zeroFile struct{ size int64 }

func (z zeroFile) ReadAt(p []byte, off int64) (int, error) {
	if off >= z.size {
		return 0, io.EOF
	}
	n := min(int64(len(p)), z.size-off)
	clear(p[:n])
	if n < int64(len(p)) {
		return int(n), io.EOF
	}
	return int(n), nil
}

type pipeListener struct {
	conn     net.Conn
	accepted bool
	closed   chan struct{}
	once     sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	if !l.accepted {
		l.accepted = true
		return l.conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *pipeListener) Addr() net.Addr { return l.conn.LocalAddr() }

func TestNativeClientCancellationReleasesStream(t *testing.T) {
	h, f, r, _ := testHandler(t)
	closed := make(chan struct{})
	f.serve = func(w http.ResponseWriter, r *http.Request) {
		defer close(closed)
		httpx.ServeDownload(w, r, "large.bin", time.Time{}, io.NewSectionReader(zeroFile{64 << 20}, 0, 64<<20))
	}
	// Real net/http over net.Pipe: deterministic cancellation, no TCP buffer
	// or sandbox socket permission needed. Chromium/TCP E2E remains separate.
	serverConn, clientConn := net.Pipe()
	listener := &pipeListener{conn: serverConn, closed: make(chan struct{})}
	server := &http.Server{Handler: r}
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }}
	client := &http.Client{Transport: transport}
	t.Cleanup(func() {
		_ = server.Close()
		_ = listener.Close()
		_ = clientConn.Close()
		transport.CloseIdleConnections()
	})
	go func() { _ = server.Serve(listener) }()
	url := issue(t, r, f.id)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://pipe"+url, nil)
	require.NoError(t, err)
	response, err := client.Do(req)
	require.NoError(t, err)
	_, err = io.ReadFull(response.Body, make([]byte, 1024))
	require.NoError(t, err)
	cancel()
	require.NoError(t, response.Body.Close())
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled native stream did not return")
	}
	require.Empty(t, h.items)
}
