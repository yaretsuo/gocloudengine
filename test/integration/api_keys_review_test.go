//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/diagnostics"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/web"
)

func TestPersonalKeyReviewMultipart(t *testing.T) {
	h := newHarness(t)
	_, jwt := h.userToken(t, 4096)
	upload := issueKey(t, h, jwt, apikey.Upload)
	both := issueKey(t, h, jwt, apikey.Upload|apikey.Read)
	const name = "private.txt"
	status, _ := h.upload(t, jwt, name, []byte("existing"), "")
	require.Equal(t, 201, status)
	status, body := h.upload(t, upload.Key, name, []byte("copy"), "")
	require.Equal(t, 201, status)
	receipt := decodeJSON[map[string]any](t, body)
	require.NotEmpty(t, receipt["id"])
	file := versionCall(t, h, jwt, "GET", "/api/v1/files/"+receipt["id"].(string), nil, 200)
	require.NotEqual(t, name, decodeJSON[fileJSON](t, file).Name)
	require.Len(t, receipt, 1, "an upload-only key should receive just the file ID")
	status, body = h.upload(t, both.Key, name, []byte("another"), "")
	require.Equal(t, 201, status)
	require.NotEmpty(t, decodeJSON[fileJSON](t, body).Name)
}

func TestPersonalKeyReviewRange(t *testing.T) {
	h := versionHarness(t, newRecoveryFixture(t))
	_, jwt := h.userToken(t, 4096)
	read := issueKey(t, h, jwt, apikey.Read)
	status, body := h.upload(t, jwt, "report.txt", []byte("old"), "")
	require.Equal(t, 201, status)
	id := decodeJSON[fileJSON](t, body).ID
	replaceContent(t, h, jwt, id, 1, "new")
	file := "/api/v1/files/" + id.String()
	for _, path := range []string{file + "/content", file + "/versions/" + id.String() + "/content"} {
		t.Run(path, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), "GET", h.server.URL+path, nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+read.Key)
			req.Header.Set("Range", "bytes=99-")
			resp, err := h.server.Client().Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, 416, resp.StatusCode)
			require.Equal(t, "bytes */3", resp.Header.Get("Content-Range"))
			require.Contains(t, resp.Header.Get("Cache-Control"), "no-store")
			require.Empty(t, resp.Header.Get("Content-Disposition"))
			require.Empty(t, resp.Header.Get("X-Content-SHA256"))
		})
	}
}

type heldKeyDownload struct {
	*httptest.ResponseRecorder
	started chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (w *heldKeyDownload) Write(b []byte) (int, error) {
	w.once.Do(func() { close(w.started); <-w.release })
	return w.ResponseRecorder.Write(b)
}

func TestPersonalKeyReviewDownloadLimit(t *testing.T) {
	h := versionHarness(t, newRecoveryFixture(t))
	_, jwt := h.userToken(t, 4096)
	a, b := issueKey(t, h, jwt, apikey.Read), issueKey(t, h, jwt, apikey.Read)
	status, body := h.upload(t, jwt, "report.txt", []byte("old"), "")
	require.Equal(t, 201, status)
	id := decodeJSON[fileJSON](t, body).ID
	replaceContent(t, h, jwt, id, 1, "new")
	file := "/api/v1/files/" + id.String()
	get := func(key, path string) *http.Request {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		return req
	}
	fetch := func(key string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.server.Config.Handler.ServeHTTP(w, get(key, file+"/versions/"+id.String()+"/content"))
		return w
	}
	func() {
		release := make(chan struct{})
		var wg sync.WaitGroup
		defer func() { close(release); wg.Wait() }()
		for range 4 {
			w := &heldKeyDownload{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), release: release}
			req := get(a.Key, file+"/content")
			wg.Go(func() { h.server.Config.Handler.ServeHTTP(w, req) })
			select {
			case <-w.started:
			case <-time.After(3 * time.Second):
				t.Fatal("stream did not start")
			}
		}
		require.Equal(t, 200, fetch(jwt).Code)
		resp := fetch(b.Key)
		require.Equal(t, 429, resp.Code)
		require.NotEmpty(t, resp.Header().Get("Retry-After"))
	}()
	require.Equal(t, 200, fetch(b.Key).Code)
}

// Exercise the production router with all optional route groups enabled.
// The expected permissions come from the independent 15-mask HTTP matrix.
func TestPersonalKeyReviewRoutes(t *testing.T) {
	f := newRecoveryFixture(t)
	sessions := sessionFixture(t, f.repo, f.blobs, resource.Defaults(), f.blobs.Capacity)
	h := newConfiguredDBHarness(t, f.db, f.blobs, nil, false, func(d *httpapi.Deps, a *auth.Service) {
		var err error
		d.Confirmations, err = administration.NewConfirmations(administration.New(d.DB), a, testJWTSecret)
		require.NoError(t, err)
		d.Metrics = diagnostics.New(d.DB, t.TempDir())
		d.Installation = &web.Installation{}
	}, sessions)
	_, jwt := h.userToken(t, 4096)
	key := issueKey(t, h, jwt, 15)
	allowed := map[string]bool{}
	for _, group := range personalKeyMatrix {
		if group.bits != 0 {
			for _, route := range strings.Fields(group.routes) {
				allowed[route] = true
			}
		}
	}
	count := 0
	id := uuid.NewString()
	err := chi.Walk(h.server.Config.Handler.(chi.Routes), func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		segments := strings.Split(pattern, "/")
		for i, s := range segments {
			switch s {
			case "{kind}":
				segments[i] = "file"
			case "{offset}":
				segments[i] = "0"
			default:
				if strings.HasPrefix(s, "{") || s == "*" {
					segments[i] = "X"
				}
			}
		}
		path := strings.Join(segments, "/")
		if path == "/api/v1/upload-sessions/" {
			path = strings.TrimSuffix(path, "/")
		}
		if rel, ok := strings.CutPrefix(path, "/api/v1"); ok && allowed[method+rel] {
			return nil
		}
		r := httptest.NewRequest(method, strings.ReplaceAll(path, "X", id), nil)
		// Separate client buckets so rate limiting cannot mask the route decision.
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:8000", 1+count/40)
		r.Header.Set("Authorization", "Bearer "+key.Key)
		w := httptest.NewRecorder()
		h.server.Config.Handler.ServeHTTP(w, r)
		require.Equal(t, 403, w.Code, "%s %s", method, pattern)
		require.Contains(t, w.Body.String(), "insufficient_permissions")
		count++
		return nil
	})
	require.NoError(t, err)
	require.Positive(t, count)
	t.Logf("verified denial on %d method/route pairs", count)
}
