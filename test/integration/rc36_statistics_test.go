//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const rc36Admin = "/api/v1/admin/"

type rc36StoragePage struct {
	rc35Page
	AvailableBytes  *string        `json:"available_bytes"`
	AvailableInodes *string        `json:"available_inodes"`
	Reconciler      map[string]any `json:"reconciler"`
}

func rc36Read(t *testing.T, h *harness, path, access string, status int) callResponse {
	t.Helper()
	r := h.call(t, http.MethodGet, rc36Admin+path, access, http.NoBody, "")
	require.Equal(t, status, r.Status, string(r.Body))
	if status == http.StatusOK {
		require.Equal(t, "no-store", r.Header.Get("Cache-Control"))
	}
	return r
}

func TestRC36StatisticsAuthorizationAndSecuritySummary(t *testing.T) {
	f := newRC34FixtureWithDeps(t, func(d *httpapi.Deps) {
		d.RequireReady = true
		d.UploadReady = func(ctx context.Context) error { return upload.CheckReady(ctx, d.DB) }
		d.Statistics.Version = "rc36-test"
		d.Statistics.StartedAt = time.Now().Add(-time.Minute)
		d.Statistics.Capacity = func() (resource.Capacity, error) {
			return resource.Capacity{}, errors.New("private capacity diagnostic")
		}
	})
	adminID, adminEmail := f.account(t, users.RoleAdmin, b4Secret)
	userID, userEmail := f.account(t, users.RoleUser, "")
	_, noTOTPEmail := f.account(t, users.RoleAdmin, "")
	blockedID, _ := f.account(t, users.RoleAdmin, b4Secret)
	temporaryID, _ := f.account(t, users.RoleUser, "")
	admin, _ := f.login(t, adminEmail, b4Secret)
	user, userSession := f.login(t, userEmail, "")
	noTOTP, _ := f.login(t, noTOTPEmail, "")
	_, err := f.admin.Exec(`UPDATE users SET blocked_at=now() WHERE id=$1`, blockedID)
	require.NoError(t, err)
	_, err = f.admin.Exec(`UPDATE users SET password_change_required=true WHERE id=$1`, temporaryID)
	require.NoError(t, err)
	// Model duplicate live rows in one family and every reason an apparently
	// present refresh row might be excluded by B4.
	_, err = f.admin.Exec(`INSERT INTO refresh_tokens
		(user_id,family_id,token_hash,security_version,mfa,expires_at,family_expires_at,revoked_at,user_agent)
		SELECT u.id,COALESCE(f.family,gen_random_uuid()),decode(repeat(f.label,32),'hex'),
			u.security_version+f.version_offset,f.mfa,now()+f.refresh_age,now()+f.family_age,f.revoked,'private agent'
		FROM (VALUES
			($1::uuid,$2::uuid,'01',0,false,interval '1 hour',interval '1 hour',NULL::timestamptz),
			($1,NULL,'02',0,false,interval '-1 hour',interval '1 hour',NULL),
			($1,NULL,'03',0,false,interval '1 hour',interval '-1 hour',NULL),
			($1,NULL,'04',0,false,interval '1 hour',interval '1 hour',now()),
			($1,NULL,'05',1,false,interval '1 hour',interval '1 hour',NULL),
			($1,NULL,'06',0,true,interval '1 hour',interval '1 hour',NULL),
			($3,NULL,'07',0,true,interval '1 hour',interval '1 hour',NULL),
			($4,NULL,'08',0,false,interval '1 hour',interval '1 hour',NULL)
		) AS f(owner,family,label,version_offset,mfa,refresh_age,family_age,revoked)
		JOIN users u ON u.id=f.owner`, userID, userSession.FamilyID, blockedID, temporaryID)
	require.NoError(t, err)

	for _, path := range []string{"overview", "storage", "security", "audit"} {
		t.Run(path, func(t *testing.T) {
			rc36Read(t, f.h, path, "", 401)
			rc36Read(t, f.h, path, "invalid", 401)
			rc36Read(t, f.h, path, user, 403)
			resp := rc36Read(t, f.h, path, noTOTP, 200)
			for _, secret := range []string{b4Secret, f.hash, admin, user, noTOTP, "private agent", "private capacity diagnostic"} {
				require.NotContains(t, string(resp.Body), secret)
			}
		})
	}
	resp := rc36Read(t, f.h, "overview", admin, 200)
	overview := decodeJSON[map[string]any](t, resp.Body)
	require.Equal(t, "rc36-test", overview["version"])
	require.GreaterOrEqual(t, overview["uptime_seconds"], 60.0)
	require.Equal(t, true, overview["postgresql_ready"])
	accountCounts := map[string]any{
		"total": 5.0, "admins": 3.0, "active_admins": 2.0, "blocked": 1.0,
		"total_exact": "5", "admins_exact": "3", "active_admins_exact": "2", "blocked_exact": "1",
	}
	require.Equal(t, accountCounts, overview["accounts"])
	require.NotEmpty(t, overview["runtime"].(map[string]any)["heap_objects_bytes"])
	require.NotEmpty(t, overview["db_pool"].(map[string]any)["open_connections"])
	require.Contains(t, overview["app_cgroup"], "memory_current_bytes")

	resp = rc36Read(t, f.h, "security", admin, 200)
	security := decodeJSON[map[string]map[string]any](t, resp.Body)
	accountCounts["password_change_required"] = 1.0
	accountCounts["password_change_required_exact"] = "1"
	require.Equal(t, map[string]map[string]any{
		"accounts": accountCounts,
		"totp": {
			"enabled": 2.0, "disabled": 3.0, "active_admins_disabled": 1.0,
			"enabled_exact": "2", "disabled_exact": "3", "active_admins_disabled_exact": "1",
		},
		"sessions": {
			"active_families": 3.0, "mfa_families": 1.0,
			"active_families_exact": "3", "mfa_families_exact": "1",
		},
	}, security)
	for _, identity := range []string{adminID.String(), userID.String(), adminEmail, userEmail, userSession.FamilyID.String()} {
		require.NotContains(t, string(resp.Body), identity)
	}
	sessions := rc36Read(t, f.h, "users/"+userID.String()+"/sessions", admin, 200)
	require.Len(t, decodeJSON[rc35Page](t, sessions.Body).Items, 1)
	res := decodeJSON[map[string]any](t, rc36Read(t, f.h, "storage", admin, 200).Body)
	require.Contains(t, res, "available_bytes")
	require.Nil(t, res["available_bytes"])
	require.Nil(t, res["available_inodes"])
	require.Nil(t, res["reconciler"])

	_, err = f.admin.Exec(`UPDATE schema_migrations SET dirty=true`)
	require.NoError(t, err)
	overview = decodeJSON[map[string]any](t, rc36Read(t, f.h, "overview", admin, 200).Body)
	require.Equal(t, false, overview["postgresql_ready"])
	require.Nil(t, overview["accounts"])
	rc36Read(t, f.h, "overview", user, 403)
}

