//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const rc34Path = "/api/v1/admin/reauth"
const rc34AdvisoryLock = "SELECT pg_advisory_xact_lock(1717367941, 2)"

type rc34Fixture struct {
	rc33DB
	h             *harness
	confirmations *administration.Confirmations
	auth          *auth.Service
	verifier      *auth.TokenIssuer
	tag           string
	hash          string
	log           rc34Log
}

type rc34Log struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *rc34Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *rc34Log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func newRC34Fixture(t *testing.T) *rc34Fixture {
	t.Helper()
	return newRC34FixtureWithDeps(t, nil)
}

func newRC34FixtureWithDeps(t *testing.T, configure func(*httpapi.Deps)) *rc34Fixture {
	t.Helper()
	f := &rc34Fixture{rc33DB: newRC33DB(t, true), tag: "rc34_" + uuid.NewString()}
	db := rc33Open(t, f.taggedDSN(t, f.tag))
	require.NoError(t, database.CheckRuntimeRole(t.Context(), db))
	f.h = newConfiguredDBHarness(t, db, nil, nil, false, func(deps *httpapi.Deps, authentication *auth.Service) {
		var err error
		f.auth = authentication
		f.verifier = deps.Issuer.WithSessionValidation(db)
		f.confirmations, err = administration.NewConfirmations(administration.New(db), authentication, testJWTSecret)
		require.NoError(t, err)
		deps.Confirmations = f.confirmations
		deps.DefaultQuota = 1 << 30
		deps.Log = slog.New(slog.NewTextHandler(&f.log, nil))
		if configure != nil {
			configure(deps)
		}
	})
	var err error
	f.hash, err = users.HashPassword(testPassword)
	require.NoError(t, err)
	return f
}

func (f *rc34Fixture) account(t *testing.T, role users.Role, secret string) (uuid.UUID, string) {
	t.Helper()
	id := uuid.New()
	email := id.String() + "@example.test"
	_, err := f.admin.Exec(`INSERT INTO users (id,email,password_hash,quota_bytes,role,otp_secret)
		VALUES ($1,$2,$3,128,$4,NULLIF($5,''))`, id, email, f.hash, role, secret)
	require.NoError(t, err)
	return id, email
}

func (f *rc34Fixture) login(t *testing.T, email, secret string) (string, httpx.SessionIdentity) {
	t.Helper()
	var code string
	if secret != "" {
		code = b4Code(t, secret, 0)
	}
	pair, err := f.auth.Login(t.Context(), email, testPassword, code, "")
	require.NoError(t, err)
	session, err := f.verifier.VerifyAccess(t.Context(), pair.AccessToken)
	require.NoError(t, err)
	return pair.AccessToken, session
}

type rc34Operation struct {
	Action   administration.Action `json:"action"`
	TargetID uuid.UUID             `json:"target_id"`
	FamilyID *uuid.UUID            `json:"family_id,omitempty"`
	Values   json.RawMessage       `json:"values"`
}

func rc34Update(target uuid.UUID, values string) rc34Operation {
	return rc34Operation{Action: administration.ActionUpdateUser, TargetID: target, Values: json.RawMessage(values)}
}

func (op rc34Operation) parse(t *testing.T) administration.Operation {
	t.Helper()
	var familyID uuid.UUID
	if op.FamilyID != nil {
		familyID = *op.FamilyID
	}
	operation, err := administration.ParseOperation(op.Action, op.TargetID, familyID, op.Values)
	require.NoError(t, err)
	return operation
}

type rc34Reauth struct {
	Password  string        `json:"password"`
	Code      string        `json:"totp_code"`
	Operation rc34Operation `json:"operation"`
}

func (f *rc34Fixture) issue(t *testing.T, access, code string, op rc34Operation) administration.Confirmation {
	t.Helper()
	before := time.Now()
	status, body := f.h.json(t, http.MethodPost, rc34Path, access, rc34Reauth{testPassword, code, op})
	require.Equal(t, http.StatusOK, status)
	out := decodeJSON[administration.Confirmation](t, body)
	require.Len(t, out.Token, 43)
	require.WithinRange(t, out.ExpiresAt, before.Add(119*time.Second), time.Now().Add(121*time.Second))
	return out
}

