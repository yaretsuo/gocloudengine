//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const passwordPath = "/api/v1/auth/password/change"
const changedPassword = "new password for the RC46d fixture"

func passwordBody(current, next, code string) string {
	body, err := json.Marshal(map[string]string{"current_password": current, "new_password": next, "totp_code": code})
	if err != nil {
		panic(err)
	}
	return string(body)
}

func changeRequest(t *testing.T, h *harness, access, current, next, code string) *http.Request {
	return rc35Request(t, h, "POST", passwordPath, access, "", passwordBody(current, next, code))
}

func assertPasswordSessionsRevoked(t *testing.T, f *rc34Fixture, id uuid.UUID, pairs ...auth.TokenPair) {
	t.Helper()
	var live int
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE user_id=$1 AND revoked_at IS NULL`, id).Scan(&live))
	require.Zero(t, live)
	for _, pair := range pairs {
		_, err := f.verifier.VerifyAccess(t.Context(), pair.AccessToken)
		require.ErrorIs(t, err, auth.ErrInvalidToken)
		_, err = f.auth.Refresh(t.Context(), pair.RefreshToken, "")
		b4Unauthorized(t, err)
	}
}

func TestRC46dPasswordChange(t *testing.T) {
	f := newRC34Fixture(t)
	id, email := f.account(t, users.RoleUser, "")
	_, otherEmail := f.account(t, users.RoleUser, "")
	first, err := f.auth.Login(t.Context(), email, testPassword, "", "")
	require.NoError(t, err)
	rotated, err := f.auth.Refresh(t.Context(), first.RefreshToken, "")
	require.NoError(t, err)
	second, err := f.auth.Login(t.Context(), email, testPassword, "", "")
	require.NoError(t, err)
	other, err := f.auth.Login(t.Context(), otherEmail, testPassword, "", "")
	require.NoError(t, err)

	status, body := f.h.json(t, "POST", passwordPath, second.AccessToken, map[string]string{
		"current_password": testPassword, "new_password": changedPassword, "user_id": uuid.NewString(),
	})
	require.Equal(t, 400, status)
	require.Equal(t, "validation_error", errorCode(t, body))
	for _, tc := range []struct {
		current, next, code string
		status              int
	}{
		{"wrong-current-password", changedPassword, "invalid_current_password", 401},
		{testPassword, "short", "validation_error", 400},
		{testPassword, testPassword, "validation_error", 400},
	} {
		result := rc35Send(f.h, changeRequest(t, f.h, second.AccessToken, tc.current, tc.next, ""))
		result.check(t, tc.status, tc.code)
		require.NotContains(t, string(result.Body), tc.current)
	}
	response := rc35Send(f.h, changeRequest(t, f.h, second.AccessToken, testPassword, changedPassword, "")).check(t, 204, "")
	require.Empty(t, response.Body)
	require.Equal(t, "no-store", response.Header.Get("Cache-Control"))
	assertPasswordSessionsRevoked(t, f, id, first, rotated, second)

	_, err = f.auth.Login(t.Context(), email, testPassword, "", "")
	b4Unauthorized(t, err)
	_, err = f.auth.Login(t.Context(), email, changedPassword, "", "")
	require.NoError(t, err)
	_, err = f.auth.Login(t.Context(), otherEmail, testPassword, "", "")
	require.NoError(t, err)
	_, err = f.auth.Login(t.Context(), otherEmail, changedPassword, "", "")
	b4Unauthorized(t, err)
	_, err = f.verifier.VerifyAccess(t.Context(), other.AccessToken)
	require.NoError(t, err)

	var operation uuid.UUID
	var row, hash string
	require.NoError(t, f.admin.QueryRow(`SELECT id, to_jsonb(a)::text FROM admin_audit a
		WHERE action='change_password' AND source='web' AND actor_id=$1 AND target_id=$1`, id).Scan(&operation, &row))
	require.NotEqual(t, uuid.Nil, operation)
	require.NoError(t, f.admin.QueryRow(`SELECT password_hash FROM users WHERE id=$1`, id).Scan(&hash))
	admin, _ := f.account(t, users.RoleAdmin, b4Secret)
	adminSession := rc3Session(t, f.h.db, admin)
	status, body = f.h.json(t, "GET", "/api/v1/admin/audit?action=change_password&operation_id="+operation.String(), adminSession.AccessToken, nil)
	require.Equal(t, 200, status, string(body))
	require.Contains(t, string(body), operation.String())
	require.NotContains(t, string(body), "reset_password")
	for _, secret := range []string{f.hash, hash, testPassword, changedPassword, first.AccessToken, first.RefreshToken, second.AccessToken, second.RefreshToken} {
		require.NotContains(t, row+string(body)+f.log.String(), secret)
	}
}

// Use three adjacent steps with time to finish before the previous step leaves
// the validator's skew window. All verification uses the production clock.
func passwordCodes(t *testing.T, secret string) (string, string, string, string) {
	t.Helper()
	now := time.Now()
	if remaining := now.Truncate(30 * time.Second).Add(30 * time.Second).Sub(now); remaining < 8*time.Second {
		time.Sleep(remaining + 50*time.Millisecond)
		now = time.Now()
	}
	generate := func(offset time.Duration) string {
		code, err := totp.GenerateCode(secret, now.Add(offset))
		require.NoError(t, err)
		return code
	}
	previous, current, next := generate(-30*time.Second), generate(0), generate(30*time.Second)
	for n := 0; ; n++ {
		invalid := fmt.Sprintf("%06d", n)
		if invalid != previous && invalid != current && invalid != next {
			return previous, current, next, invalid
		}
	}
}

func TestRC46dPasswordChangeTOTP(t *testing.T) {
	f := newRC34Fixture(t)
	id, email := f.account(t, users.RoleUser, b4Secret)
	previous, code, next, invalid := passwordCodes(t, b4Secret)
	pair, err := f.auth.Login(t.Context(), email, testPassword, previous, "")
	require.NoError(t, err)
	for _, bad := range []string{"", invalid, previous} {
		result := rc35Send(f.h, changeRequest(t, f.h, pair.AccessToken, testPassword, changedPassword, bad))
		result.check(t, 401, "invalid_otp")
		if bad != "" {
			require.NotContains(t, string(result.Body), bad)
		}
	}
	rc35Send(f.h, changeRequest(t, f.h, pair.AccessToken, testPassword, changedPassword, code)).check(t, 204, "")
	assertPasswordSessionsRevoked(t, f, id, pair)
	_, err = f.auth.Login(t.Context(), email, testPassword, next, "")
	b4Unauthorized(t, err)
	_, err = f.auth.Login(t.Context(), email, changedPassword, code, "")
	b4Unauthorized(t, err)
	_, err = f.auth.Login(t.Context(), email, changedPassword, next, "")
	require.NoError(t, err)

	var row string
	require.NoError(t, f.admin.QueryRow(`SELECT to_jsonb(a)::text FROM admin_audit a WHERE action='change_password'`).Scan(&row))
	for _, secret := range []string{b4Secret, previous, code, next, pair.AccessToken, pair.RefreshToken} {
		// Codes are never written as JSON values or logged in credential fields.
		require.NotContains(t, row+f.log.String(), fmt.Sprintf("%q", secret))
	}
}

func TestRC46dPasswordChangeAuthorization(t *testing.T) {
	f := newRC34Fixture(t)
	id, email := f.account(t, users.RoleUser, "")
	pair, err := f.auth.Login(t.Context(), email, testPassword, "", "")
	require.NoError(t, err)
	check := func(access string) {
		t.Helper()
		rc35Send(f.h, changeRequest(t, f.h, access, testPassword, changedPassword, "")).check(t, 401, "unauthorized")
	}
	check("")
	check("invalid-bearer")
	unbound, _, err := f.verifier.Issue(id)
	require.NoError(t, err)
	check(unbound)
	expiredIssuer := auth.NewTokenIssuer(testJWTSecret, -time.Minute)
	expiredService := auth.NewService(users.NewPostgresStore(f.h.db), auth.NewPostgresTokenStore(f.h.db),
		database.NewTransactor(f.h.db), expiredIssuer, testRefreshTTL)
	expired, err := expiredService.Login(t.Context(), email, testPassword, "", "")
	require.NoError(t, err)
	check(expired.AccessToken)
	require.NoError(t, f.auth.Logout(t.Context(), pair.RefreshToken))
	check(pair.AccessToken)

	for _, mutation := range []string{"blocked_at=now()", "blocked_at=NULL,password_change_required=true"} {
		// Restore eligibility before issuing a session, then change account state.
		_, err := f.admin.Exec(`UPDATE users SET blocked_at=NULL, password_change_required=false WHERE id=$1`, id)
		require.NoError(t, err)
		active := rc3Session(t, f.h.db, id)
		_, err = f.admin.Exec(`UPDATE users SET `+mutation+` WHERE id=$1`, id)
		require.NoError(t, err)
		check(active.AccessToken)
	}
	var count int
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM admin_audit WHERE action='change_password'`).Scan(&count))
	require.Zero(t, count)
}

