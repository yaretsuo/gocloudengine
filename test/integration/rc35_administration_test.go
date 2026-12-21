//go:build integration

package integration

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const rc35Users = "/api/v1/admin/users"
const rc35Temp = " temporary RC35 password "

func rc35Request(t *testing.T, h *harness, method, path, access, confirmation, values string) *http.Request {
	t.Helper()
	var body io.Reader = http.NoBody
	if values != "" {
		body = strings.NewReader(values)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, h.server.URL+path, body)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+access)
	if values != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if confirmation != "" {
		req.Header.Set("X-Admin-Confirmation", confirmation)
	}
	return req
}

type rc35Result struct {
	callResponse
	err error
}

func rc35Send(h *harness, req *http.Request) rc35Result {
	resp, err := h.server.Client().Do(req)
	if err != nil {
		return rc35Result{err: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return rc35Result{callResponse{resp.StatusCode, resp.Header, body}, err}
}

func rc35Async(t *testing.T, h *harness, req *http.Request) <-chan rc35Result {
	t.Helper()
	result := make(chan rc35Result, 1)
	go func() { result <- rc35Send(h, req) }()
	return result
}

func (r rc35Result) check(t *testing.T, status int, code string) callResponse {
	t.Helper()
	require.NoError(t, r.err)
	require.Equal(t, status, r.Status, string(r.Body))
	if code != "" {
		require.Equal(t, code, errorCode(t, r.Body))
	}
	return r.callResponse
}

func rc35Create(id uuid.UUID, email string, extra string) (rc34Operation, string) {
	values := `{"email":"` + email + `","temporary_password":"` + rc35Temp + `"` + extra + `}`
	return rc34Operation{Action: administration.ActionCreateUser, TargetID: id, Values: json.RawMessage(values)},
		`{"target_id":"` + id.String() + `",` + values[1:]
}

func rc35Issue(t *testing.T, f *rc34Fixture, session httpx.SessionIdentity, op rc34Operation) string {
	t.Helper()
	// Each action needs its own confirmation. Rewind only the fixture actor's
	// OTP replay marker between independent cases to avoid waiting for a new step.
	_, err := f.admin.Exec(`UPDATE users SET otp_last_step=NULL WHERE id=$1`, session.UserID)
	require.NoError(t, err)
	confirmation, err := f.confirmations.Reauthenticate(t.Context(), session, testPassword, b4Code(t, b4Secret, 0), op.parse(t))
	require.NoError(t, err)
	return confirmation.Token
}

type rc35Page struct {
	Items      []map[string]any `json:"items"`
	NextCursor *string          `json:"next_cursor"`
}

func TestRC35AdminRoutesAuthorizationAndFileIsolation(t *testing.T) {
	f := newRC34Fixture(t)
	target, email := f.account(t, users.RoleUser, "")
	user, session := f.login(t, email, "")
	_, email = f.account(t, users.RoleAdmin, "")
	admin, _ := f.login(t, email, "")
	path := rc35Users + "/" + target.String()
	for _, route := range []struct{ method, path string }{
		{"GET", rc35Users}, {"POST", rc35Users}, {"GET", path}, {"PATCH", path},
		{"POST", path + "/reset-password"}, {"GET", path + "/sessions"},
		{"DELETE", path + "/sessions"}, {"DELETE", path + "/sessions/" + session.FamilyID.String()},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			rc35Send(f.h, rc35Request(t, f.h, route.method, route.path, "", "", "")).check(t, 401, "unauthorized")
			rc35Send(f.h, rc35Request(t, f.h, route.method, route.path, "invalid", "", "")).check(t, 401, "unauthorized")
			rc35Send(f.h, rc35Request(t, f.h, route.method, route.path, user, "", "")).check(t, 403, "forbidden")
			status, code := 409, "invalid_confirmation"
			if route.method == "GET" {
				status, code = 200, ""
			}
			rc35Send(f.h, rc35Request(t, f.h, route.method, route.path, admin, "", "")).check(t, status, code)
		})
	}

	status, body := f.h.upload(t, user, "private.txt", []byte("owner only"), "")
	require.Equal(t, http.StatusCreated, status, string(body))
	filePath := "/api/v1/files/" + decodeJSON[fileJSON](t, body).ID.String()
	for _, route := range []struct{ method, suffix string }{
		{"GET", ""}, {"GET", "/content"}, {"HEAD", "/content"}, {"POST", "/download-ticket"}, {"DELETE", ""},
	} {
		status, _ := f.h.json(t, route.method, filePath+route.suffix, admin, nil)
		require.Equal(t, http.StatusNotFound, status)
	}
	status, body = f.h.json(t, http.MethodGet, filePath+"/content", user, nil)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "owner only", string(body))
}

