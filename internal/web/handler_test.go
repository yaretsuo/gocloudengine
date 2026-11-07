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
	users.AuthStore
	byEmail map[string]users.User
}

func (f *fakeUserStore) ByEmail(_ context.Context, email string) (users.User, error) {
	u, ok := f.byEmail[email]
	if !ok {
		return users.User{}, apperr.NotFound("user not found")
	}
	return u, nil
}

func (f *fakeUserStore) ByID(_ context.Context, id uuid.UUID) (users.User, error) {
	for _, u := range f.byEmail {
		if u.ID == id {
			return u, nil
		}
	}
	return users.User{}, apperr.NotFound("user not found")
}

func (f *fakeUserStore) SetOTPSecretPending(_ context.Context, _ uuid.UUID, _ string) error {
	return nil
}

func (f *fakeUserStore) ActivateOTPSecret(_ context.Context, _ uuid.UUID, _ string) error {
	return nil
}

type fakeTokenStore struct{}

func (fakeTokenStore) WithTx(database.Querier) auth.TokenStore         { return fakeTokenStore{} }
func (fakeTokenStore) Create(context.Context, auth.RefreshToken) error { return nil }
func (fakeTokenStore) ByHashForUpdate(context.Context, []byte) (auth.RefreshToken, error) {
	return auth.RefreshToken{}, apperr.NotFound("refresh token not found")
}
func (fakeTokenStore) Revoke(context.Context, uuid.UUID, time.Time) error       { return nil }
func (fakeTokenStore) RevokeFamily(context.Context, uuid.UUID, time.Time) error { return nil }
func (fakeTokenStore) RevokeUser(context.Context, uuid.UUID, time.Time) error   { return nil }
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
	body := rec.Body.String()
	require.Contains(t, body, `id="totp-group"`)
	require.Contains(t, body, `class="hidden"`)
	require.Contains(t, body, `id="totp"`)
	require.Contains(t, body, `name="totp"`)
	require.Contains(t, body, `id="login-submit"`)
}

func TestLoginPageScriptWiresTOTPFlow(t *testing.T) {
	h := NewHandler(newTestAuthService(t, false))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/static/js/app.js", nil)
	h.Static(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, `"totp-group"`)
	require.Contains(t, body, `"Verify code"`)
	require.Contains(t, body, `totp_code: totp`)
}

func TestIndexRendersWithoutAuth(t *testing.T) {
	h := NewHandler(newTestAuthService(t, false))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	h.Index(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"))
	body := rec.Body.String()
	require.Contains(t, body, `<div id="app"`)
	require.Contains(t, body, `id="preview-modal"`)
	require.Contains(t, body, `id="preview-image"`)
	require.Contains(t, body, `id="preview-pdf-wrap"`)
	require.Contains(t, body, `id="pdf-canvas"`)
	require.Contains(t, body, `id="pdf-prev"`)
	require.Contains(t, body, `id="pdf-next"`)
	require.Contains(t, body, `id="pdf-page-info"`)
	require.Contains(t, body, `id="pdf-zoom-in"`)
	require.Contains(t, body, `id="pdf-zoom-out"`)
	require.Contains(t, body, `id="pdf-download"`)
	require.Contains(t, body, `id="preview-spinner"`)
	require.Contains(t, body, `id="preview-close"`)
	require.Contains(t, body, `max-h-[85vh]`)
	require.Contains(t, body, `max-w-[90vw]`)
	require.Contains(t, body, `rounded-full`)
	require.Contains(t, body, `/static/vendor/pdfjs/pdf.min.js`)
}

func TestAppJSWiresPreviewFlow(t *testing.T) {
	h := NewHandler(newTestAuthService(t, false))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/static/js/app.js", nil)
	h.Static(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, "function openPreview")
	require.Contains(t, body, "function closePreview")
	require.Contains(t, body, "fetchWithAuth")
	require.Contains(t, body, "URL.createObjectURL")
	require.Contains(t, body, "URL.revokeObjectURL")
	require.Contains(t, body, "application/pdf")
	require.Contains(t, body, `mime.startsWith("image/")`)
	require.Contains(t, body, "pdfjsLib")
	require.Contains(t, body, "getDocument")
	require.Contains(t, body, "pdf.worker.min.js")
	require.Contains(t, body, "isEvalSupported: false")
	require.Contains(t, body, "pdfDoc.destroy()")
	require.Contains(t, body, `"pdf-canvas"`)
	require.Contains(t, body, `"preview-pdf-wrap"`)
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

func TestStaticServesVendoredAssets(t *testing.T) {
	h := NewHandler(newTestAuthService(t, false))

	for _, path := range []string{
		"/static/vendor/tailwind.min.css",
		"/static/vendor/lucide.min.js",
		"/static/vendor/InterVariable.woff2",
		"/static/vendor/pdfjs/pdf.min.js",
		"/static/vendor/pdfjs/pdf.worker.min.js",
		"/static/js/theme-init.js",
	} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			h.Static(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			require.NotEmpty(t, rec.Body.Bytes())
		})
	}
}

func TestSetupPageRenders(t *testing.T) {
	h := NewHandler(newTestAuthService(t, false))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/settings/2fa", nil)
	h.Setup(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, "Two-factor authentication")
	require.Contains(t, body, `id="setup-form"`)
	require.Contains(t, body, `id="setup-step"`)
	require.Contains(t, body, `hidden`)
	require.Contains(t, body, `id="qr-container"`)
	require.Contains(t, body, `id="setup-confirm"`)
	require.Contains(t, body, `id="setup-confirm-error"`)
	require.Contains(t, body, "/static/vendor/tailwind.min.css")
	require.Contains(t, body, "/static/vendor/lucide.min.js")
}
