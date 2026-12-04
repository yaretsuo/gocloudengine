//go:build integration

package integration

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const (
	rc32CompletePath = "/api/v1/auth/password/complete"
	rc32NewPassword  = "new permanent password"
)

func TestRC32DatabaseRoleAndOwnerIsolation(t *testing.T) {
	h := newHarness(t)
	user := h.createUser(t, 1<<20)
	pair := h.login(t, user.Email)

	issuer := auth.NewTokenIssuer(testJWTSecret, testTokenTTL).WithSessionValidation(h.db)
	admin := httpx.RequireAuth(issuer)(httpx.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	checkAdmin := func(token string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/test", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		admin.ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code)
	}
	checkRole := func(token, role string) {
		t.Helper()
		status, body := h.json(t, http.MethodGet, "/api/v1/me", token, nil)
		require.Equal(t, http.StatusOK, status, string(body))
		require.Equal(t, role, decodeJSON[map[string]any](t, body)["role"])
	}

	checkAdmin("", http.StatusUnauthorized)
	checkAdmin("invalid", http.StatusUnauthorized)
	checkAdmin(pair.AccessToken, http.StatusForbidden)
	checkRole(pair.AccessToken, "user")
	_, err := h.db.ExecContext(t.Context(), `UPDATE users SET role='admin' WHERE id=$1`, user.ID)
	require.NoError(t, err)
	checkAdmin(pair.AccessToken, http.StatusUnauthorized)
	pair = h.login(t, user.Email)
	checkAdmin(pair.AccessToken, http.StatusNoContent)
	checkRole(pair.AccessToken, "admin")

	_, other := h.userToken(t, 1<<20)
	status, body := h.upload(t, other, "private.txt", []byte("owner only"), "")
	require.Equal(t, http.StatusCreated, status, string(body))
	path := "/api/v1/files/" + decodeJSON[fileJSON](t, body).ID.String()
	for _, action := range []struct{ method, suffix string }{
		{http.MethodGet, ""},
		{http.MethodGet, "/content"},
		{http.MethodHead, "/content"},
		{http.MethodPost, "/download-ticket"},
		{http.MethodDelete, ""},
	} {
		status, body := h.json(t, action.method, path+action.suffix, pair.AccessToken, nil)
		require.Equal(t, http.StatusNotFound, status, "%s %s: %s", action.method, action.suffix, body)
	}
	status, body = h.json(t, http.MethodGet, path+"/content", other, nil)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "owner only", string(body))

	_, err = h.db.ExecContext(t.Context(), `UPDATE users SET role='user' WHERE id=$1`, user.ID)
	require.NoError(t, err)
	checkAdmin(pair.AccessToken, http.StatusUnauthorized)
	checkAdmin(h.login(t, user.Email).AccessToken, http.StatusForbidden)
}

func rc32MintTicket(t *testing.T, h *harness, path, access string) string {
	t.Helper()
	status, body := h.json(t, http.MethodPost, path+"/download-ticket", access, nil)
	require.Equal(t, http.StatusCreated, status, string(body))
	return decodeJSON[map[string]string](t, body)["url"]
}

func rc32RejectSession(t *testing.T, h *harness, pair auth.TokenPair, filePath, ticket string) {
	t.Helper()
	status, _ := h.json(t, http.MethodGet, "/api/v1/me", pair.AccessToken, nil)
	require.Equal(t, http.StatusUnauthorized, status)
	status, _ = h.json(t, http.MethodPost, filePath+"/download-ticket", pair.AccessToken, nil)
	require.Equal(t, http.StatusUnauthorized, status)
	status, _ = h.json(t, http.MethodPost, "/api/v1/auth/refresh", "", map[string]string{"refresh_token": pair.RefreshToken})
	require.Equal(t, http.StatusUnauthorized, status)
	// HEAD revalidates the ticket without consuming it.
	require.Equal(t, http.StatusNotFound, h.call(t, http.MethodHead, ticket, "", nil, "").Status)
}