func TestRC35AdminDirectoryAndPagination(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, "")
	admin, _ := f.login(t, email, "")
	_, err := f.admin.Exec(`INSERT INTO users (email,password_hash,role,blocked_at,otp_secret)
		SELECT 'unit_'||i||'@directory.test',$1,CASE WHEN i%2=0 THEN 'admin' ELSE 'user' END,
		       CASE WHEN i%3=0 THEN now() END,$2 FROM generate_series(1,103) i
		UNION ALL SELECT 'unit-other@directory.test',$1,'user',NULL,$2`, f.hash, b4Secret)
	require.NoError(t, err)

	list := func(query string, limit int) rc35Page {
		t.Helper()
		response := rc35Send(f.h, rc35Request(t, f.h, "GET", rc35Users+query, admin, "", "")).check(t, 200, "")
		require.Equal(t, "no-store", response.Header.Get("Cache-Control"))
		require.NotContains(t, string(response.Body), f.hash)
		require.NotContains(t, string(response.Body), b4Secret)
		p := decodeJSON[rc35Page](t, response.Body)
		require.Len(t, p.Items, limit)
		return p
	}
	query := "?q=UNIT_&limit=100"
	first := list(query, 100)
	require.NotNil(t, first.NextCursor)
	require.Equal(t, first.Items[99]["id"], *first.NextCursor)
	second := list(query+"&cursor="+*first.NextCursor, 3)
	require.Nil(t, second.NextCursor)
	last := ""
	for _, u := range append(first.Items, second.Items...) {
		require.Len(t, u, 8)
		require.True(t, u["totp_enabled"].(bool))
		id := u["id"].(string)
		require.Greater(t, id, last)
		last = id
	}
	filtered := list("?q=unit_&role=admin&blocked=true", 17)
	for _, u := range filtered.Items {
		require.Equal(t, "admin", u["role"])
		require.NotNil(t, u["blocked_at"])
	}
	list("?q=missing-directory-account", 0)
	detail := rc35Send(f.h, rc35Request(t, f.h, "GET", rc35Users+"/"+last, admin, "", "")).check(t, 200, "")
	require.Equal(t, second.Items[2], decodeJSON[map[string]any](t, detail.Body))
	for _, invalid := range []string{"?limit=101", "?limit=0", "?limit=", "?cursor=bad", "?role=root", "?blocked=perhaps"} {
		rc35Send(f.h, rc35Request(t, f.h, "GET", rc35Users+invalid, admin, "", "")).check(t, 400, "validation_error")
	}
	rc35Send(f.h, rc35Request(t, f.h, "GET", rc35Users+"/"+uuid.NewString(), admin, "", "")).check(t, 404, "not_found")
}

