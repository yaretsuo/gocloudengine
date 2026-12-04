package httpx_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

func TestWriteErrorMapsApplicationErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)

	httpx.WriteError(rec, req, apperr.NotFound("file not found"))

	require.Equal(t, http.StatusNotFound, rec.Code)
	require.JSONEq(t, `{"error":{"code":"not_found","message":"file not found"}}`, rec.Body.String())
}

func TestWriteErrorHidesUnknownErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)

	httpx.WriteError(rec, req, errors.New("connection string leaked"))

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.JSONEq(t, `{"error":{"code":"internal_error","message":"internal error"}}`, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "connection string")
}

type fakeVerifier struct {
	id  uuid.UUID
	err error
}

func (f fakeVerifier) VerifyAccess(_ context.Context, _ string) (httpx.SessionIdentity, error) {
	return httpx.SessionIdentity{UserID: f.id, Role: "user"}, f.err
}

func TestRequireAuth(t *testing.T) {
	id := uuid.New()
	verifier := fakeVerifier{id: id}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := httpx.UserID(r.Context())
		require.True(t, ok)
		require.Equal(t, id, got)
		w.WriteHeader(http.StatusNoContent)
	})
	h := httpx.RequireAuth(verifier)(next)

	t.Run("missing token", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		require.Equal(t, http.StatusUnauthorized, rec.Code)
		require.Equal(t, "Bearer", rec.Header().Get("WWW-Authenticate"))
	})

	t.Run("bad token", func(t *testing.T) {
		verifier := fakeVerifier{err: errors.New("bad token")}
		h := httpx.RequireAuth(verifier)(next)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer nope")
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	t.Run("valid token", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer good")
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusNoContent, rec.Code)
	})
}

func TestDecodeJSON(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}

	newReq := func(body string) *http.Request {
		return httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	}

	t.Run("valid", func(t *testing.T) {
		var got payload
		rec := httptest.NewRecorder()
		require.NoError(t, httpx.DecodeJSON(rec, newReq(`{"name":"x"}`), &got, 1024))
		require.Equal(t, "x", got.Name)
	})

	t.Run("unknown field", func(t *testing.T) {
		var got payload
		rec := httptest.NewRecorder()
		err := httpx.DecodeJSON(rec, newReq(`{"name":"x","admin":true}`), &got, 1024)
		require.Error(t, err)
	})

	t.Run("trailing object", func(t *testing.T) {
		var got payload
		rec := httptest.NewRecorder()
		err := httpx.DecodeJSON(rec, newReq(`{"name":"x"}{"name":"y"}`), &got, 1024)
		require.Error(t, err)
	})

	t.Run("too large", func(t *testing.T) {
		var got payload
		rec := httptest.NewRecorder()
		body := `{"name":"` + strings.Repeat("x", 100) + `"}`
		err := httpx.DecodeJSON(rec, newReq(body), &got, 32)
		var ae *apperr.Error
		require.ErrorAs(t, err, &ae)
		require.Equal(t, http.StatusRequestEntityTooLarge, ae.Status)
	})
}
