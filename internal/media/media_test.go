package media

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

type fixture struct {
	files.File
	httpx.SessionIdentity
	data    []byte
	now     time.Time
	revoked bool
	h       *Handler
	router  *chi.Mux
}

func (f *fixture) VerifyAccess(_ context.Context, token string) (httpx.SessionIdentity, error) {
	if token != "test" || f.revoked {
		return httpx.SessionIdentity{}, errors.New("invalid")
	}
	return f.SessionIdentity, nil
}
func (f *fixture) Get(_ context.Context, owner, id uuid.UUID) (files.File, error) {
	if f.OwnerID != owner || f.ID != id || f.DeletedAt != nil {
		return files.File{}, errors.New("not found")
	}
	return f.File, nil
}

type body struct{ *bytes.Reader }

func (body) Close() error { return nil }

func (f *fixture) Download(ctx context.Context, owner, id uuid.UUID) (files.Download, error) {
	file, err := f.Get(ctx, owner, id)
	return files.Download{File: file, Size: file.Size, Body: body{bytes.NewReader(f.data)}}, err
}

func setup() *fixture {
	owner := uuid.New()
	f := &fixture{File: files.File{OwnerID: owner, ID: uuid.New(), Size: 1 << 20, MIME: "video/webm", SHA256: make([]byte, 32), StorageKey: "object"},
		SessionIdentity: httpx.SessionIdentity{UserID: owner, FamilyID: uuid.New()}, data: make([]byte, 1<<20), now: time.Now(), router: chi.NewRouter()}
	f.h = New(nil, f, true)
	f.h.check = func(_ context.Context, s httpx.SessionIdentity) error {
		if f.revoked || s.FamilyID != f.FamilyID {
			return errors.New("ended")
		}
		return nil
	}
	f.h.now = func() time.Time { return f.now }
	auth := f.router.With(httpx.RequireAuth(f))
	auth.Post("/files/{id}", f.h.Issue)
	auth.Put("/media/{grant}", f.h.Renew)
	f.router.Get("/media/{grant}", f.h.Serve)
	f.router.Head("/media/{grant}", f.h.Serve)
	f.router.Delete("/media/{grant}", f.h.Revoke)
	return f
}