func TestRC35AdminWritesQuotaAndConfirmation(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	access, session := f.login(t, email, b4Secret)
	ctx := t.Context()
	target := uuid.New()
	path := rc35Users + "/" + target.String()
	op, create := rc35Create(target, " New.User@Example.test ", "")
	code := b4Code(t, b4Secret, 30*time.Second)
	confirmation := f.issue(t, access, code, op).Token
	call := func(method, path, token, body string) rc35Result {
		t.Helper()
		return rc35Send(f.h, rc35Request(t, f.h, method, path, access, token, body))
	}
	call("POST", rc35Users, "", create).check(t, 409, "invalid_confirmation")
	call("POST", rc35Users, strings.Repeat("x", 43), create).check(t, 409, "invalid_confirmation")
	call("POST", rc35Users, confirmation, strings.Replace(create, rc35Temp, strings.TrimSpace(rc35Temp), 1)).check(t, 409, "invalid_confirmation")
	call("POST", rc35Users, confirmation, strings.Replace(create, target.String(), uuid.NewString(), 1)).check(t, 409, "invalid_confirmation")
	call("POST", rc35Users, confirmation, create[:len(create)-1]+`,"role":"admin","role":"user"}`).check(t, 400, "validation_error")
	call("POST", rc35Users, confirmation, create[:len(create)-1]+`,"password_hash":"injected"}`).check(t, 400, "validation_error")
	created := call("POST", rc35Users, confirmation, create).check(t, 201, "")
	require.Equal(t, path, created.Header.Get("Location"))
	account := decodeJSON[map[string]any](t, created.Body)
	require.Equal(t, target.String(), account["id"])
	require.Equal(t, "new.user@example.test", account["email"])
	require.Equal(t, "user", account["role"])
	require.Equal(t, "1073741824", account["quota_bytes"])
	require.Equal(t, true, account["password_change_required"])
	call("POST", rc35Users, confirmation, create).check(t, 409, "invalid_confirmation")
	status, response := f.h.json(t, "POST", "/api/v1/auth/login", "", map[string]string{
		"email": "new.user@example.test", "password": rc35Temp,
	})
	require.Equal(t, 403, status)
	rc32CheckNoTokens(t, response, "password_change_required")

	patch := rc34Update(target, `{"email":"replacement@example.test","role":"admin","blocked":true}`)
	token := rc35Issue(t, f, session, patch)
	call("PATCH", path, token, `{"email":"replacement@example.test","role":"admin","blocked":true,"security_version":0}`).check(t, 400, "validation_error")
	call("PATCH", path, token, `{"email":"replacement@example.test","role":"admin","blocked":false}`).check(t, 409, "invalid_confirmation")
	digest := sha256.Sum256([]byte(token))
	_, err := f.admin.Exec(`UPDATE admin_confirmations SET expires_at=clock_timestamp()-interval '1 second' WHERE token_hash=$1`, digest[:])
	require.NoError(t, err)
	call("PATCH", path, token, string(patch.Values)).check(t, 409, "invalid_confirmation")
	token = rc35Issue(t, f, session, patch)
	patched := call("PATCH", path, token, string(patch.Values)).check(t, 200, "")
	account = decodeJSON[map[string]any](t, patched.Body)
	require.Equal(t, "replacement@example.test", account["email"])
	require.Equal(t, "admin", account["role"])
	require.NotNil(t, account["blocked_at"])
	require.Equal(t, "1073741824", account["quota_bytes"])
	call("PATCH", path, token, string(patch.Values)).check(t, 409, "invalid_confirmation")

	for _, tc := range []struct {
		name, input string
		want        any
		stored      int64
	}{
		{"null", "null", nil, -1}, {"zero", `"0"`, "0", 0},
		{"max", `"9223372036854775807"`, "9223372036854775807", 9223372036854775807},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.New()
			op, body := rc35Create(id, tc.name+"@quota.test", `,"quota_bytes":`+tc.input)
			confirmation := rc35Issue(t, f, session, op)
			result := call("POST", rc35Users, confirmation, body).check(t, 201, "")
			require.Equal(t, tc.want, decodeJSON[map[string]any](t, result.Body)["quota_bytes"])

			edit := rc34Update(target, `{"blocked":false,"quota_bytes":`+tc.input+`}`)
			confirmation = rc35Issue(t, f, session, edit)
			result = call("PATCH", path, confirmation, string(edit.Values)).check(t, 200, "")
			detail := decodeJSON[map[string]any](t, result.Body)
			require.Equal(t, tc.want, detail["quota_bytes"])
			require.Nil(t, detail["blocked_at"])
			for _, user := range []uuid.UUID{id, target} {
				var quota int64
				require.NoError(t, f.admin.QueryRow(`SELECT quota_bytes FROM users WHERE id=$1`, user).Scan(&quota))
				require.Equal(t, tc.stored, quota)
			}
		})
	}
	_, overflow := rc35Create(uuid.New(), "overflow@quota.test", `,"quota_bytes":"9223372036854775808"`)
	call("POST", rc35Users, strings.Repeat("x", 43), overflow).check(t, 400, "validation_error")
	call("PATCH", path, strings.Repeat("x", 43), `{"quota_bytes":"9223372036854775808"}`).check(t, 400, "validation_error")
	call("PATCH", path, strings.Repeat("x", 43), `{"quota_bytes":0}`).check(t, 400, "validation_error")
	var auditID, actorID uuid.UUID
	var event, source, fullAudit string
	require.NoError(t, f.admin.QueryRow(`SELECT id,actor_id,action,source FROM admin_audit
		WHERE target_id=$1 AND action='create_user'`, target).Scan(&auditID, &actorID, &event, &source))
	require.NotEqual(t, target, auditID)
	require.Equal(t, session.UserID, actorID)
	require.Equal(t, "create_user", event)
	require.Equal(t, "web", source)
	var auditFields bool
	require.NoError(t, f.admin.QueryRow(`SELECT EXISTS (SELECT FROM admin_audit WHERE target_id=$1
		AND old_email='new.user@example.test' AND new_email='replacement@example.test'
		AND old_role='user' AND new_role='admin' AND NOT old_blocked AND new_blocked
		AND old_quota_bytes IS NULL AND new_quota_bytes IS NULL)`, target).Scan(&auditFields))
	require.True(t, auditFields)
	require.NoError(t, f.admin.QueryRow(`SELECT jsonb_agg(to_jsonb(a))::text FROM admin_audit a`).Scan(&fullAudit))
	saved, err := users.NewPostgresStore(f.admin).ByID(ctx, target)
	require.NoError(t, err)
	for _, secret := range []string{rc35Temp, testPassword, code, access, confirmation, saved.PasswordHash, f.hash, b4Secret} {
		require.NotContains(t, fullAudit+f.log.String()+string(created.Body)+string(patched.Body), secret)
	}
}

