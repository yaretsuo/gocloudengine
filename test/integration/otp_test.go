//go:build integration

package integration

import (
	"net/http"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/auth"
)

// TestOTPEnrollmentIsTwoPhaseAndSessionBound covers the original 2FA bypass:
// setup must not change the active factor, confirmation must be authenticated,
// and a password-only caller must not be able to promote a secret.
func TestOTPEnrollmentIsTwoPhaseAndSessionBound(t *testing.T) {
	h := newHarness(t)
	u, token := h.userToken(t, 1<<20)

	// Unauthenticated enrollment is rejected.
	status, body := h.json(t, http.MethodPost, "/api/v1/auth/otp/setup", "", map[string]string{
		"password": testPassword,
	})
	require.Equal(t, http.StatusUnauthorized, status, string(body))

	// Setup stages a pending secret but leaves the account usable without a
	// code, i.e. abandoning enrollment does not lock the user out.
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/otp/setup", token, map[string]string{
		"password": testPassword,
	})
	require.Equal(t, http.StatusOK, status, string(body))
	setup := decodeJSON[auth.TOTPSetup](t, body)
	require.NotEmpty(t, setup.Secret)

	v := auth.NewTOTP(setup.Secret, 30*time.Second)
	code, err := v.GenerateCode()
	require.NoError(t, err)
	wrongCode := "000000"
	if code == wrongCode {
		wrongCode = "000001"
	}

	profile := h.login(t, u.Email) // no code required yet
	require.NotEmpty(t, profile.AccessToken)

	// A wrong code must not activate the pending factor.
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/otp/confirm", token, map[string]string{
		"code": wrongCode,
	})
	require.Equal(t, http.StatusUnauthorized, status, string(body))
	require.Equal(t, "invalid_otp", errorCode(t, body))

	// Confirm with a code derived from the pending secret.
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/otp/confirm", token, map[string]string{
		"code": code,
	})
	require.Equal(t, http.StatusOK, status, string(body))

	// The factor is now active: login without a code is rejected.
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"email": u.Email, "password": testPassword,
	})
	require.Equal(t, http.StatusUnauthorized, status, string(body))
	require.Equal(t, "invalid_otp", errorCode(t, body))

	// Enrollment consumed this step; it cannot be used as a login code.
	status, body = h.json(t, http.MethodGet, "/api/v1/me", profile.AccessToken, nil)
	require.Equal(t, 401, status, string(body))
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{"email": u.Email, "password": testPassword, "totp_code": code})
	require.Equal(t, 401, status, string(body))
	// A fresh step in the skew window is accepted.
	code, err = totp.GenerateCode(setup.Secret, time.Now().Add(30*time.Second))
	require.NoError(t, err)
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"email": u.Email, "password": testPassword, "totp_code": code,
	})
	require.Equal(t, http.StatusOK, status, string(body))
}