func TestRC36StoragePageTrashAndA02(t *testing.T) {
	var reconciler *maintenance.UploadReconciler
	f := newRC34FixtureWithDeps(t, func(d *httpapi.Deps) {
		var err error
		reconciler, err = maintenance.NewUploadReconciler(d.DB, files.NewUploadOperations(d.DB),
			d.Storage.(*storage.Local), recoveryPolicy(), d.Log)
		require.NoError(t, err)
		d.Statistics.Reconciler = reconciler
	})
	_, email := f.account(t, users.RoleAdmin, "")
	admin, _ := f.login(t, email, "")
	owner, _ := f.account(t, users.RoleUser, "")
	other, _ := f.account(t, users.RoleUser, "")
	_, err := f.admin.Exec(`UPDATE users SET email='space-'||email,quota_bytes=CASE WHEN id=$1 THEN 9223372036854775807 ELSE -1 END
		WHERE id IN ($1,$2)`, owner, other)
	require.NoError(t, err)
	const large = int64(9007199254740993)
	_, err = f.admin.Exec(`INSERT INTO files(owner_id,name,size,mime,sha256,storage_key,deleted_at)
		VALUES($1,'live',$2,'text/plain',$3,$4,NULL),($1,'trash',13,'text/plain',$3,$5,now())`,
		owner, large, operationContent().SHA256, storage.NewKey(), storage.NewKey())
	require.NoError(t, err)

	ops := files.NewUploadOperations(f.h.db)
	reserve := func(n int64) uuid.UUID {
		t.Helper()
		id := uuid.New()
		require.NoError(t, ops.CreatePendingUpload(t.Context(), owner, id, files.UploadIntent{
			FileID: uuid.New(), StorageKey: storage.NewKey(), Name: "payload", TTL: time.Hour, ReserveBytes: n,
		}))
		return id
	}
	finalizing, aborted := reserve(31), reserve(53)
	require.NoError(t, reconciler.RunOnce(t.Context()))

	read := func(query string) rc36StoragePage {
		t.Helper()
		return decodeJSON[rc36StoragePage](t, rc36Read(t, f.h, "storage"+query, admin, 200).Body)
	}
	query := "?q=space-&role=user&blocked=false&limit=1"
	first := read(query)
	require.Len(t, first.Items, 1)
	require.NotNil(t, first.NextCursor)
	require.NotNil(t, first.AvailableBytes)
	require.NotNil(t, first.AvailableInodes)
	require.Equal(t, "84", first.Reconciler["quota_reserved_bytes"])
	require.NotEmpty(t, first.Reconciler["sampled_at"])
	second := read(query + "&cursor=" + *first.NextCursor)
	require.Len(t, second.Items, 1)
	require.Nil(t, second.NextCursor)
	require.Equal(t, first.Items[0]["id"], *first.NextCursor)
	require.Less(t, first.Items[0]["id"].(string), second.Items[0]["id"].(string))
	for _, item := range append(first.Items, second.Items...) {
		if item["id"] == owner.String() {
			require.Equal(t, "9223372036854775807", item["quota_bytes"])
			require.Equal(t, fmt.Sprint(large+13), item["used_bytes"])
			require.Equal(t, "84", item["reserved_bytes"])
		} else {
			require.Equal(t, other.String(), item["id"])
			require.Nil(t, item["quota_bytes"])
			require.Equal(t, "0", item["used_bytes"])
			require.Equal(t, "0", item["reserved_bytes"])
		}
	}
	require.NoError(t, ops.WithTx(t.Context(), owner, finalizing, func(tx *files.UploadOperationTx) error {
		_, err := tx.Finalize(operationContent())
		return err
	}))
	require.NoError(t, ops.WithTx(t.Context(), owner, aborted, func(tx *files.UploadOperationTx) error {
		_, err := tx.Abort("cancelled", false)
		return err
	}))
	after := read("?q=" + owner.String())
	require.Len(t, after.Items, 1)
	require.Equal(t, fmt.Sprint(large+13+7), after.Items[0]["used_bytes"])
	require.Equal(t, "0", after.Items[0]["reserved_bytes"])
	require.Equal(t, first.Reconciler, after.Reconciler)
	rc36Read(t, f.h, "storage?limit=101", admin, 400)
	rc36Read(t, f.h, "storage?cursor=bad", admin, 400)
}

