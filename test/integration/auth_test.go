//go:build integration

package integration

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/auth"
)

func TestAuthLoginRefreshRotationAndFamilyRevocation(t *testing.T) {
	h := newHarness(t)
	u := h.createUser(t, 1<<20)
	pair := h.login(t, u.Email)

	status, body := h.json(t, http.MethodGet, "/api/v1/me", pair.AccessToken, nil)
	require.Equal(t, http.StatusOK, status, string(body))
	var profile struct {
		Email string `json:"email"`
	}
	profile = decodeJSON[struct {
		Email string `json:"email"`
	}](t, body)
	require.Equal(t, u.Email, profile.Email)

	status, body = h.json(t, http.MethodPost, "/api/v1/auth/refresh", "", map[string]string{
		"refresh_token": pair.RefreshToken,
	})
	require.Equal(t, http.StatusOK, status, string(body))
	rotated := decodeJSON[auth.TokenPair](t, body)
	require.NotEmpty(t, rotated.RefreshToken)
	require.NotEqual(t, pair.RefreshToken, rotated.RefreshToken)
	require.NotEqual(t, pair.AccessToken, rotated.AccessToken)

	// Replaying a rotated token is treated as theft and revokes the family.
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/refresh", "", map[string]string{
		"refresh_token": pair.RefreshToken,
	})
	require.Equal(t, http.StatusUnauthorized, status, string(body))
	require.Equal(t, "unauthorized", errorCode(t, body))

	status, body = h.json(t, http.MethodPost, "/api/v1/auth/refresh", "", map[string]string{
		"refresh_token": rotated.RefreshToken,
	})
	require.Equal(t, http.StatusUnauthorized, status, string(body))
}

func TestAuthLogoutIsIdempotent(t *testing.T) {
	h := newHarness(t)
	u := h.createUser(t, 1<<20)
	pair := h.login(t, u.Email)

	status, body := h.json(t, http.MethodPost, "/api/v1/auth/logout", "", map[string]string{
		"refresh_token": pair.RefreshToken,
	})
	require.Equal(t, http.StatusNoContent, status, string(body))

	status, body = h.json(t, http.MethodPost, "/api/v1/auth/logout", "", map[string]string{
		"refresh_token": pair.RefreshToken,
	})
	require.Equal(t, http.StatusNoContent, status, string(body))

	status, body = h.json(t, http.MethodPost, "/api/v1/auth/refresh", "", map[string]string{
		"refresh_token": pair.RefreshToken,
	})
	require.Equal(t, http.StatusUnauthorized, status, string(body))
}

func TestAuthRejectsMissingAndMalformedTokens(t *testing.T) {
	h := newHarness(t)

	status, body := h.json(t, http.MethodGet, "/api/v1/me", "", nil)
	require.Equal(t, http.StatusUnauthorized, status, string(body))

	status, body = h.json(t, http.MethodGet, "/api/v1/me", "not-a-jwt", nil)
	require.Equal(t, http.StatusUnauthorized, status, string(body))

	status, body = h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"email": "nobody@example.com", "password": testPassword,
	})
	require.Equal(t, http.StatusUnauthorized, status, string(body))
	require.Equal(t, "unauthorized", errorCode(t, body))
}
