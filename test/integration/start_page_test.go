//go:build integration

package integration

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func TestStartPageMigration(t *testing.T) {
	db, owner := legacyMigrationFixture(t, 21)
	require.NoError(t, database.Up(t.Context(), db))
	store := users.NewPostgresStore(db)
	profile, err := store.Profile(t.Context(), owner)
	require.NoError(t, err)
	require.Equal(t, "home", profile.StartPage)
	require.Equal(t, "migration@test.invalid", profile.Email)
	require.EqualValues(t, 4096, profile.QuotaBytes)
	require.True(t, profile.TOTPEnabled)
	_, err = db.ExecContext(t.Context(), "UPDATE users SET start_page='external' WHERE id=$1", owner)
	require.Error(t, err)
	require.NoError(t, store.SetStartPage(t.Context(), owner, "files"))
	require.NoError(t, database.Down(t.Context(), db))
	require.NoError(t, database.Down(t.Context(), db))
	v, dirty, err := database.Version(t.Context(), db)
	require.NoError(t, err)
	require.False(t, dirty)
	require.EqualValues(t, 21, v)
	require.NoError(t, database.Up(t.Context(), db))
	profile, err = store.Profile(t.Context(), owner)
	require.NoError(t, err)
	require.Equal(t, "home", profile.StartPage)
}

func TestStartPagePreferences(t *testing.T) {
	h := newHarness(t)
	alice, a := h.userToken(t, 4096)
	bob, b := h.userToken(t, 8192)
	check := func(token, want string) {
		t.Helper()
		status, body := h.json(t, "GET", "/api/v1/me", token, nil)
		require.Equal(t, 200, status, string(body))
		require.Equal(t, want, decodeJSON[map[string]any](t, body)["start_page"])
	}
	change := func(token string, data map[string]any, want int) {
		t.Helper()
		status, body := h.json(t, "PATCH", "/api/v1/me/preferences", token, data)
		require.Equal(t, want, status, string(body))
	}
	files := map[string]any{"start_page": "files"}
	check(a, "home")
	check(b, "home")
	change("", files, 401)
	change(a, files, 204)
	change(a, files, 204)
	for _, input := range []map[string]any{
		{}, {"start_page": nil}, {"start_page": true}, {"start_page": "/files"},
		{"start_page": "https://example.invalid"}, {"start_page": "home", "user_id": bob.ID},
	} {
		change(a, input, 400)
	}
	check(a, "files")
	check(b, "home")
	another := h.login(t, alice.Email).AccessToken
	check(another, "files")
	change(b, files, 204)
	change(another, map[string]any{"start_page": "home"}, 204)
	check(a, "home")
	check(b, "files")
}
