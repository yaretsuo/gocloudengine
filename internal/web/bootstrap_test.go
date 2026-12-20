package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

func TestBootstrapCSRFSessionBindingAndSingleUse(t *testing.T) {
	form := &bootstrapForm{cookieName: "setup", sessions: make(map[string]bootstrapSession)}
	get := func() (string, *http.Cookie) {
		rec := httptest.NewRecorder()
		token, err := form.issue(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
		require.NoError(t, err)
		cookie := rec.Result().Cookies()[0]
		require.True(t, cookie.HttpOnly)
		require.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
		return token, cookie
	}
	post := func(token string, cookie *http.Cookie) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(url.Values{"csrf": {token}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		require.NoError(t, req.ParseForm())
		return req
	}
	first, cookie := get()
	second, otherCookie := get()
	require.False(t, form.consume(post(first, otherCookie)))
	require.False(t, form.consume(post(second, cookie)))
	request := post(first, cookie)
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if form.consume(request) {
				accepted.Add(1)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, accepted.Load())
	require.False(t, form.consume(request))
	old := form.sessions[otherCookie.Value]
	old.expires = time.Now().Add(-time.Second)
	form.sessions[otherCookie.Value] = old
	require.False(t, form.consume(post(second, otherCookie)))
	for range bootstrapFormCapacity {
		get()
	}
	_, err := form.issue(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/setup", nil))
	require.Error(t, err)
	require.Len(t, form.sessions, bootstrapFormCapacity)
}

func TestBootstrapRouterRejectsUntrustedTransportAndOrigins(t *testing.T) {
	// These requests must be rejected before attempting to query a database.
	handler := (&Installation{}).BootstrapHandler("127.0.0.1:8081", "http://127.0.0.1:8080")
	for _, test := range []struct {
		name, host, origin, fetch, method, path string
		local                                   bool
		status                                  int
	}{
		{"untrusted Unix peer", "127.0.0.1:8081", "", "", "GET", "/setup", false, 403},
		{"DNS rebinding", "attacker.invalid:8081", "", "", "GET", "/setup", true, 421},
		{"wrong port", "127.0.0.1:8080", "", "", "GET", "/setup", true, 421},
		{"cross-site navigation", "127.0.0.1:8081", "", "cross-site", "GET", "/setup", true, 403},
		{"missing origin", "127.0.0.1:8081", "", "", "POST", "/setup", true, 403},
		{"null origin", "127.0.0.1:8081", "null", "", "POST", "/setup", true, 403},
		{"other port origin", "127.0.0.1:8081", "http://127.0.0.1:8080", "", "POST", "/setup", true, 403},
		{"cross-site POST", "127.0.0.1:8081", "http://127.0.0.1:8081", "cross-site", "POST", "/setup", true, 403},
		{"main API", "127.0.0.1:8081", "", "", "GET", "/api/v1/admin/users", true, 404},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(test.method, test.path, nil)
			req.Host = test.host
			if test.origin != "" {
				req.Header.Set("Origin", test.origin)
			}
			if test.fetch != "" {
				req.Header.Set("Sec-Fetch-Site", test.fetch)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("X-Forwarded-For", "127.0.0.1")
			req.Header.Set("Forwarded", "for=127.0.0.1")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req.WithContext(httpx.WithUnixPeer(req.Context(), test.local, false)))
			require.Equal(t, test.status, rec.Code)
			require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
			require.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
		})
	}
}