func TestRC46dPasswordChangeRateLimits(t *testing.T) {
	f := newRC34FixtureWithDeps(t, func(d *httpapi.Deps) {
		d.TrustProxy = true
		d.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	})
	id, _ := f.account(t, users.RoleUser, "")
	other, _ := f.account(t, users.RoleUser, "")
	pairs := []auth.TokenPair{rc3Session(t, f.h.db, id), rc3Session(t, f.h.db, id), rc3Session(t, f.h.db, other)}
	send := func(pair auth.TokenPair, ip string) rc35Result {
		req := changeRequest(t, f.h, pair.AccessToken, "wrong", changedPassword, "")
		req.Header.Set("X-Forwarded-For", ip)
		return rc35Send(f.h, req)
	}
	for i := range 5 {
		send(pairs[i%2], fmt.Sprintf("192.0.2.%d", i+1)).check(t, 401, "invalid_current_password")
	}
	response := send(pairs[1], "192.0.2.6").check(t, 429, "rate_limited")
	require.Equal(t, "12", response.Header.Get("Retry-After"))
	const sharedIP = "192.0.2.6"
	for range 4 {
		send(pairs[2], sharedIP).check(t, 401, "invalid_current_password")
	}
	third, _ := f.account(t, users.RoleUser, "")
	send(rc3Session(t, f.h.db, third), sharedIP).check(t, 429, "rate_limited")
}