func (f *rc34Fixture) assertState(t *testing.T, target uuid.UUID, quota int64, confirms, events int) {
	t.Helper()
	var current int64
	require.NoError(t, f.admin.QueryRow(`SELECT quota_bytes FROM users WHERE id=$1`, target).Scan(&current))
	require.Equal(t, quota, current)
	var count int
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM admin_confirmations`).Scan(&count))
	require.Equal(t, confirms, count)
	require.Equal(t, events, rc33AuditCount(t, f.admin, string(administration.ActionUpdateUser)))
}

func rc34ChangeQuota(ctx context.Context, q database.Querier, op administration.Operation) (administration.AuditEvent, error) {
	quota := op.Values().QuotaBytes.Value
	err := users.NewPostgresStore(q).SetQuotaByID(ctx, op.TargetID(), quota)
	return administration.AuditEvent{NewQuota: &quota}, err
}

func rc34UnexpectedChange(context.Context, database.Querier, administration.Operation) (administration.AuditEvent, error) {
	return administration.AuditEvent{}, errors.New("unverified confirmation reached the mutation")
}

func rc34AppError(t *testing.T, err error, code string) {
	t.Helper()
	var ae *apperr.Error
	require.ErrorAs(t, err, &ae)
	require.Equal(t, code, ae.Code)
}

func TestRC34ReauthHTTP(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleUser, "")
	userAccess, _ := f.login(t, email, "")
	_, email = f.account(t, users.RoleAdmin, "")
	noFactor, _ := f.login(t, email, "")
	_, email = f.account(t, users.RoleAdmin, b4Secret)
	adminAccess, session := f.login(t, email, b4Secret)
	op := rc34Operation{Action: administration.ActionResetPassword, TargetID: session.UserID,
		Values: json.RawMessage(`{"temporary_password":"hidden RC34 temporary password"}`)}
	code := b4Code(t, b4Secret, 30*time.Second)

	for _, tc := range []struct {
		access, password, code, errorCode string
		status                            int
	}{
		{"", testPassword, code, "unauthorized", 401},
		{"bogus-bearer", testPassword, code, "unauthorized", 401},
		{userAccess, testPassword, code, "forbidden", 403},
		{noFactor, testPassword, code, "totp_required", 403},
		{adminAccess, "incorrect current password", code, "unauthorized", 401},
		{adminAccess, testPassword, "badotp", "invalid_otp", 401},
	} {
		status, body := f.h.json(t, http.MethodPost, rc34Path, tc.access, rc34Reauth{tc.password, tc.code, op})
		require.Equal(t, tc.status, status)
		require.Equal(t, tc.errorCode, errorCode(t, body))
	}
	// The body is admitted only after B4 and role checks. Wrong credentials
	// leave the same code usable, followed by one issuance and a 409 replay.
	request := rc34Reauth{testPassword, code, op}
	raw, err := json.Marshal(request)
	require.NoError(t, err)
	response := f.h.call(t, http.MethodPost, rc34Path, adminAccess, bytes.NewReader(raw), "application/json")
	require.Equal(t, http.StatusOK, response.Status)
	require.Equal(t, "no-store", response.Header.Get("Cache-Control"))
	out := decodeJSON[administration.Confirmation](t, response.Body)
	status, body := f.h.json(t, http.MethodPost, rc34Path, adminAccess, request)
	require.Equal(t, http.StatusConflict, status)
	require.Equal(t, "totp_already_used", errorCode(t, body))
	status, body = f.h.json(t, http.MethodPost, rc34Path, adminAccess, request)
	require.Equal(t, http.StatusTooManyRequests, status)
	require.Equal(t, "rate_limited", errorCode(t, body))

	var row []byte
	require.NoError(t, f.admin.QueryRow(`SELECT to_jsonb(c) FROM admin_confirmations AS c`).Scan(&row))
	stored := decodeJSON[map[string]json.RawMessage](t, row)
	require.Len(t, stored, 6)
	tokenHash := sha256.Sum256([]byte(out.Token))
	require.Equal(t, "\\x"+hex.EncodeToString(tokenHash[:]), decodeJSON[string](t, stored["token_hash"]))
	require.Equal(t, session.UserID, decodeJSON[uuid.UUID](t, stored["admin_id"]))
	require.Equal(t, session.FamilyID, decodeJSON[uuid.UUID](t, stored["family_id"]))
	require.Equal(t, session.SecurityVersion, decodeJSON[int64](t, stored["security_version"]))
	require.True(t, out.ExpiresAt.Equal(decodeJSON[time.Time](t, stored["expires_at"])))
	require.Len(t, decodeJSON[string](t, stored["request_hmac"]), 66)
	var audit string
	require.NoError(t, f.admin.QueryRow(`SELECT COALESCE(jsonb_agg(to_jsonb(a)), '[]') FROM admin_audit AS a`).Scan(&audit))
	require.Equal(t, "[]", audit)
	logged := f.log.String()
	require.Contains(t, logged, rc34Path)
	for _, secret := range []string{
		testPassword, "incorrect current password", code, "badotp", b4Secret, testJWTSecret,
		adminAccess, out.Token, "hidden RC34 temporary password", string(raw),
	} {
		require.NotContains(t, string(row)+audit+logged, secret)
	}
}

func TestRC34ReauthMalformedAndIssueRollback(t *testing.T) {
	f := newRC34Fixture(t)
	target, email := f.account(t, users.RoleAdmin, b4Secret)
	access, _ := f.login(t, email, b4Secret)
	code := b4Code(t, b4Secret, 30*time.Second)
	op := rc34Update(target, `{"quota_bytes":"0"}`)
	request, err := json.Marshal(rc34Reauth{testPassword, code, op})
	require.NoError(t, err)
	duplicate := strings.Replace(string(request), `"password":`, `"pass\u0077ord":"hidden duplicate password","password":`, 1)
	response := f.h.call(t, http.MethodPost, rc34Path, access, strings.NewReader(duplicate), "application/json")
	require.Equal(t, http.StatusBadRequest, response.Status)
	response = f.h.call(t, http.MethodPost, rc34Path, access, strings.NewReader(`{"password":"`+strings.Repeat("x", 17<<10)+`"}`), "application/json")
	require.Equal(t, http.StatusRequestEntityTooLarge, response.Status)

	_, err = f.admin.Exec(`CREATE FUNCTION rc34_reject_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'sensitive SQL diagnostic marker'; END $$;
		CREATE TRIGGER rc34_reject_confirmation BEFORE INSERT ON admin_confirmations
		FOR EACH ROW EXECUTE FUNCTION rc34_reject_confirmation()`)
	require.NoError(t, err)
	response = f.h.call(t, http.MethodPost, rc34Path, access, bytes.NewReader(request), "application/json")
	require.Equal(t, http.StatusInternalServerError, response.Status)
	require.NotContains(t, f.log.String()+string(response.Body), "sensitive SQL diagnostic marker")
	require.NotContains(t, f.log.String(), "hidden duplicate password")
	f.assertState(t, target, 128, 0, 0)
	_, err = f.admin.Exec(`DROP TRIGGER rc34_reject_confirmation ON admin_confirmations`)
	require.NoError(t, err)
	f.issue(t, access, code, op)
}

func (f *rc34Fixture) holdAdminLock(t *testing.T) *sql.Tx {
	t.Helper()
	tx, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.Exec(rc34AdvisoryLock)
	require.NoError(t, err)
	return tx
}

func TestRC34ReauthConcurrentReplay(t *testing.T) {
	f := newRC34Fixture(t)
	target, email := f.account(t, users.RoleAdmin, b4Secret)
	_, session := f.login(t, email, b4Secret)
	op := rc34Update(target, `{"quota_bytes":"0"}`).parse(t)
	code := b4Code(t, b4Secret, 30*time.Second)
	lock := f.holdAdminLock(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := f.confirmations.Reauthenticate(ctx, session, testPassword, code, op)
			results <- err
		}()
	}
	require.Eventually(t, func() bool {
		var waiting int
		err := f.admin.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE application_name=$1 AND query=$2 AND cardinality(pg_blocking_pids(pid))>0`, f.tag, rc34AdvisoryLock).Scan(&waiting)
		return err == nil && waiting == 2
	}, 5*time.Second, 5*time.Millisecond)
	require.NoError(t, lock.Commit())
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a)
	rc34AppError(t, b, "totp_already_used")
	_, err := f.confirmations.Reauthenticate(ctx, session, "incorrect current password", code, op)
	rc34AppError(t, err, "unauthorized")
	f.assertState(t, target, 128, 1, 0)
}

