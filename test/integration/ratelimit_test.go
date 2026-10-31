//go:build integration

package integration

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoginRateLimitPerIP(t *testing.T) {
	h := newHarness(t)
	u := h.createUser(t, 1<<20)

	for i := 0; i < 5; i++ {
		status, body := h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
			"email": u.Email, "password": testPassword,
		})
		require.Equal(t, http.StatusOK, status, string(body))
	}

	status, body := h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"email": u.Email, "password": testPassword,
	})
	require.Equal(t, http.StatusTooManyRequests, status, string(body))
	require.Equal(t, "rate_limited", errorCode(t, body))
}
