package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

type fakeUserStore struct {
	byEmail map[string]users.User
}

func (f *fakeUserStore) ByEmail(_ context.Context, email string) (users.User, error) {
	u, ok := f.byEmail[email]
	if !ok {
		return users.User{}, apperr.NotFound("user not found")
	}
	return u, nil
}

func (f *fakeUserStore) UpdateOTPSecret(_ context.Context, _ uuid.UUID, _ string) error { return nil }

type fakeTokenStore struct{}

func (fakeTokenStore) WithTx(database.Querier) auth.TokenStore         { return fakeTokenStore{} }
func (fakeTokenStore) Create(context.Context, auth.RefreshToken) error { return nil }
func (fakeTokenStore) ByHashForUpdate(context.Context, []byte) (auth.RefreshToken, error) {
	return auth.RefreshToken{}, apperr.NotFound("refresh token not found")
}
func (fakeTokenStore) Revoke(context.Context, uuid.UUID, time.Time) error       { return nil }
func (fakeTokenStore) RevokeFamily(context.Context, uuid.UUID, time.Time) error { return nil }
func (fakeTokenStore) DeleteExpired(context.Context, time.Time) (int64, error)  { return 0, nil }

type fakeTransactor struct{}

func (fakeTransactor) WithTx(context.Context, func(context.Context, database.Querier) error) error {
	return nil
}

func newTestAuthService(t *testing.T, otpEnabled bool) *auth.Service {
	t.Helper()
	hash, err := users.HashPassword("correct horse battery staple")
	require.NoError(t, err)
	user := users.User{
		ID:           uuid.New(),
		Email:        "alice@example.com",
		PasswordHash: hash,
		OTPSecret:    "",
	}
	if otpEnabled {
		user.OTPSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	}
	userStore := &fakeUserStore{byEmail: map[string]users.User{user.Email: user}}
	issuer := auth.NewTokenIssuer("01234567890123456789012345678901", 15*time.Minute)
	return auth.NewService(userStore, fakeTokenStore{}, fakeTransactor{}, issuer, 30*24*time.Hour)
}

func TestLoginPageRendersWithTotpField(t *testing.T) {
	h := NewHandler(newTestAuthService(t, true))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/login?email=alice@example.com", nil)
	h.Login(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, "Sign in")
	require.Contains(t, body, "Two-factor code")
	require.Contains(t, body, `value="alice@example.com"`)
}

func TestLoginPageRendersWithoutTotpField(t *testing.T) {
	h := NewHandler(newTestAuthService(t, false))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/login?email=alice@example.com", nil)
	h.Login(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.NotContains(t, rec.Body.String(), "Two-factor code")
}

func TestIndexRendersWithoutAuth(t *testing.T) {
	h := NewHandler(newTestAuthService(t, false))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	h.Index(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"))
	require.Contains(t, rec.Body.String(), `<div id="app"`)
}

func TestStaticServesEmbeddedAsset(t *testing.T) {
	h := NewHandler(newTestAuthService(t, false))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/static/css/app.css", nil)
	h.Static(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "text/css; charset=utf-8", rec.Header().Get("Content-Type"))
	require.True(t, strings.Contains(rec.Body.String(), "--accent"))
}

func TestSetupPageRenders(t *testing.T) {
	h := NewHandler(newTestAuthService(t, false))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/settings/2fa", nil)
	h.Setup(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "Two-factor authentication")
}