func TestRC32BlockedAccountAndPublicShare(t *testing.T) {
	h := newHarness(t)
	user := h.createUser(t, 1<<20)
	pair := h.login(t, user.Email)
	const payload = "public payload"
	status, body := h.upload(t, pair.AccessToken, "public.txt", []byte(payload), "")
	require.Equal(t, http.StatusCreated, status, string(body))
	path := "/api/v1/files/" + decodeJSON[fileJSON](t, body).ID.String()
	ticket := rc32MintTicket(t, h, path, pair.AccessToken)
	require.Equal(t, http.StatusOK, h.call(t, http.MethodHead, ticket, "", nil, "").Status)
	status, body = h.json(t, http.MethodPost, path+"/shares", pair.AccessToken, nil)
	require.Equal(t, http.StatusCreated, status, string(body))
	publicPath := "/s/" + decodeJSON[map[string]any](t, body)["token"].(string)

	checkPublic := func(blocked bool) {
		t.Helper()
		for _, action := range []struct {
			method, byteRange string
			status            int
			body              string
		}{
			{http.MethodGet, "", http.StatusOK, payload},
			{http.MethodHead, "", http.StatusOK, ""},
			{http.MethodGet, "bytes=0-5", http.StatusPartialContent, "public"},
		} {
			req, err := http.NewRequestWithContext(t.Context(), action.method, h.server.URL+publicPath, nil)
			require.NoError(t, err)
			if action.byteRange != "" {
				req.Header.Set("Range", action.byteRange)
			}
			resp, err := h.server.Client().Do(req)
			require.NoError(t, err)
			received, err := io.ReadAll(resp.Body)
			require.NoError(t, resp.Body.Close())
			require.NoError(t, err)
			if blocked {
				require.Equal(t, http.StatusNotFound, resp.StatusCode)
				require.NotContains(t, string(received), payload)
			} else {
				require.Equal(t, action.status, resp.StatusCode)
				require.Equal(t, action.body, string(received))
				if action.byteRange != "" {
					require.Equal(t, "bytes 0-5/14", resp.Header.Get("Content-Range"))
				}
			}
		}
	}

	checkPublic(false)
	status, wrongPassword := h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"email": user.Email, "password": "wrong password",
	})
	require.Equal(t, http.StatusUnauthorized, status)
	_, err := h.db.ExecContext(t.Context(), `UPDATE users SET blocked_at=clock_timestamp() WHERE id=$1`, user.ID)
	require.NoError(t, err)
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"email": user.Email, "password": testPassword,
	})
	require.Equal(t, http.StatusUnauthorized, status)
	require.JSONEq(t, string(wrongPassword), string(body))
	rc32RejectSession(t, h, pair, path, ticket)
	checkPublic(true)

	_, err = h.db.ExecContext(t.Context(), `UPDATE users SET blocked_at=NULL WHERE id=$1`, user.ID)
	require.NoError(t, err)
	rc32RejectSession(t, h, pair, path, ticket)
	require.Equal(t, http.StatusNotFound, h.call(t, http.MethodGet, ticket, "", nil, "").Status)
	checkPublic(false)
	fresh := h.login(t, user.Email)
	status, _ = h.json(t, http.MethodGet, path+"/content", fresh.AccessToken, nil)
	require.Equal(t, http.StatusOK, status)
}

func rc32CheckNoTokens(t *testing.T, body []byte, code string) {
	t.Helper()
	require.Equal(t, code, errorCode(t, body))
	json := decodeJSON[map[string]any](t, body)
	require.NotContains(t, json, "access_token")
	require.NotContains(t, json, "refresh_token")
}