func TestRC34ReauthRechecksCredentialsAfterLock(t *testing.T) {
	f := newRC34Fixture(t)
	target, email := f.account(t, users.RoleAdmin, b4Secret)
	_, session := f.login(t, email, b4Secret)
	op := rc34Update(target, `{"quota_bytes":"0"}`).parse(t)
	code := b4Code(t, b4Secret, 30*time.Second)
	lock := f.holdAdminLock(t)
	_, err := lock.Exec(`UPDATE users SET password_hash='changed fixture hash' WHERE id=$1`, target)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.confirmations.Reauthenticate(ctx, session, testPassword, code, op)
		done <- err
	}()
	rc33WaitBlocked(t, f.admin, f.tag, rc34AdvisoryLock)
	require.NoError(t, lock.Commit())
	rc34AppError(t, <-done, "unauthorized")
	f.assertState(t, target, 128, 0, 0)
}

func TestRC34ApplyBoundParameters(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	// Provision a second family before the issuance ceremony. Reset only the
	// fixture replay counter between the two real logins.
	firstAccess, first := f.login(t, email, b4Secret)
	_, err := f.admin.Exec(`UPDATE users SET otp_last_step=NULL WHERE id=$1`, first.UserID)
	require.NoError(t, err)
	_, second := f.login(t, email, b4Secret)
	require.NotEqual(t, first.FamilyID, second.FamilyID)
	_, otherEmail := f.account(t, users.RoleAdmin, b4Secret)
	_, otherAdmin := f.login(t, otherEmail, b4Secret)
	target, _ := f.account(t, users.RoleUser, "")
	otherTarget, _ := f.account(t, users.RoleUser, "")

	op := rc34Update(target, `{"email":"new@example.com","role":"user","blocked":false,"quota_bytes":"0"}`)
	confirmation := f.issue(t, firstAccess, b4Code(t, b4Secret, 30*time.Second), op)
	for _, altered := range []rc34Operation{
		rc34Update(target, `{"email":"else@example.com","role":"user","blocked":false,"quota_bytes":"0"}`),
		rc34Update(target, `{"email":"new@example.com","role":"admin","blocked":false,"quota_bytes":"0"}`),
		rc34Update(target, `{"email":"new@example.com","role":"user","blocked":true,"quota_bytes":"0"}`),
		rc34Update(target, `{"email":"new@example.com","role":"user","blocked":false,"quota_bytes":"1"}`),
		rc34Update(target, `{"email":"new@example.com","role":"user","blocked":false,"quota_bytes":null}`),
		rc34Update(target, `{"email":"new@example.com","role":"user","blocked":false}`),
		rc34Update(otherTarget, string(op.Values)),
		{Action: administration.ActionRevokeSessions, TargetID: target, Values: json.RawMessage(`{}`)},
	} {
		err := f.confirmations.Apply(t.Context(), first, confirmation.Token, altered.parse(t), rc34UnexpectedChange)
		rc34AppError(t, err, "invalid_confirmation")
	}
	canonical := op.parse(t)
	for _, identity := range []httpx.SessionIdentity{second, otherAdmin} {
		err := f.confirmations.Apply(t.Context(), identity, confirmation.Token, canonical, rc34UnexpectedChange)
		rc34AppError(t, err, "invalid_confirmation")
	}
	f.assertState(t, target, 128, 1, 0)

	// Isolate the confirmation's version check from the session's B4 check.
	_, err = f.admin.Exec(`UPDATE admin_confirmations SET security_version=security_version+1`)
	require.NoError(t, err)
	rc34AppError(t, f.confirmations.Apply(t.Context(), first, confirmation.Token, canonical, rc34UnexpectedChange), "invalid_confirmation")
	_, err = f.admin.Exec(`UPDATE admin_confirmations SET security_version=security_version-1`)
	require.NoError(t, err)
	require.NoError(t, f.confirmations.Apply(t.Context(), first, confirmation.Token, canonical, rc34ChangeQuota))
	f.assertState(t, target, 0, 0, 1)
	rc34AppError(t, f.confirmations.Apply(t.Context(), first, confirmation.Token, canonical, rc34UnexpectedChange), "invalid_confirmation")
	var source, action string
	var actor, auditedTarget uuid.UUID
	require.NoError(t, f.admin.QueryRow(`SELECT source,action,actor_id,target_id FROM admin_audit`).Scan(&source, &action, &actor, &auditedTarget))
	require.Equal(t, "web", source)
	require.Equal(t, string(op.Action), action)
	require.Equal(t, first.UserID, actor)
	require.Equal(t, target, auditedTarget)
}

