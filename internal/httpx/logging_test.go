package httpx_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

func TestRequestLogsUseSafeFallbackWithoutMatchedRoute(t *testing.T) {
	for _, mode := range []string{"not found", "before matching", "without chi"} {
		t.Run(mode, func(t *testing.T) {
			var logs bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&logs, nil))
			fail := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				httpx.WriteError(w, r, errors.New("backend failure"))
			})
			var handler http.Handler
			if mode == "without chi" {
				handler = httpx.RequestID(httpx.RequestLogger(log)(fail))
			} else {
				router := chi.NewRouter()
				router.Use(httpx.RequestID, httpx.RequestLogger(log))
				if mode == "before matching" {
					router.Use(func(http.Handler) http.Handler { return fail })
				} else {
					router.NotFound(fail.ServeHTTP)
				}
				router.Get("/known", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				})
				handler = router
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/s/unmatched-secret/extra?key=query-secret", nil)
			handler.ServeHTTP(rec, req)
			require.Equal(t, http.StatusInternalServerError, rec.Code)
			require.NotContains(t, logs.String(), "unmatched-secret")
			require.NotContains(t, logs.String(), "query-secret")
			lines := bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n"))
			require.Len(t, lines, 2)
			for _, line := range lines {
				var entry map[string]any
				require.NoError(t, json.Unmarshal(line, &entry))
				require.Equal(t, "<unmatched>", entry["route"])
				require.Equal(t, rec.Header().Get("X-Request-ID"), entry["request_id"])
				require.NotEmpty(t, entry["request_id"])
			}
		})
	}
}