func TestRC36AuditCursorAndFilters(t *testing.T) {
	f := newRC34Fixture(t)
	actor, email := f.account(t, users.RoleAdmin, "")
	admin, _ := f.login(t, email, "")
	target, _ := f.account(t, users.RoleUser, "")
	stamp := time.Date(2026, 8, 1, 0, 0, 0, 123456000, time.UTC)
	_, err := f.admin.Exec(`INSERT INTO admin_audit
		(id,occurred_at,source,actor_id,target_id,action,old_quota_bytes,new_quota_bytes)
		SELECT md5(i::text)::uuid,$1,'web',$2,$3,'update_user',-1,9223372036854775807 FROM generate_series(1,105) i`, stamp, actor, target)
	require.NoError(t, err)
	reset, revoke := uuid.New(), uuid.New()
	family := uuid.New()
	_, err = f.admin.Exec(`INSERT INTO admin_audit (id,occurred_at,source,actor_id,target_id,action,old_email,family_id)
		VALUES($1,$2,'web',$3,$4,'reset_password','discarded value',NULL),
		      ($5,$6,'web',$4,$3,'revoke_session',NULL,$7)`,
		reset, stamp.Add(time.Microsecond), actor, target, revoke, stamp.Add(-time.Microsecond), family)
	require.NoError(t, err)
	read := func(query string) rc35Page {
		t.Helper()
		resp := rc36Read(t, f.h, "audit?"+query, admin, 200)
		require.NotContains(t, string(resp.Body), "discarded value")
		require.NotContains(t, string(resp.Body), f.hash)
		return decodeJSON[rc35Page](t, resp.Body)
	}
	p1 := read("limit=100")
	require.Len(t, p1.Items, 100)
	require.NotNil(t, p1.NextCursor)
	p2 := read("limit=100&cursor=" + *p1.NextCursor)
	require.Len(t, p2.Items, 7)
	require.Nil(t, p2.NextCursor)
	all := append(p1.Items, p2.Items...)
	require.Equal(t, reset.String(), all[0]["operation_id"])
	require.NotContains(t, all[0], "changes")
	require.Equal(t, revoke.String(), all[106]["operation_id"])
	require.Equal(t, family.String(), all[106]["family_id"])
	last := strings.Repeat("z", 36)
	for _, e := range all[1:106] {
		id := e["operation_id"].(string)
		require.Less(t, id, last)
		require.Equal(t, stamp.Format(time.RFC3339Nano), e["occurred_at"])
		require.Equal(t, map[string]any{"old_quota_bytes": nil, "new_quota_bytes": "9223372036854775807"}, e["changes"])
		last = id
	}

	period := "&from=" + url.QueryEscape(stamp.Format(time.RFC3339Nano)) +
		"&to=" + url.QueryEscape(stamp.Add(time.Microsecond).Format(time.RFC3339Nano))
	for _, id := range []uuid.UUID{actor, target} {
		filtered := read("limit=1&action=update_user&account_id=" + id.String() + period)
		require.Equal(t, all[1:2], filtered.Items)
		require.NotNil(t, filtered.NextCursor)
	}
	require.Empty(t, read("action=reset_password"+period).Items)
	after := url.QueryEscape(stamp.Add(time.Nanosecond).Format(time.RFC3339Nano))
	require.Equal(t, all[:1], read("from="+after).Items)
	require.Equal(t, all[:1], read("operation_id="+reset.String()).Items)
	require.Empty(t, read("operation_id="+uuid.NewString()).Items)
	require.Len(t, read("").Items, 50)
	for _, invalid := range []string{"limit=0", "limit=101", "cursor=", "cursor=bad", "operation_id=bad", "account_id=bad", "action=other", "from=today",
		"from=" + stamp.Format(time.RFC3339Nano) + "&to=" + stamp.Format(time.RFC3339Nano)} {
		rc36Read(t, f.h, "audit?"+invalid, admin, 400)
	}
}