func TestRC35AdminResetPreservesTOTPAndReplay(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	access, actor := f.login(t, email, b4Secret)
	target, targetEmail := f.account(t, users.RoleUser, b4Secret)
	used := b4Code(t, b4Secret, 0)
	pair, err := f.auth.Login(t.Context(), targetEmail, testPassword, used, "private user agent")
	require.NoError(t, err)
	store := users.NewPostgresStore(f.admin)
	before, err := store.ByID(t.Context(), target)
	require.NoError(t, err)
	op := rc34Operation{Action: administration.ActionResetPassword, TargetID: target,
		Values: json.RawMessage(`{"temporary_password":"` + rc35Temp + `"}`)}
	path := rc35Users + "/" + target.String() + "/reset-password"
	token := rc35Issue(t, f, actor, op)
	rc35Send(f.h, rc35Request(t, f.h, "POST", path, access, token, string(op.Values))).check(t, 204, "")

	after, err := store.ByID(t.Context(), target)
	require.NoError(t, err)
	require.NotNil(t, before.OTPLastStep)
	require.Equal(t, before.OTPLastStep, after.OTPLastStep)
	require.Equal(t, b4Secret, after.OTPSecret)
	require.True(t, after.PasswordChangeRequired)
	require.Equal(t, before.SecurityVersion+1, after.SecurityVersion)
	_, err = f.verifier.VerifyAccess(t.Context(), pair.AccessToken)
	require.ErrorIs(t, err, auth.ErrInvalidToken)
	_, err = f.auth.Refresh(t.Context(), pair.RefreshToken, "")
	b4Unauthorized(t, err)
	_, err = f.auth.CompletePasswordChange(t.Context(), targetEmail, rc35Temp, rc32NewPassword, used, "")
	rc34AppError(t, err, "invalid_otp")
	fresh := b4Code(t, b4Secret, 30*time.Second)
	newPair, err := f.auth.CompletePasswordChange(t.Context(), targetEmail, rc35Temp, rc32NewPassword, fresh, "")
	require.NoError(t, err)
	_, err = f.verifier.VerifyAccess(t.Context(), newPair.AccessToken)
	require.NoError(t, err)
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "reset_password"))
	for _, secret := range []string{rc35Temp, used, fresh, pair.AccessToken, pair.RefreshToken, token, after.PasswordHash, b4Secret} {
		require.NotContains(t, f.log.String(), secret)
	}
}

