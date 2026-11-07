package files

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

func TestBackendUnexpectedEOFIsLoggedAsInternalError(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	h := httpx.RequestLogger(log)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeUploadError(w, r, fmt.Errorf("journal confirmation: %w", io.ErrUnexpectedEOF))
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/files", nil))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.JSONEq(t, `{"error":{"code":"internal_error","message":"internal error"}}`, rec.Body.String())
	require.Contains(t, logs.String(), "request failed")
	require.Contains(t, logs.String(), "journal confirmation")
}