func TestRC34ApplyPasswordAndFamilyBinding(t *testing.T) {
	f := newRC34Fixture(t)
	// Use independent initiators so each confirmation requires a real fresh code.
	for _, action := range []administration.Action{administration.ActionCreateUser, administration.ActionResetPassword, administration.ActionRevokeSession} {
		t.Run(string(action), func(t *testing.T) {
			_, email := f.account(t, users.RoleAdmin, b4Secret)
			access, identity := f.login(t, email, b4Secret)
			target := uuid.New()
			if action != administration.ActionCreateUser {
				target, _ = f.account(t, users.RoleUser, "")
			}
			op := rc34Operation{Action: action, TargetID: target}
			altered := op
			switch action {
			case administration.ActionCreateUser:
				op.Values = json.RawMessage(`{"email":"new@example.com","temporary_password":"temporary password"}`)
				altered.Values = json.RawMessage(`{"email":"new@example.com","temporary_password":"TEMPORARY password"}`)
			case administration.ActionResetPassword:
				op.Values = json.RawMessage(`{"temporary_password":"temporary password"}`)
				altered.Values = json.RawMessage(`{"temporary_password":"TEMPORARY password"}`)
			case administration.ActionRevokeSession:
				family, different := uuid.New(), uuid.New()
				op.FamilyID, altered.FamilyID = &family, &different
				op.Values, altered.Values = json.RawMessage(`{}`), json.RawMessage(`{}`)
			}
			confirmation := f.issue(t, access, b4Code(t, b4Secret, 30*time.Second), op)
			match, mismatch := op.parse(t), altered.parse(t)
			rc34AppError(t, f.confirmations.Apply(t.Context(), identity, confirmation.Token, mismatch, rc34UnexpectedChange), "invalid_confirmation")
			if action == administration.ActionResetPassword {
				password := match.Values().TemporaryPassword.Value
				hash, err := users.HashPassword(password)
				require.NoError(t, err)
				require.NoError(t, f.confirmations.Apply(t.Context(), identity, confirmation.Token, match,
					func(ctx context.Context, q database.Querier, op administration.Operation) (administration.AuditEvent, error) {
						err := users.NewPostgresStore(q).ResetPasswordByID(ctx, op.TargetID(), hash)
						return administration.AuditEvent{NewEmail: &password}, err
					}))
				var row string
				require.NoError(t, f.admin.QueryRow(`SELECT row_to_json(a)::text FROM admin_audit AS a WHERE action='reset_password'`).Scan(&row))
				for _, secret := range []string{password, hash, confirmation.Token} {
					require.NotContains(t, row, secret)
				}
				return
			}
			// A matching request reaches the harness callback. Its intentional
			// error rolls back the use of the confirmation.
			sentinel := apperr.Conflict("injected fixture error")
			err := f.confirmations.Apply(t.Context(), identity, confirmation.Token, match,
				func(context.Context, database.Querier, administration.Operation) (administration.AuditEvent, error) {
					return administration.AuditEvent{}, sentinel
				})
			require.EqualError(t, err, sentinel.Error())
		})
	}
}

