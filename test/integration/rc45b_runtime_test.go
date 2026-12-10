//go:build integration

package integration

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func TestRC45bRuntimeSample(t *testing.T) {
	var ready atomic.Bool
	ready.Store(true)
	f := newRC34FixtureWithDeps(t, func(d *httpapi.Deps) {
		d.RequireReady = true
		d.UploadReady = func(context.Context) error {
			if !ready.Load() {
				return errors.New("fixture is not ready")
			}
			return nil
		}
	})
	adminID, adminEmail := f.account(t, users.RoleAdmin, "")
	_, userEmail := f.account(t, users.RoleUser, "")
	admin, adminSession := f.login(t, adminEmail, "")
	user, _ := f.login(t, userEmail, "")
	const path = "/api/v1/admin/runtime-sample"

	check := func(token string, status int) callResponse {
		res := f.h.call(t, http.MethodGet, path, token, http.NoBody, "")
		require.Equal(t, status, res.Status, string(res.Body))
		require.Equal(t, "no-store", res.Header.Get("Cache-Control"))
		return res
	}
	check("", http.StatusUnauthorized)
	check("invalid", http.StatusUnauthorized)
	check(user, http.StatusForbidden)

	first := check(admin, http.StatusOK)
	require.Less(t, len(first.Body), 1024)
	a := decodeJSON[map[string]any](t, first.Body)
	b := decodeJSON[map[string]any](t, check(admin, http.StatusOK).Body)
	require.Regexp(t, "^[0-9a-f]{32}$", a["series_id"])
	require.Equal(t, a["series_id"], b["series_id"])
	parse := func(value any) uint64 {
		text, ok := value.(string)
		require.True(t, ok, "expected exact decimal string, got %v", value)
		parsed, err := strconv.ParseUint(text, 10, 64)
		require.NoError(t, err)
		return parsed
	}
	require.Greater(t, parse(b["sample_usec"]), parse(a["sample_usec"]))
	for _, key := range []string{"cpu_usage_usec", "memory_current_bytes", "memory_max_bytes"} {
		require.Contains(t, a, key)
		if a[key] != nil {
			parse(a[key])
		}
	}
	for _, key := range []string{"cpu_quota", "cpu_capacity"} {
		require.Contains(t, a, key)
		if a[key] != nil {
			fraction := a[key].(map[string]any)
			require.Positive(t, parse(fraction["numerator"]))
			require.Positive(t, parse(fraction["denominator"]))
		}
	}

	overview := decodeJSON[map[string]any](t, rc36Read(t, f.h, "overview", admin, http.StatusOK).Body)
	accounts := overview["accounts"].(map[string]any)
	require.Equal(t, float64(2), accounts["total"])
	require.Equal(t, "2", accounts["total_exact"])
	dbPool := overview["db_pool"].(map[string]any)
	require.EqualValues(t, dbPool["max_open_connections"], parse(dbPool["max_open_connections_exact"]))
	security := decodeJSON[map[string]any](t, rc36Read(t, f.h, "security", admin, http.StatusOK).Body)
	require.Equal(t, "2", security["totp"].(map[string]any)["disabled_exact"])

	ready.Store(false)
	check(admin, http.StatusServiceUnavailable)
	ready.Store(true)
	_, err := f.admin.Exec("UPDATE refresh_tokens SET revoked_at=now() WHERE user_id=$1 AND family_id=$2", adminID, adminSession.FamilyID)
	require.NoError(t, err)
	check(admin, http.StatusUnauthorized)
	freshAdmin, _ := f.login(t, adminEmail, "")
	_, err = f.admin.Exec("UPDATE users SET blocked_at=now() WHERE id=$1", adminID)
	require.NoError(t, err)
	check(freshAdmin, http.StatusUnauthorized)
}
