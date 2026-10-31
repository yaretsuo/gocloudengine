package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/web"
)

func TestRootIsPublicWhileAPIRequiresAuth(t *testing.T) {
	router := NewRouter(Deps{
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		WebHandler: web.NewHandler(nil),
	})

	t.Run("GET / renders without a token", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `<div id="app"`)
	})

	t.Run("API routes still reject missing tokens", func(t *testing.T) {
		for _, path := range []string{"/api/v1/me", "/api/v1/files", "/api/v1/folders"} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

			require.Equal(t, http.StatusUnauthorized, rec.Code, path)
		}
	})
}

func TestSecurityHeadersIncludeCSP(t *testing.T) {
	router := NewRouter(Deps{
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		WebHandler: web.NewHandler(nil),
	})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	csp := rec.Header().Get("Content-Security-Policy")
	require.Contains(t, csp, "script-src 'self'")
	require.Contains(t, csp, "object-src 'none'")
	require.Contains(t, csp, "frame-ancestors 'none'")
	require.Contains(t, csp, "img-src 'self' data: blob:")
	require.Contains(t, csp, "frame-src 'self' blob:")
	require.Contains(t, csp, "worker-src 'self' blob:")
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
}

func TestOTPEnrollmentRequiresAuthentication(t *testing.T) {
	router := NewRouter(Deps{
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Issuer: auth.NewTokenIssuer("01234567890123456789012345678901", 15*time.Minute),
	})

	for _, path := range []string{"/api/v1/auth/otp/setup", "/api/v1/auth/otp/confirm"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, nil)
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnauthorized, rec.Code, path)
	}
}