func TestRC46dPasswordChangeAtomicRollback(t *testing.T) {
	f := newRC34Fixture(t)
	id, _ := f.account(t, users.RoleUser, b4Secret)
	pair := rc3Session(t, f.h.db, id)
	_, code, _, _ := passwordCodes(t, b4Secret)
	for _, tc := range []struct {
		table, event, result string
		status               int
	}{
		{"users", "BEFORE UPDATE OF password_hash ON users", "internal_error", 500},
		{"refresh_tokens", "BEFORE UPDATE OF revoked_at ON refresh_tokens", "internal_error", 500},
		{"admin_audit", "BEFORE INSERT ON admin_audit", "internal_error", 500},
		{"admin_audit", "AFTER INSERT ON admin_audit DEFERRABLE INITIALLY DEFERRED", "password_change_outcome_unknown", 503},
	} {
		_, err := f.admin.Exec(`CREATE OR REPLACE FUNCTION rc46d_failure() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'fixture-only-database-diagnostic'; END $$`)
		require.NoError(t, err)
		kind := "TRIGGER"
		if strings.HasPrefix(tc.event, "AFTER") {
			kind = "CONSTRAINT TRIGGER"
		}
		_, err = f.admin.Exec("CREATE " + kind + " rc46d_failure " + tc.event + " FOR EACH ROW EXECUTE FUNCTION rc46d_failure()")
		require.NoError(t, err)
		response := rc35Send(f.h, changeRequest(t, f.h, pair.AccessToken, testPassword, changedPassword, code)).check(t, tc.status, tc.result)
		require.NotContains(t, string(response.Body)+f.log.String(), "fixture-only-database-diagnostic")
		_, err = f.admin.Exec("DROP TRIGGER rc46d_failure ON " + tc.table)
		require.NoError(t, err)

		var hash string
		var consumed bool
		var count int
		require.NoError(t, f.admin.QueryRow(`SELECT password_hash, otp_last_step IS NOT NULL,
			(SELECT count(*) FROM admin_audit WHERE action='change_password')
			FROM users WHERE id=$1`, id).Scan(&hash, &consumed, &count))
		require.Equal(t, f.hash, hash)
		require.False(t, consumed)
		require.Zero(t, count)
		_, err = f.verifier.VerifyAccess(t.Context(), pair.AccessToken)
		require.NoError(t, err)
	}
	rc35Send(f.h, changeRequest(t, f.h, pair.AccessToken, testPassword, changedPassword, code)).check(t, 204, "")
	assertPasswordSessionsRevoked(t, f, id, pair)
}