func TestRC35CreateFactorPolicy(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, "")
	access, _ := f.login(t, email, "")
	id := uuid.New()
	op, body := rc35Create(id, "ordinary@example.test", `,"role":"user","quota_bytes":null`)
	create := func(token, payload string) rc35Result {
		return rc35Send(f.h, rc35Request(t, f.h, http.MethodPost, rc35Users, access, token, payload))
	}
	create("", body).check(t, 409, "invalid_confirmation")
	reauth := func(password string, operation rc34Operation, want int, code string) []byte {
		status, result := f.h.json(t, http.MethodPost, rc34Path, access,
			map[string]any{"password": password, "operation": operation})
		require.Equal(t, want, status)
		if code != "" {
			require.Equal(t, code, errorCode(t, result))
		}
		return result
	}
	reauth("wrong admin password", op, 401, "unauthorized")
	admin, elevated := rc35Create(id, "ordinary@example.test", `,"role":"admin","quota_bytes":null`)
	reauth(testPassword, admin, 403, "totp_required")
	reauth(testPassword, rc34Operation{Action: administration.ActionDeleteUser, TargetID: id, Values: json.RawMessage("{}")}, 403, "totp_required")
	reauth(testPassword, rc34Update(id, `{"role":"admin"}`), 403, "totp_required")
	token := decodeJSON[administration.Confirmation](t, reauth(testPassword, op, 200, "")).Token
	create(token, elevated).check(t, 403, "totp_required")
	create(token, strings.Replace(body, id.String(), uuid.NewString(), 1)).check(t, 409, "invalid_confirmation")
	create(token, body).check(t, 201, "")
	create(token, body).check(t, 409, "invalid_confirmation")
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "create_user"))
	for _, secret := range []string{token, testPassword, rc35Temp, "wrong admin password"} {
		require.NotContains(t, f.log.String(), secret)
	}
}

func TestRC35CreateEnrolledFactor(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	access, _ := f.login(t, email, b4Secret)
	op, body := rc35Create(uuid.New(), "ordinary@example.test", "")
	for _, code := range []string{"", "badotp"} {
		request := map[string]any{"password": testPassword, "operation": op}
		if code != "" {
			request["totp_code"] = code
		}
		status, result := f.h.json(t, http.MethodPost, rc34Path, access, request)
		require.Equal(t, 401, status)
		require.Equal(t, "invalid_otp", errorCode(t, result))
	}
	token := f.issue(t, access, b4Code(t, b4Secret, 30*time.Second), op).Token
	rc35Send(f.h, rc35Request(t, f.h, http.MethodPost, rc35Users, access, token, body)).check(t, 201, "")
}

func TestRC35CreateLosesToFactorActivation(t *testing.T) {
	f := newRC34Fixture(t)
	id, email := f.account(t, users.RoleAdmin, "")
	access, _ := f.login(t, email, "")
	op, body := rc35Create(uuid.New(), "ordinary@example.test", "")
	token := f.issue(t, access, "", op).Token
	tx := f.holdAdminLock(t)
	result := rc35Async(t, f.h, rc35Request(t, f.h, http.MethodPost, rc35Users, access, token, body))
	rc33WaitBlocked(t, f.admin, f.tag, rc34AdvisoryLock)
	_, err := tx.Exec("UPDATE users SET otp_secret=$1 WHERE id=$2", b4Secret, id)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	(<-result).check(t, 401, "unauthorized")
	require.Equal(t, 0, rc33AuditCount(t, f.admin, "create_user"))
	var exists bool
	require.NoError(t, f.admin.QueryRow("SELECT EXISTS(SELECT FROM users WHERE id=$1)", op.TargetID).Scan(&exists))
	require.False(t, exists)
}
