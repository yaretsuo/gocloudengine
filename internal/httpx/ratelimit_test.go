package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
}

func TestRateLimiterAllowsBurstThenBlocks(t *testing.T) {
	limiter := httpx.NewRateLimiter(rate.Every(12*time.Second), 5)
	h := limiter.Middleware(okHandler())

	for i := 0; i < 5; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		req.RemoteAddr = "203.0.113.9:54321"
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusNoContent, rec.Code, "request %d", i+1)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req.RemoteAddr = "203.0.113.9:54321"
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, "12", rec.Header().Get("Retry-After"))
	require.JSONEq(t, `{"error":{"code":"rate_limited","message":"too many requests"}}`, rec.Body.String())
}

func TestRateLimiterIsPerIP(t *testing.T) {
	limiter := httpx.NewRateLimiter(rate.Every(12*time.Second), 1)
	h := limiter.Middleware(okHandler())

	first := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	first.RemoteAddr = "198.51.100.1:1000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, first)
	require.Equal(t, http.StatusNoContent, rec.Code)

	second := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	second.RemoteAddr = "198.51.100.2:1000"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, second)
	require.Equal(t, http.StatusNoContent, rec.Code, "a different IP has its own bucket")

	third := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	third.RemoteAddr = "198.51.100.1:1001"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, third)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
}

func TestRateLimiterAcceptsIPWithoutPort(t *testing.T) {
	limiter := httpx.NewRateLimiter(rate.Every(12*time.Second), 1)
	h := limiter.Middleware(okHandler())

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req.RemoteAddr = "198.51.100.3"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code)
}