func passwordAuditBarrier(t *testing.T, f *rc34Fixture) func() {
	t.Helper()
	_, err := f.admin.Exec(`CREATE FUNCTION rc46d_pause_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(1717367941,46); RETURN NEW; END $$;
		CREATE TRIGGER rc46d_pause_audit BEFORE INSERT ON admin_audit
		FOR EACH ROW EXECUTE FUNCTION rc46d_pause_audit()`)
	require.NoError(t, err)
	lock, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Rollback() })
	_, err = lock.Exec(`SELECT pg_advisory_xact_lock(1717367941,46)`)
	require.NoError(t, err)
	return func() { require.NoError(t, lock.Commit()) }
}

// A client error alone cannot distinguish a committed password change from
// rollback. Observe the primary independently of the request's connection.
func TestPasswordChangeCommitBoundary(t *testing.T) {
	for _, scenario := range []string{"commit_reply_lost", "cancel_before_commit"} {
		t.Run(scenario, func(t *testing.T) {
			f := newRC34Fixture(t)
			ctx := t.Context()
			id, email := f.account(t, users.RoleUser, "")
			first, err := f.auth.Login(ctx, email, testPassword, "", "")
			require.NoError(t, err)
			second, err := f.auth.Login(ctx, email, testPassword, "", "")
			require.NoError(t, err)
			var before int64
			require.NoError(t, f.admin.QueryRowContext(ctx, "SELECT security_version FROM users WHERE id=$1", id).Scan(&before))

			committed := scenario == "commit_reply_lost"
			var response string
			if committed {
				// Only the change request uses this pool. The first COMMIT is
				// its own, after the password, session trigger and audit writes.
				wire, dropped := dropCommitReply(t, f.taggedDSN(t, f.tag), 1)
				h := newConfiguredDBHarness(t, wire, nil, nil, false, func(d *httpapi.Deps, _ *auth.Service) {
					d.Log = slog.New(slog.NewTextHandler(&f.log, nil))
				})
				result := rc35Send(h, changeRequest(t, h, first.AccessToken, testPassword, changedPassword, ""))
				require.True(t, dropped.Load(), "expected PostgreSQL COMMIT and ReadyForQuery before EOF")
				require.NoError(t, result.err)
				require.Equal(t, http.StatusServiceUnavailable, result.Status)
				require.Equal(t, "no-store", result.Header.Get("Cache-Control"))
				var problem apiError
				require.NoError(t, json.Unmarshal(result.Body, &problem))
				require.Equal(t, "password_change_outcome_unknown", problem.Error.Code)
				response = string(result.Body)
			} else {
				// Stop after the trigger ran but before the audit insert completes.
				release := passwordAuditBarrier(t, f)
				requestCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				req := changeRequest(t, f.h, first.AccessToken, testPassword, changedPassword, "")
				result := rc35Async(t, f.h, req.WithContext(requestCtx))
				rc33WaitBlocked(t, f.admin, f.tag, "INSERT INTO admin_audit%")
				cancel()
				require.ErrorIs(t, (<-result).err, context.Canceled)
				// Client cancellation can precede the server noticing the disconnect.
				require.Eventually(t, func() bool { return f.h.db.Stats().InUse == 0 }, 5*time.Second, 10*time.Millisecond)
				release()
			}

			var hash string
			var version int64
			var live, events int
			// Wait out any remaining backend rollback before observing its effects.
			require.NoError(t, f.admin.QueryRowContext(ctx,
				"SELECT password_hash,security_version FROM users WHERE id=$1 FOR UPDATE", id).Scan(&hash, &version))
			require.NoError(t, f.admin.QueryRowContext(ctx, `SELECT
				(SELECT count(*) FROM refresh_tokens WHERE user_id=$1 AND revoked_at IS NULL),
				(SELECT count(*) FROM admin_audit WHERE action='change_password' AND source='web' AND actor_id=$1 AND target_id=$1)`,
				id).Scan(&live, &events))
			for _, secret := range []string{testPassword, changedPassword, f.hash, hash, first.AccessToken, first.RefreshToken, second.AccessToken, second.RefreshToken} {
				require.False(t, strings.Contains(response+f.log.String(), secret), "sensitive password change diagnostic")
			}
			valid, invalid := testPassword, changedPassword
			if committed {
				require.True(t, hash != f.hash)
				require.Equal(t, before+1, version)
				require.Equal(t, 1, events)
				require.Zero(t, live)
				assertPasswordSessionsRevoked(t, f, id, first, second)
				valid, invalid = changedPassword, testPassword
			} else {
				require.True(t, hash == f.hash)
				require.Equal(t, before, version)
				require.Zero(t, events)
				require.Equal(t, 2, live)
				for _, pair := range []auth.TokenPair{first, second} {
					_, err = f.verifier.VerifyAccess(ctx, pair.AccessToken)
					require.NoError(t, err)
					_, err = f.auth.Refresh(ctx, pair.RefreshToken, "")
					require.NoError(t, err)
				}
			}
			matches, err := users.VerifyPassword(hash, valid)
			require.NoError(t, err)
			require.True(t, matches)
			_, err = f.auth.Login(ctx, email, invalid, "", "")
			b4Unauthorized(t, err)
			_, err = f.auth.Login(ctx, email, valid, "", "")
			require.NoError(t, err)
		})
	}
}

