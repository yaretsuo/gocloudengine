//go:build integration

package integration

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestQuotaIncludesTrash ensures a deleted file keeps consuming quota until the
// janitor physically removes it. Otherwise delete/upload cycles could fill the
// disk without ever exceeding the user's quota.
func TestQuotaIncludesTrash(t *testing.T) {
	h := newHarness(t)
	_, token := h.userToken(t, 6)

	status, body := h.upload(t, token, "first.txt", []byte("123456"), "")
	require.Equal(t, http.StatusCreated, status, string(body))
	file := decodeJSON[fileJSON](t, body)

	status, body = h.json(t, http.MethodDelete, "/api/v1/files/"+file.ID.String(), token, nil)
	require.Equal(t, http.StatusNoContent, status, string(body))

	// The row is only soft-deleted, so the space must not be reusable yet.
	status, body = h.upload(t, token, "second.txt", []byte("123456"), "")
	require.Equal(t, http.StatusRequestEntityTooLarge, status, string(body))
	require.Equal(t, "quota_exceeded", errorCode(t, body))

	// /me must report trashed bytes as used.
	status, body = h.json(t, http.MethodGet, "/api/v1/me", token, nil)
	require.Equal(t, http.StatusOK, status, string(body))
	profile := decodeJSON[struct {
		UsedBytes int64 `json:"used_bytes"`
	}](t, body)
	require.Equal(t, int64(6), profile.UsedBytes)

	// A tiny file still fits because zero bytes remain above the quota.
	status, body = h.upload(t, token, "empty.txt", nil, "")
	require.Equal(t, http.StatusCreated, status, string(body))

	// Simulate the janitor hard-deleting the first row. Quota is returned.
	_, err := h.db.Exec(`DELETE FROM files WHERE id = $1`, file.ID)
	require.NoError(t, err)

	status, body = h.upload(t, token, "third.txt", []byte("123456"), "")
	require.Equal(t, http.StatusCreated, status, string(body))
}