func TestRC34ApplyExpiresAfterConfirmationRowLock(t *testing.T) {
	f := newRC34Fixture(t)
	target, email := f.account(t, users.RoleAdmin, b4Secret)
	access, session := f.login(t, email, b4Secret)
	op := rc34Update(target, `{"quota_bytes":"0"}`)
	out := f.issue(t, access, b4Code(t, b4Secret, 30*time.Second), op)
	operation := op.parse(t)

	_, err := f.admin.Exec(`UPDATE admin_confirmations SET expires_at=clock_timestamp()-interval '1 second'`)
	require.NoError(t, err)
	rc34AppError(t, f.confirmations.Apply(t.Context(), session, out.Token, operation, rc34UnexpectedChange), "invalid_confirmation")

	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	hash := sha256.Sum256([]byte(out.Token))
	_, err = f.admin.ExecContext(ctx, `UPDATE admin_confirmations SET expires_at=clock_timestamp()+interval '3 seconds'`)
	require.NoError(t, err)
	lock, err := f.admin.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback() }()
	var expires time.Time
	require.NoError(t, lock.QueryRowContext(ctx, `SELECT expires_at FROM admin_confirmations WHERE token_hash=$1 FOR UPDATE`, hash[:]).Scan(&expires))
	done := make(chan error, 1)
	go func() { done <- f.confirmations.Apply(ctx, session, out.Token, operation, rc34UnexpectedChange) }()
	rc33WaitBlocked(t, f.admin, f.tag, "WITH consumed AS (%DELETE FROM admin_confirmations%")
	var live bool
	require.NoError(t, lock.QueryRowContext(ctx, `SELECT $1::timestamptz > clock_timestamp()`, expires).Scan(&live))
	require.True(t, live)
	_, err = lock.ExecContext(ctx, `SELECT pg_sleep(GREATEST(0,EXTRACT(EPOCH FROM ($1::timestamptz-clock_timestamp()))))`, expires)
	require.NoError(t, err)
	require.NoError(t, lock.Commit())
	rc34AppError(t, <-done, "invalid_confirmation")
	f.assertState(t, target, 128, 1, 0)
}