func TestRC46dPasswordChangeWinsRaces(t *testing.T) {
	f := newRC34Fixture(t)
	id, email := f.account(t, users.RoleUser, "")
	pair := rc3Session(t, f.h.db, id)
	setup, err := f.auth.SetupTOTP(t.Context(), id, testPassword)
	require.NoError(t, err)

	release := passwordAuditBarrier(t, f)
	changed := rc35Async(t, f.h, changeRequest(t, f.h, pair.AccessToken, testPassword, changedPassword, ""))
	rc33WaitBlocked(t, f.admin, f.tag, "INSERT INTO admin_audit%")

	contenders := []struct {
		path, access, body string
	}{
		{passwordPath, pair.AccessToken, passwordBody(testPassword, "another proposed password", "")},
		{"/api/v1/auth/login", "", fmt.Sprintf(`{"email":%q,"password":%q}`, email, testPassword)},
		{"/api/v1/auth/refresh", "", fmt.Sprintf(`{"refresh_token":%q}`, pair.RefreshToken)},
		{"/api/v1/auth/otp/confirm", pair.AccessToken, fmt.Sprintf(`{"code":%q}`, b4Code(t, setup.Secret, 0))},
	}
	results := make([]<-chan rc35Result, 0, len(contenders))
	for _, contender := range contenders {
		results = append(results, rc35Async(t, f.h, rc35Request(t, f.h, "POST", contender.path, contender.access, "", contender.body)))
	}
	require.Eventually(t, func() bool {
		var n int
		err := f.admin.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE application_name=$1
			AND query LIKE 'SELECT %FOR UPDATE' AND cardinality(pg_blocking_pids(pid))>0`, f.tag).Scan(&n)
		return err == nil && n == len(contenders)
	}, 5*time.Second, 5*time.Millisecond)
	release()
	(<-changed).check(t, 204, "")
	for _, result := range results {
		(<-result).check(t, 401, "unauthorized")
	}
	assertPasswordSessionsRevoked(t, f, id, pair)
	account, err := users.NewPostgresStore(f.h.db).ByID(t.Context(), id)
	require.NoError(t, err)
	require.Empty(t, account.OTPSecret)
	require.Empty(t, account.OTPSecretPending)
	_, err = f.auth.Login(t.Context(), email, changedPassword, "", "")
	require.NoError(t, err)
}

func TestRC46dPasswordChangeAfterRotation(t *testing.T) {
	f := newRC34Fixture(t)
	id, _ := f.account(t, users.RoleUser, "")
	pair := rc3Session(t, f.h.db, id)
	gate := b4CommitGate{database.NewTransactor(f.h.db), make(chan struct{}), make(chan struct{})}
	gated := auth.NewService(users.NewPostgresStore(f.h.db), auth.NewPostgresTokenStore(f.h.db), gate, f.verifier, testRefreshTTL)
	rotation := make(chan error, 1)
	var rotated auth.TokenPair
	go func() {
		var err error
		rotated, err = gated.Refresh(t.Context(), pair.RefreshToken, "")
		rotation <- err
	}()
	select {
	case <-gate.inserted:
	case err := <-rotation:
		t.Fatalf("rotation finished before commit barrier: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("rotation did not reach commit barrier")
	}
	result := rc35Async(t, f.h, changeRequest(t, f.h, pair.AccessToken, testPassword, changedPassword, ""))
	rc33WaitBlocked(t, f.admin, f.tag, "SELECT %FOR UPDATE")
	close(gate.release)
	require.NoError(t, <-rotation)
	(<-result).check(t, 204, "")
	assertPasswordSessionsRevoked(t, f, id, pair, rotated)
}

func TestRC46dPasswordChangeLosesToAdminReset(t *testing.T) {
	f := newRC34Fixture(t)
	id, email := f.account(t, users.RoleUser, "")
	_, adminEmail := f.account(t, users.RoleAdmin, b4Secret)
	access, actor := f.login(t, adminEmail, b4Secret)
	pair := rc3Session(t, f.h.db, id)
	values := fmt.Sprintf(`{"temporary_password":%q}`, rc35Temp)
	operation := rc34Operation{Action: administration.ActionResetPassword, TargetID: id, Values: json.RawMessage(values)}
	confirmation := rc35Issue(t, f, actor, operation)

	release := passwordAuditBarrier(t, f)
	reset := rc35Async(t, f.h, rc35Request(t, f.h, "POST", rc35Users+"/"+id.String()+"/reset-password", access, confirmation, values))
	rc33WaitBlocked(t, f.admin, f.tag, "INSERT INTO admin_audit%")
	change := rc35Async(t, f.h, changeRequest(t, f.h, pair.AccessToken, testPassword, changedPassword, ""))
	rc33WaitBlocked(t, f.admin, f.tag, "SELECT %FOR UPDATE")
	release()
	(<-reset).check(t, 204, "")
	(<-change).check(t, 401, "unauthorized")
	assertPasswordSessionsRevoked(t, f, id, pair)

	var action string
	require.NoError(t, f.admin.QueryRow(`SELECT action FROM admin_audit WHERE target_id=$1`, id).Scan(&action))
	require.Equal(t, "reset_password", action)
	status, body := f.h.json(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": email, "password": rc35Temp})
	require.Equal(t, 403, status)
	require.Equal(t, "password_change_required", errorCode(t, body))
	status, body = f.h.json(t, "POST", "/api/v1/auth/password/complete", "", map[string]string{
		"email": email, "temporary_password": rc35Temp, "new_password": changedPassword,
	})
	require.Equal(t, 200, status, string(body))
}

func TestRC46dPasswordChangeLosesToFactorActivation(t *testing.T) {
	f := newRC34Fixture(t)
	id, email := f.account(t, users.RoleUser, "")
	pair := rc3Session(t, f.h.db, id)
	setup, err := f.auth.SetupTOTP(t.Context(), id, testPassword)
	require.NoError(t, err)

	// Pause activation while holding the user row. The change request saw an
	// account without TOTP, but must recheck after activation commits.
	_, err = f.admin.Exec(`CREATE FUNCTION rc46d_pause_factor() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(1717367941,46); RETURN NEW; END $$;
		CREATE TRIGGER rc46d_pause_factor BEFORE UPDATE OF otp_secret ON users
		FOR EACH ROW EXECUTE FUNCTION rc46d_pause_factor()`)
	require.NoError(t, err)
	lock, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Rollback() })
	_, err = lock.Exec(`SELECT pg_advisory_xact_lock(1717367941,46)`)
	require.NoError(t, err)
	code := b4Code(t, setup.Secret, 0)
	activated := rc35Async(t, f.h, rc35Request(t, f.h, "POST", "/api/v1/auth/otp/confirm", pair.AccessToken, "", fmt.Sprintf(`{"code":%q}`, code)))
	rc33WaitBlocked(t, f.admin, f.tag, "UPDATE users SET otp_secret=%")
	change := rc35Async(t, f.h, changeRequest(t, f.h, pair.AccessToken, testPassword, changedPassword, ""))
	rc33WaitBlocked(t, f.admin, f.tag, "SELECT %FOR UPDATE")
	require.NoError(t, lock.Commit())
	(<-activated).check(t, 200, "")
	(<-change).check(t, 401, "unauthorized")
	assertPasswordSessionsRevoked(t, f, id, pair)
	next := b4Code(t, setup.Secret, 30*time.Second)
	_, err = f.auth.Login(t.Context(), email, changedPassword, next, "")
	b4Unauthorized(t, err)
	_, err = f.auth.Login(t.Context(), email, testPassword, next, "")
	require.NoError(t, err)
}

func TestRC46dPasswordAuditMigrationPreservesHistory(t *testing.T) {
	db, owner := legacyMigrationFixture(t, 16)
	_, err := db.Exec(`INSERT INTO admin_audit(id,source,actor_id,target_id,action)
		VALUES(gen_random_uuid(),'cli',$1,$1,'reset_password')`, owner)
	require.NoError(t, err)
	require.NoError(t, database.Up(t.Context(), db))
	_, err = db.Exec(`INSERT INTO admin_audit(id,source,actor_id,target_id,action)
		VALUES(gen_random_uuid(),'web',$1,$1,'change_password')`, owner)
	require.NoError(t, err)
	require.NoError(t, database.Down(t.Context(), db)) // schema 22
	require.NoError(t, database.Down(t.Context(), db)) // schema 21
	require.NoError(t, database.Down(t.Context(), db)) // schema 20
	require.NoError(t, database.Down(t.Context(), db)) // schema 19
	require.NoError(t, database.Down(t.Context(), db)) // schema 18
	require.NoError(t, database.Down(t.Context(), db)) // schema 17
	require.NoError(t, database.Down(t.Context(), db)) // schema 16
	_, err = db.Exec(`INSERT INTO admin_audit(id,source,actor_id,target_id,action)
		VALUES(gen_random_uuid(),'web',$1,$1,'change_password')`, owner)
	requireSQLState(t, err, "23514")
	require.NoError(t, database.Up(t.Context(), db))
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM admin_audit WHERE target_id=$1`, owner).Scan(&count))
	require.Equal(t, 2, count)
}
