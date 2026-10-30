package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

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
