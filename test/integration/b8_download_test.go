//go:build integration

package integration

import (
	"mime"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestB8NativeDownloadOwnerFamilyAndFileRevocation(t *testing.T) {
	for _, scenario := range []string{"logout", "factor_change", "deleted"} {
		t.Run(scenario, func(t *testing.T) {
			h := newHarness(t)
			owner := h.createUser(t, 1<<20)
			pair := h.login(t, owner.Email)
			_, other := h.userToken(t, 1<<20)
			status, body := h.upload(t, pair.AccessToken, "résumé.txt", []byte("native payload"), "")
			require.Equal(t, http.StatusCreated, status)
			file := decodeJSON[struct {
				ID string `json:"id"`
			}](t, body)
			issuePath := "/api/v1/files/" + file.ID + "/download-ticket"
			status, _ = h.json(t, http.MethodPost, issuePath, other, nil)
			require.Equal(t, http.StatusNotFound, status, "another owner cannot mint a capability")
			mint := func() string {
				status, body := h.json(t, http.MethodPost, issuePath, pair.AccessToken, nil)
				require.Equal(t, http.StatusCreated, status)
				return decodeJSON[struct {
					URL string `json:"url"`
				}](t, body).URL
			}
			url := mint()
			response := h.call(t, http.MethodHead, url, "", nil, "")
			require.Equal(t, 200, response.Status)
			require.Empty(t, response.Body)
			response = h.call(t, http.MethodGet, url, "", nil, "")
			require.Equal(t, 200, response.Status)
			require.Equal(t, "native payload", string(response.Body))
			_, params, err := mime.ParseMediaType(response.Header.Get("Content-Disposition"))
			require.NoError(t, err)
			require.Equal(t, "résumé.txt", params["filename"])
			require.Equal(t, "no-store", response.Header.Get("Cache-Control"))
			response = h.call(t, http.MethodGet, url, "", nil, "")
			require.Equal(t, 404, response.Status)
			url = mint()
			switch scenario {
			case "logout":
				status, _ = h.json(t, http.MethodPost, "/api/v1/auth/logout", "", map[string]string{"refresh_token": pair.RefreshToken})
				require.Equal(t, 204, status)
			case "factor_change":
				_, err := h.db.ExecContext(t.Context(), `UPDATE users SET security_version=security_version+1 WHERE id=$1`, owner.ID)
				require.NoError(t, err)
			case "deleted":
				status, _ = h.json(t, http.MethodDelete, "/api/v1/files/"+file.ID, pair.AccessToken, nil)
				require.Equal(t, 204, status)
			}
			response = h.call(t, http.MethodGet, url, "", nil, "")
			require.Equal(t, 404, response.Status)
			require.NotContains(t, string(response.Body), "native payload")
		})
	}
}