func TestRC32TemporaryPassword(t *testing.T) {
	h := newHarness(t)
	user := h.createUser(t, 1<<20)
	pair := h.login(t, user.Email)
	status, body := h.upload(t, pair.AccessToken, "private.txt", []byte("private"), "")
	require.Equal(t, http.StatusCreated, status, string(body))
	path := "/api/v1/files/" + decodeJSON[fileJSON](t, body).ID.String()
	ticket := rc32MintTicket(t, h, path, pair.AccessToken)

	// Keep the otherwise live session to exercise the flag independently of
	// version changes and family revocation by the password trigger.
	_, err := h.db.ExecContext(t.Context(), `UPDATE users SET password_change_required=true WHERE id=$1`, user.ID)
	require.NoError(t, err)
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"email": user.Email, "password": testPassword,
	})
	require.Equal(t, http.StatusForbidden, status)
	rc32CheckNoTokens(t, body, "password_change_required")
	rc32RejectSession(t, h, pair, path, ticket)
	var count int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE user_id=$1`, user.ID).Scan(&count))
	require.Equal(t, 1, count)

	input := map[string]string{"email": user.Email, "temporary_password": testPassword, "new_password": testPassword}
	status, body = h.json(t, http.MethodPost, rc32CompletePath, "", input)
	require.Equal(t, http.StatusBadRequest, status)
	rc32CheckNoTokens(t, body, "validation_error")
	input["new_password"], input["temporary_password"] = rc32NewPassword, "wrong password"
	status, body = h.json(t, http.MethodPost, rc32CompletePath, "", input)
	require.Equal(t, http.StatusUnauthorized, status)
	rc32CheckNoTokens(t, body, "unauthorized")
	input["temporary_password"] = testPassword
	status, body = h.json(t, http.MethodPost, rc32CompletePath, "", input)
	require.Equal(t, http.StatusOK, status, string(body))
	fresh := decodeJSON[auth.TokenPair](t, body)
	require.NotEmpty(t, fresh.AccessToken)
	require.NotEmpty(t, fresh.RefreshToken)
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/refresh", "", map[string]string{"refresh_token": fresh.RefreshToken})
	require.Equal(t, http.StatusOK, status, string(body))
	status, _ = h.json(t, http.MethodGet, "/api/v1/me", decodeJSON[auth.TokenPair](t, body).AccessToken, nil)
	require.Equal(t, http.StatusOK, status)
	rc32RejectSession(t, h, pair, path, ticket)

	_, err = b4Service(h.db).Login(t.Context(), user.Email, testPassword, "", "")
	b4Unauthorized(t, err)
	_, err = b4Service(h.db).Login(t.Context(), user.Email, rc32NewPassword, "", "")
	require.NoError(t, err)
	_, err = b4Service(h.db).CompletePasswordChange(t.Context(), user.Email, rc32NewPassword, "another permanent password", "", "")
	b4Unauthorized(t, err)
}

func TestRC32TemporaryPasswordTOTP(t *testing.T) {
	h := newHarness(t)
	user := h.createUser(t, 1<<20)
	now := time.Now()
	used, err := totp.GenerateCode(b4Secret, now)
	require.NoError(t, err)
	fresh, err := totp.GenerateCode(b4Secret, now.Add(30*time.Second))
	require.NoError(t, err)
	step := now.Unix() / 30
	_, err = h.db.ExecContext(t.Context(), `UPDATE users SET password_change_required=true, otp_secret=$2, otp_last_step=$3 WHERE id=$1`, user.ID, b4Secret, step)
	require.NoError(t, err)
	input := map[string]string{"email": user.Email, "temporary_password": testPassword, "new_password": rc32NewPassword}
	status, body := h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"email": user.Email, "password": testPassword, "totp_code": fresh,
	})
	require.Equal(t, http.StatusForbidden, status)
	rc32CheckNoTokens(t, body, "password_change_required")

	for _, code := range []string{"", "invalid", used} {
		input["totp_code"] = code
		status, body := h.json(t, http.MethodPost, rc32CompletePath, "", input)
		require.Equal(t, http.StatusUnauthorized, status)
		rc32CheckNoTokens(t, body, "invalid_otp")
		if code == used {
			require.Equal(t, "invalid or already used otp code", decodeJSON[apiError](t, body).Error.Message)
		}
	}

	before, err := users.NewPostgresStore(h.db).ByID(t.Context(), user.ID)
	require.NoError(t, err)
	require.Equal(t, &step, before.OTPLastStep)
	failing := auth.NewService(users.NewPostgresStore(h.db), b4FailCreate{auth.NewPostgresTokenStore(h.db)},
		database.NewTransactor(h.db), auth.NewTokenIssuer(testJWTSecret, testTokenTTL), testRefreshTTL)
	pair, err := failing.CompletePasswordChange(t.Context(), user.Email, testPassword, rc32NewPassword, fresh, "")
	require.ErrorContains(t, err, "injected token insertion failure")
	require.Empty(t, pair)
	after, err := users.NewPostgresStore(h.db).ByID(t.Context(), user.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)

	input["totp_code"] = fresh
	status, body = h.json(t, http.MethodPost, rc32CompletePath, "", input)
	require.Equal(t, http.StatusOK, status, string(body))
	pair = decodeJSON[auth.TokenPair](t, body)
	status, _ = h.json(t, http.MethodGet, "/api/v1/me", pair.AccessToken, nil)
	require.Equal(t, http.StatusOK, status)
	after, err = users.NewPostgresStore(h.db).ByID(t.Context(), user.ID)
	require.NoError(t, err)
	require.Equal(t, before.SecurityVersion+1, after.SecurityVersion)
	require.False(t, after.PasswordChangeRequired)
	require.Equal(t, b4Secret, after.OTPSecret)
	require.NotNil(t, after.OTPLastStep)
	require.Equal(t, step+1, *after.OTPLastStep)
	_, err = b4Service(h.db).Login(t.Context(), user.Email, rc32NewPassword, fresh, "")
	b4Unauthorized(t, err)
}

func TestRC32ConcurrentPasswordCompletion(t *testing.T) {
	s := newRecoveryFixture(t)
	user := b4Account(t, s, "")
	_, err := s.db.ExecContext(t.Context(), `UPDATE users SET password_change_required=true WHERE id=$1`, user.ID)
	require.NoError(t, err)
	passwords := [2]string{rc32NewPassword, "second new permanent password"}
	var pairs [2]auth.TokenPair
	errs := b3Contend(t, s, len(pairs), func(ctx context.Context, db *sql.DB, i int) error {
		pair, err := b4Service(db).CompletePasswordChange(ctx, user.Email, testPassword, passwords[i], "", "")
		pairs[i] = pair
		return err
	})
	accepted := 0
	for _, err := range errs {
		if err == nil {
			accepted++
		} else {
			b4Unauthorized(t, err)
		}
	}
	require.Equal(t, 1, accepted)
	issuer := auth.NewTokenIssuer(testJWTSecret, testTokenTTL).WithSessionValidation(s.db)
	stored, err := users.NewPostgresStore(s.db).ByID(t.Context(), user.ID)
	require.NoError(t, err)
	for i, pair := range pairs {
		winner := pair.AccessToken != ""
		ok, err := users.VerifyPassword(stored.PasswordHash, passwords[i])
		require.NoError(t, err)
		require.Equal(t, winner, ok)
		if winner {
			_, err = issuer.VerifyAccess(t.Context(), pair.AccessToken)
			require.NoError(t, err)
		} else {
			require.Empty(t, pair)
		}
	}
	var total int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE user_id=$1`, user.ID).Scan(&total))
	require.Equal(t, 1, total)
}