func (f *fixture) request(method, path string, cookie *http.Cookie, fields ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if method == "POST" || method == "PUT" {
		r.Header.Set("Authorization", "Bearer test")
	}
	for len(fields) > 0 {
		r.Header.Add(fields[0], fields[1])
		fields = fields[2:]
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	return w
}
func (f *fixture) issue(t *testing.T) (string, *http.Cookie) {
	t.Helper()
	w := f.request("POST", "/files/"+f.ID.String(), nil, "X-Content-SHA256", hex.EncodeToString(f.SHA256))
	require.Equal(t, 200, w.Code)
	var reply struct {
		ID  uuid.UUID
		TTL int
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
	require.NotEqual(t, uuid.Nil, reply.ID)
	require.Equal(t, 60, reply.TTL)
	cookie := w.Result().Cookies()[0]
	require.True(t, cookie.Secure && cookie.HttpOnly && cookie.SameSite == http.SameSiteStrictMode)
	require.Equal(t, "/api/v1/media/", cookie.Path)
	require.NotContains(t, w.Body.String(), cookie.Value)
	return "/media/" + reply.ID.String(), cookie
}

func TestIdentityAndSession(t *testing.T) {
	for label, change := range map[string]func(*fixture){
		"digest":  func(f *fixture) { f.SHA256[0]++ },
		"key":     func(f *fixture) { f.StorageKey = "other" },
		"size":    func(f *fixture) { f.Size++ },
		"mime":    func(f *fixture) { f.MIME = "text/html" },
		"trash":   func(f *fixture) { f.DeletedAt = &f.now },
		"session": func(f *fixture) { f.revoked = true },
		"account": func(f *fixture) { f.OwnerID = uuid.New() },
		"family":  func(f *fixture) { f.FamilyID = uuid.New() },
		"expiry":  func(f *fixture) { f.now = f.now.Add(lifetime) },
	} {
		t.Run(label, func(t *testing.T) {
			f := setup()
			path, cookie := f.issue(t)
			require.Equal(t, 200, f.request("HEAD", path, cookie).Code)
			change(f)
			require.Equal(t, 404, f.request("GET", path, cookie).Code)
			require.Equal(t, 404, f.request("HEAD", path, cookie).Code)
			require.NotEqual(t, 200, f.request("PUT", path, cookie).Code)
			require.Zero(t, f.h.streams)
		})
	}
}

func TestRangeBindingAndRenewal(t *testing.T) {
	f := setup()
	path, cookie := f.issue(t)
	other := setup()
	_, foreign := other.issue(t)
	for _, c := range []*http.Cookie{nil, foreign} {
		require.Equal(t, 404, f.request("HEAD", path, c).Code)
	}
	require.Equal(t, 404, f.request("GET", path, cookie, "Sec-Fetch-Site", "cross-site").Code)
	require.Equal(t, 404, f.request("GET", path, cookie, "Authorization", "Bearer test").Code)
	require.Equal(t, 404, f.request("POST", "/files/"+f.ID.String(), nil, "X-Content-SHA256", strings.Repeat("a", 64)).Code)
	for _, value := range []string{"bytes=", "bytes=--", "bytes=1-2,4-5", "bytes=10000000-", "items=0-1", "bytes=3-2", "bytes=-0"} {
		require.Equal(t, 416, f.request("GET", path, cookie, "Range", value).Code, value)
	}
	require.Equal(t, 416, f.request("GET", path, cookie, "Range", "bytes=1-2", "Range", "bytes=0-1").Code)
	for _, value := range []string{"bytes=0-3", "bytes=-4", "bytes=1048572-"} {
		w := f.request("GET", path, cookie, "Range", value)
		require.Equal(t, 206, w.Code)
		require.Equal(t, 4, w.Body.Len())
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	}
	f.now = f.now.Add(50 * time.Second)
	require.Equal(t, 200, f.request("PUT", path, cookie).Code)
	f.now = f.now.Add(20 * time.Second)
	require.Equal(t, 200, f.request("HEAD", path, cookie).Code)
	require.Equal(t, 204, f.request("DELETE", path, cookie, "X-Media-Revoke", "1").Code)
	require.Equal(t, 404, f.request("PUT", path, cookie).Code)
	require.Equal(t, 404, f.request("GET", path, cookie).Code)
	require.Empty(t, f.h.grants)
}

func TestBoundsAndLiveStream(t *testing.T) {
	f := setup()
	path, cookie := f.issue(t)
	g := f.h.grants[uuid.MustParse(strings.TrimPrefix(path, "/media/"))]
	for i := 1; i < ownerGrants; i++ {
		f.issue(t)
	}
	require.Equal(t, 429, f.request("POST", "/files/"+f.ID.String(), nil, "X-Content-SHA256", hex.EncodeToString(f.SHA256)).Code)
	for i := 0; i < ownerStreams; i++ {
		require.True(t, f.h.acquire(g))
	}
	require.Equal(t, 429, f.request("GET", path, cookie).Code)
	for i := 0; i < ownerStreams; i++ {
		f.h.release(g.session.UserID)
	}
	s := stream{bytes.NewReader(f.data), f.h, g, context.Background(), f.now}
	p := make([]byte, 128<<10)
	n, err := s.Read(p)
	require.NoError(t, err)
	require.Equal(t, 32<<10, n)
	f.revoked = true
	f.now = f.now.Add(6 * time.Second)
	_, err = s.Read(p)
	require.ErrorIs(t, err, io.ErrClosedPipe)
	f.revoked = false
	f.now = f.now.Add(lifetime)
	_, err = s.Read(p)
	require.ErrorIs(t, err, io.ErrClosedPipe)
	f.issue(t)
	require.Len(t, f.h.grants, 1)
	require.Empty(t, f.h.owners)
	t.Logf("owner peak grants=%d streams=%d read bytes=%d released streams=%d", ownerGrants, ownerStreams, n, f.h.streams)
}

// Hold authorized reads at the session check so the admission cap is tested
// independently of socket and filesystem buffering.
func TestConcurrentStreamAdmissionAndRevoke(t *testing.T) {
	f := setup()
	path, cookie := f.issue(t)
	entered := make(chan struct{}, ownerStreams+1)
	release := make(chan struct{})
	done := make(chan int, ownerStreams+1)
	f.h.check = func(context.Context, httpx.SessionIdentity) error {
		entered <- struct{}{}
		<-release
		return nil
	}
	for i := 0; i < ownerStreams; i++ {
		go func() { done <- f.request("GET", path, cookie).Code }()
	}
	for i := 0; i < ownerStreams; i++ {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("admitted stream did not reach session validation")
		}
	}
	f.h.mu.Lock()
	peak, grants := f.h.streams, len(f.h.grants)
	f.h.mu.Unlock()
	go func() { done <- f.request("GET", path, cookie).Code }()
	select {
	case code := <-done:
		require.Equal(t, 429, code)
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("excess stream reached session validation")
	}
	require.Equal(t, 204, f.request("DELETE", path, cookie, "X-Media-Revoke", "1").Code)
	close(release)
	for i := 0; i < ownerStreams; i++ {
		require.Equal(t, 404, <-done)
	}
	require.Empty(t, f.h.grants)
	require.Zero(t, f.h.streams)
	require.Equal(t, ownerStreams, peak)
	t.Logf("peak grants=%d concurrent streams=%d after revoke grants=%d streams=%d", grants, peak, len(f.h.grants), f.h.streams)
}