func TestRC34ApplyConcurrent(t *testing.T) {
	f := newRC34Fixture(t)
	target, email := f.account(t, users.RoleAdmin, b4Secret)
	access, session := f.login(t, email, b4Secret)
	op := rc34Update(target, `{"quota_bytes":"0"}`)
	out := f.issue(t, access, b4Code(t, b4Secret, 30*time.Second), op)
	operation := op.parse(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	first, second := make(chan error, 1), make(chan error, 1)
	go func() {
		first <- f.confirmations.Apply(ctx, session, out.Token, operation, func(ctx context.Context, q database.Querier, op administration.Operation) (administration.AuditEvent, error) {
			close(entered)
			select {
			case <-release:
				return rc34ChangeQuota(ctx, q, op)
			case <-ctx.Done():
				return administration.AuditEvent{}, ctx.Err()
			}
		})
	}()
	select {
	case <-entered:
	case err := <-first:
		t.Fatalf("first apply exited before the barrier: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() { second <- f.confirmations.Apply(ctx, session, out.Token, operation, rc34UnexpectedChange) }()
	rc33WaitBlocked(t, f.admin, f.tag, rc34AdvisoryLock)
	close(release)
	require.NoError(t, <-first)
	rc34AppError(t, <-second, "invalid_confirmation")
	f.assertState(t, target, 0, 0, 1)
}

func TestRC34ApplyPreservesLastAdmin(t *testing.T) {
	f := newRC34Fixture(t)
	target, email := f.account(t, users.RoleAdmin, b4Secret)
	access, session := f.login(t, email, b4Secret)
	op := rc34Update(target, `{"role":"user"}`)
	out := f.issue(t, access, b4Code(t, b4Secret, 30*time.Second), op)
	err := f.confirmations.Apply(t.Context(), session, out.Token, op.parse(t),
		func(ctx context.Context, q database.Querier, op administration.Operation) (administration.AuditEvent, error) {
			role := op.Values().Role.Value
			_, err := q.ExecContext(ctx, `UPDATE users SET role=$2 WHERE id=$1`, op.TargetID(), role)
			return administration.AuditEvent{NewRole: &role}, err
		})
	rc34AppError(t, err, "last_active_admin")
	f.assertState(t, target, 128, 1, 0)
	_, err = f.verifier.VerifyAccess(t.Context(), access)
	require.NoError(t, err)
}

func TestRC34ApplyRechecksSessionAfterLock(t *testing.T) {
	for name, query := range map[string]string{
		"role":         `UPDATE users SET role='user' WHERE id=$1`,
		"blocked":      `UPDATE users SET blocked_at=clock_timestamp() WHERE id=$1`,
		"password":     `UPDATE users SET password_hash='changed fixture hash' WHERE id=$1`,
		"totp":         `UPDATE users SET otp_secret=NULL WHERE id=$1`,
		"family":       `UPDATE refresh_tokens SET revoked_at=clock_timestamp() WHERE user_id=$1`,
		"all_sessions": `UPDATE users SET security_version=security_version+1 WHERE id=$1`,
		"temporary":    `UPDATE users SET password_change_required=true WHERE id=$1`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newRC34Fixture(t)
			target, email := f.account(t, users.RoleAdmin, b4Secret)
			access, session := f.login(t, email, b4Secret)
			op := rc34Update(target, `{"quota_bytes":"0"}`)
			out := f.issue(t, access, b4Code(t, b4Secret, 30*time.Second), op)
			operation := op.parse(t)
			lock := f.holdAdminLock(t)
			_, err := lock.Exec(query, session.UserID)
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- f.confirmations.Apply(ctx, session, out.Token, operation, rc34UnexpectedChange) }()
			rc33WaitBlocked(t, f.admin, f.tag, rc34AdvisoryLock)
			require.NoError(t, lock.Commit())
			rc34AppError(t, <-done, "unauthorized")
			f.assertState(t, target, 128, 1, 0)
		})
	}
}