func rc32RaceDB(t *testing.T, ctx context.Context, s *recoveryFixture) (*sql.DB, string) {
	t.Helper()
	u, err := url.Parse(s.dsn)
	require.NoError(t, err)
	q := u.Query()
	tag := "rc32_" + uuid.NewString()
	q.Set("application_name", tag)
	u.RawQuery = q.Encode()
	db, err := database.Open(ctx, u.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db, tag
}

func rc32WaitForLock(t *testing.T, ctx context.Context, db *sql.DB, tag string) {
	t.Helper()
	for {
		var waiting bool
		require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT FROM pg_stat_activity WHERE application_name=$1 AND cardinality(pg_blocking_pids(pid))>0)`, tag).Scan(&waiting))
		if waiting {
			return
		}
		runtime.Gosched()
	}
}

func TestRC32BlockCommitsBeforeSessionIssuance(t *testing.T) {
	for _, operation := range []string{"login", "refresh", "password_complete"} {
		t.Run(operation, func(t *testing.T) {
			s := newRecoveryFixture(t)
			user := b4Account(t, s, "")
			old, err := b4Service(s.db).Login(t.Context(), user.Email, testPassword, "", "")
			require.NoError(t, err)
			if operation == "password_complete" {
				_, err := s.db.ExecContext(t.Context(), `UPDATE users SET password_change_required=true WHERE id=$1`, user.ID)
				require.NoError(t, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			db, tag := rc32RaceDB(t, ctx, s)

			// Contenders see the old committed account until they reach the lock.
			blocker, err := s.db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer blocker.Rollback()
			_, err = blocker.ExecContext(ctx, `UPDATE users SET blocked_at=clock_timestamp() WHERE id=$1`, user.ID)
			require.NoError(t, err)
			type result struct {
				pair auth.TokenPair
				err  error
			}
			done := make(chan result, 1)
			go func() {
				svc := b4Service(db)
				var r result
				switch operation {
				case "login":
					r.pair, r.err = svc.Login(ctx, user.Email, testPassword, "", "")
				case "refresh":
					r.pair, r.err = svc.Refresh(ctx, old.RefreshToken, "")
				case "password_complete":
					r.pair, r.err = svc.CompletePasswordChange(ctx, user.Email, testPassword, rc32NewPassword, "", "")
				}
				done <- r
			}()
			rc32WaitForLock(t, ctx, s.db, tag)
			require.NoError(t, blocker.Commit())
			r := <-done
			b4Unauthorized(t, r.err)
			require.Empty(t, r.pair)
			var total, active int
			require.NoError(t, s.db.QueryRow(`SELECT count(*), count(*) FILTER(WHERE revoked_at IS NULL)
				FROM refresh_tokens WHERE user_id=$1`, user.ID).Scan(&total, &active))
			require.Equal(t, 1, total)
			require.Zero(t, active)
		})
	}
}

func TestRC32BlockRevokesConcurrentSessionIssuance(t *testing.T) {
	for _, operation := range []string{"login", "refresh"} {
		t.Run(operation, func(t *testing.T) {
			s := newRecoveryFixture(t)
			user := b4Account(t, s, "")
			old, err := b4Service(s.db).Login(t.Context(), user.Email, testPassword, "", "")
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			db, tag := rc32RaceDB(t, ctx, s)
			gate := b4CommitGate{database.NewTransactor(s.db), make(chan struct{}), make(chan struct{})}
			issuer := auth.NewTokenIssuer(testJWTSecret, testTokenTTL).WithSessionValidation(s.db)
			svc := auth.NewService(users.NewPostgresStore(s.db), auth.NewPostgresTokenStore(s.db), gate, issuer, testRefreshTTL)

			issued := make(chan error, 1)
			var pair auth.TokenPair
			go func() {
				var err error
				if operation == "login" {
					pair, err = svc.Login(ctx, user.Email, testPassword, "", "")
				} else {
					pair, err = svc.Refresh(ctx, old.RefreshToken, "")
				}
				issued <- err
			}()
			select {
			case <-gate.inserted:
			case err := <-issued:
				t.Fatalf("issuance finished before blocking: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			blocked := make(chan error, 1)
			go func() {
				_, err := db.ExecContext(ctx, `UPDATE users SET blocked_at=clock_timestamp() WHERE id=$1`, user.ID)
				blocked <- err
			}()
			rc32WaitForLock(t, ctx, s.db, tag)
			close(gate.release)
			require.NoError(t, <-issued)
			require.NoError(t, <-blocked)
			require.NotEmpty(t, pair.AccessToken)
			var active int
			require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE user_id=$1 AND revoked_at IS NULL`, user.ID).Scan(&active))
			require.Zero(t, active)

			_, err = s.db.ExecContext(t.Context(), `UPDATE users SET blocked_at=NULL WHERE id=$1`, user.ID)
			require.NoError(t, err)
			_, err = issuer.VerifyAccess(t.Context(), pair.AccessToken)
			require.ErrorIs(t, err, auth.ErrInvalidToken)
			_, err = b4Service(s.db).Refresh(t.Context(), pair.RefreshToken, "")
			b4Unauthorized(t, err)
		})
	}
}

func TestRC32PasswordCompletionSharesLoginLimit(t *testing.T) {
	h := newHarness(t)
	for i := range 6 {
		path := rc32CompletePath
		if i%2 == 0 {
			path = "/api/v1/auth/login"
		}
		status, _ := h.json(t, http.MethodPost, path, "", map[string]string{})
		if i < 5 {
			require.Equal(t, http.StatusBadRequest, status)
		} else {
			require.Equal(t, http.StatusTooManyRequests, status)
		}
	}
}