func TestRC34ApplyRollbackAndUnknownCommit(t *testing.T) {
	f := newRC34Fixture(t)
	target, email := f.account(t, users.RoleAdmin, b4Secret)
	access, session := f.login(t, email, b4Secret)
	op := rc34Update(target, `{"quota_bytes":"0"}`)
	out := f.issue(t, access, b4Code(t, b4Secret, 30*time.Second), op)
	operation := op.parse(t)
	err := f.confirmations.Apply(t.Context(), session, out.Token, operation, func(ctx context.Context, q database.Querier, op administration.Operation) (administration.AuditEvent, error) {
		event, err := rc34ChangeQuota(ctx, q, op)
		if err != nil {
			return event, err
		}
		return event, errors.New("injected operation error")
	})
	rc34AppError(t, err, "internal_error")
	f.assertState(t, target, 128, 1, 0)
	rc33DenyAudit(t, f.admin)
	err = f.confirmations.Apply(t.Context(), session, out.Token, operation, rc34ChangeQuota)
	rc34AppError(t, err, "internal_error")
	f.assertState(t, target, 128, 1, 0)
	rc33AllowAudit(t, f.admin)

	cfg, err := pgx.ParseConfig(f.dsn)
	require.NoError(t, err)
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	var commits atomic.Int32
	var dropped atomic.Bool
	cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &commitReplyDropConn{Conn: conn, commits: &commits, dropped: &dropped, dropAt: 1}, nil
	}
	faulty := stdlib.OpenDB(*cfg)
	defer func() { require.NoError(t, faulty.Close()) }()
	confirmations, err := administration.NewConfirmations(administration.New(faulty), f.auth, testJWTSecret)
	require.NoError(t, err)
	var unknown *administration.CommitOutcomeUnknown
	require.ErrorAs(t, confirmations.Apply(t.Context(), session, out.Token, operation, rc34ChangeQuota), &unknown)
	require.True(t, dropped.Load())
	var auditTarget uuid.UUID
	require.NoError(t, f.admin.QueryRow(`SELECT target_id FROM admin_audit WHERE id=$1`, unknown.OperationID).Scan(&auditTarget))
	require.Equal(t, target, auditTarget)
	f.assertState(t, target, 0, 0, 1)
	rc34AppError(t, f.confirmations.Apply(t.Context(), session, out.Token, operation, rc34UnexpectedChange), "invalid_confirmation")
}

func TestRC34PruneConfirmationsBatches(t *testing.T) {
	f := newRC34Fixture(t)
	target, _ := f.account(t, users.RoleAdmin, b4Secret)
	_, err := f.admin.Exec(`INSERT INTO admin_confirmations
		(token_hash, admin_id, family_id, security_version, expires_at, request_hmac)
		SELECT decode(md5(n::text)||md5(n::text),'hex'), $1, gen_random_uuid(), 1,
			clock_timestamp() + CASE WHEN n<=1003 THEN interval '-1 minute' ELSE interval '1 minute' END,
			decode(repeat('00',32),'hex')
		FROM generate_series(1,1004) AS n`, target)
	require.NoError(t, err)
	for _, tc := range []struct {
		batch   int
		deleted int64
	}{
		{-1, 0}, {9999, 1000}, {2, 2}, {2, 1}, {2, 0},
	} {
		n, err := f.confirmations.PruneExpired(t.Context(), tc.batch)
		require.NoError(t, err)
		require.Equal(t, tc.deleted, n)
	}
	f.assertState(t, target, 128, 1, 0)
}
