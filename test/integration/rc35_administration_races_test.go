//go:build integration

package integration

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const rc35UserLockQuery = "SELECT id FROM users WHERE id IN (%ORDER BY id FOR UPDATE"

func TestRC35AdminLastActiveAndConcurrentWrites(t *testing.T) {
	f := newRC34Fixture(t)
	firstID, firstEmail := f.account(t, users.RoleAdmin, b4Secret)
	firstAccess, firstSession := f.login(t, firstEmail, b4Secret)
	firstPath := rc35Users + "/" + firstID.String()
	for _, values := range []string{`{"blocked":true}`, `{"role":"user"}`} {
		op := rc34Update(firstID, values)
		token := rc35Issue(t, f, firstSession, op)
		rc35Send(f.h, rc35Request(t, f.h, "PATCH", firstPath, firstAccess, token, values)).check(t, 409, "last_active_admin")
	}
	require.Zero(t, rc33AuditCount(t, f.admin, "update_user"))
	_, err := f.verifier.VerifyAccess(t.Context(), firstAccess)
	require.NoError(t, err)

	secondID, secondEmail := f.account(t, users.RoleAdmin, b4Secret)
	secondAccess, secondSession := f.login(t, secondEmail, b4Secret)
	first := rc34Update(firstID, `{"blocked":true}`)
	second := rc34Update(secondID, `{"role":"user"}`)
	firstToken, secondToken := rc35Issue(t, f, firstSession, first), rc35Issue(t, f, secondSession, second)
	lock, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Rollback() })
	var lockedID uuid.UUID
	require.NoError(t, lock.QueryRow(`SELECT id FROM users WHERE id=$1 FOR UPDATE`, firstID).Scan(&lockedID))

	a := rc35Async(t, f.h, rc35Request(t, f.h, "PATCH", firstPath, firstAccess, firstToken, string(first.Values)))
	rc33WaitBlocked(t, f.admin, f.tag, rc35UserLockQuery)
	b := rc35Async(t, f.h, rc35Request(t, f.h, "PATCH", rc35Users+"/"+secondID.String(), secondAccess, secondToken, string(second.Values)))
	rc33WaitBlocked(t, f.admin, f.tag, rc34AdvisoryLock)
	require.NoError(t, lock.Commit())

	(<-a).check(t, 200, "")
	(<-b).check(t, 409, "last_active_admin")
	var active, confirmations int
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM users WHERE role='admin' AND blocked_at IS NULL`).Scan(&active))
	require.Equal(t, 1, active)
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM admin_confirmations`).Scan(&confirmations))
	require.Equal(t, 3, confirmations)
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "update_user"))
	_, err = f.verifier.VerifyAccess(t.Context(), firstAccess)
	require.ErrorIs(t, err, auth.ErrInvalidToken)
	_, err = f.verifier.VerifyAccess(t.Context(), secondAccess)
	require.NoError(t, err)
}

func TestRC35AdminRechecksAuthorityAfterWaiting(t *testing.T) {
	f := newRC34Fixture(t)
	actorID, email := f.account(t, users.RoleAdmin, b4Secret)
	access, session := f.login(t, email, b4Secret)
	f.account(t, users.RoleAdmin, "")
	target, _ := f.account(t, users.RoleUser, "")
	op := rc34Update(target, `{"quota_bytes":"0"}`)
	confirmation := rc35Issue(t, f, session, op)
	lock := f.holdAdminLock(t)
	_, err := lock.Exec(`UPDATE users SET role='user' WHERE id=$1`, actorID)
	require.NoError(t, err)
	result := rc35Async(t, f.h, rc35Request(t, f.h, "PATCH", rc35Users+"/"+target.String(), access, confirmation, string(op.Values)))
	rc33WaitBlocked(t, f.admin, f.tag, rc34AdvisoryLock)
	require.NoError(t, lock.Commit())
	(<-result).check(t, 401, "unauthorized")
	f.assertState(t, target, 128, 1, 0)
}

func TestRC35AdminQuotaWaitsForA02Reservation(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	access, session := f.login(t, email, b4Secret)
	target, _ := f.account(t, users.RoleUser, "")
	op := rc34Update(target, `{"quota_bytes":"63"}`)
	confirmation := rc35Issue(t, f, session, op)
	reserveDB := rc33Open(t, f.taggedDSN(t, "rc35_reserve"))
	repo, err := files.NewCapacityBoundUploadOperations(reserveDB, 1<<30)
	require.NoError(t, err)
	lock, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Rollback() })
	_, err = lock.Exec(`SELECT pg_advisory_xact_lock(1195595089)`)
	require.NoError(t, err)

	reserved := make(chan error, 1)
	id := uuid.New()
	go func() {
		reserved <- repo.CreatePendingUpload(t.Context(), target, id, files.UploadIntent{
			FileID: uuid.New(), StorageKey: storage.NewKey(), Name: "reserved.txt", TTL: time.Hour, ReserveBytes: 64,
		})
	}()
	rc33WaitBlocked(t, f.admin, "rc35_reserve", "SELECT pg_advisory_xact_lock(1195595089)")
	result := rc35Async(t, f.h, rc35Request(t, f.h, "PATCH", rc35Users+"/"+target.String(), access, confirmation, string(op.Values)))
	rc33WaitBlocked(t, f.admin, f.tag, rc35UserLockQuery)
	require.NoError(t, lock.Commit())
	require.NoError(t, <-reserved)
	(<-result).check(t, 409, "conflict")
	f.assertState(t, target, 128, 1, 0)
}

func TestRC35AdminSessionScopeAndPagination(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	access, actor := f.login(t, email, b4Secret)
	target, targetEmail := f.account(t, users.RoleUser, "")
	other, otherEmail := f.account(t, users.RoleUser, "")

	pair, err := f.auth.Login(t.Context(), targetEmail, testPassword, "", "target-private-ua")
	require.NoError(t, err)
	rotated, err := f.auth.Refresh(t.Context(), pair.RefreshToken, "target-private-ua")
	require.NoError(t, err)
	targetSession, err := f.verifier.VerifyAccess(t.Context(), rotated.AccessToken)
	require.NoError(t, err)
	foreign, err := f.auth.Login(t.Context(), otherEmail, testPassword, "", "other-private-ua")
	require.NoError(t, err)
	foreignSession, err := f.verifier.VerifyAccess(t.Context(), foreign.AccessToken)
	require.NoError(t, err)

	// Build 101 live families and separate inactive rows without repeated Argon2.
	_, err = f.admin.Exec(`INSERT INTO refresh_tokens
		(user_id,family_id,token_hash,user_agent,expires_at,family_expires_at,security_version,revoked_at)
		SELECT $1,gen_random_uuid(),sha256(uuid_send(gen_random_uuid())),'fixture-private-ua',
			CASE WHEN i=102 THEN now()-interval '1 minute' ELSE now()+interval '1 hour' END,
			now()+interval '2 hours',CASE WHEN i=103 THEN 0 ELSE $2 END,
			CASE WHEN i=104 THEN now() END FROM generate_series(1,104) i`, target, targetSession.SecurityVersion)
	require.NoError(t, err)

	path := rc35Users + "/" + target.String() + "/sessions"
	call := func(method, path, token string) rc35Result {
		t.Helper()
		return rc35Send(f.h, rc35Request(t, f.h, method, path, access, token, ""))
	}
	first := call("GET", path+"?limit=100", "").check(t, 200, "")
	p := decodeJSON[rc35Page](t, first.Body)
	require.Len(t, p.Items, 100)
	require.NotNil(t, p.NextCursor)
	require.Equal(t, p.Items[99]["family_id"], *p.NextCursor)
	second := call("GET", path+"?limit=100&cursor="+*p.NextCursor, "").check(t, 200, "")
	q := decodeJSON[rc35Page](t, second.Body)
	require.Len(t, q.Items, 2)
	require.Nil(t, q.NextCursor)
	seen := map[string]bool{}
	for _, family := range append(p.Items, q.Items...) {
		require.Len(t, family, 4)
		id := family["family_id"].(string)
		require.False(t, seen[id])
		seen[id] = true
	}
	require.True(t, seen[targetSession.FamilyID.String()])
	require.False(t, seen[foreignSession.FamilyID.String()])
	call("GET", path+"?limit=101", "").check(t, 400, "validation_error")
	call("GET", rc35Users+"/"+uuid.NewString()+"/sessions", "").check(t, 404, "not_found")

	op := rc34Operation{Action: administration.ActionRevokeSession, TargetID: target,
		FamilyID: &foreignSession.FamilyID, Values: []byte("{}")}
	token := rc35Issue(t, f, actor, op)
	call("DELETE", path+"/"+foreignSession.FamilyID.String(), token).check(t, 404, "not_found")
	call("DELETE", rc35Users+"/"+other.String()+"/sessions/"+foreignSession.FamilyID.String(), token).check(t, 409, "invalid_confirmation")
	require.Zero(t, rc33AuditCount(t, f.admin, "revoke_session"))
	_, err = f.verifier.VerifyAccess(t.Context(), foreign.AccessToken)
	require.NoError(t, err)

	op.FamilyID = &targetSession.FamilyID
	token = rc35Issue(t, f, actor, op)
	call("DELETE", path+"/"+targetSession.FamilyID.String(), token).check(t, 204, "")
	_, err = f.verifier.VerifyAccess(t.Context(), rotated.AccessToken)
	require.ErrorIs(t, err, auth.ErrInvalidToken)
	var version int64
	require.NoError(t, f.admin.QueryRow(`SELECT security_version FROM users WHERE id=$1`, target).Scan(&version))
	require.Equal(t, targetSession.SecurityVersion, version)
	var auditedFamily uuid.UUID
	require.NoError(t, f.admin.QueryRow(`SELECT family_id FROM admin_audit WHERE action='revoke_session' AND target_id=$1`, target).Scan(&auditedFamily))
	require.Equal(t, targetSession.FamilyID, auditedFamily)

	all := rc34Operation{Action: administration.ActionRevokeSessions, TargetID: target, Values: []byte("{}")}
	token = rc35Issue(t, f, actor, all)
	call("DELETE", path, token).check(t, 204, "")
	require.NoError(t, f.admin.QueryRow(`SELECT security_version FROM users WHERE id=$1`, target).Scan(&version))
	require.Equal(t, targetSession.SecurityVersion+1, version)
	empty := call("GET", path, "").check(t, 200, "")
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(empty.Body))
	_, err = f.verifier.VerifyAccess(t.Context(), foreign.AccessToken)
	require.NoError(t, err)
	for _, secret := range []string{pair.RefreshToken, rotated.RefreshToken, foreign.RefreshToken, token, "target-private-ua", "other-private-ua", "fixture-private-ua"} {
		require.NotContains(t, string(first.Body)+string(second.Body)+f.log.String(), secret)
	}
}

func TestRC35AdminRevocationWaitsForLoginAndRefresh(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rotate bool
		single bool
	}{
		{name: "login_all"},
		{name: "refresh_all", rotate: true},
		{name: "refresh_family", rotate: true, single: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRC34Fixture(t)
			_, email := f.account(t, users.RoleAdmin, b4Secret)
			access, actor := f.login(t, email, b4Secret)
			target, targetEmail := f.account(t, users.RoleUser, "")
			initial, err := f.auth.Login(t.Context(), targetEmail, testPassword, "", "")
			require.NoError(t, err)
			session, err := f.verifier.VerifyAccess(t.Context(), initial.AccessToken)
			require.NoError(t, err)
			op := rc34Operation{Action: administration.ActionRevokeSessions, TargetID: target, Values: []byte("{}")}
			path := rc35Users + "/" + target.String() + "/sessions"
			if tc.single {
				op.Action, op.FamilyID = administration.ActionRevokeSession, &session.FamilyID
				path += "/" + session.FamilyID.String()
			}
			confirmation := rc35Issue(t, f, actor, op)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			gate := b4CommitGate{database.NewTransactor(f.h.db), make(chan struct{}), make(chan struct{})}
			gated := auth.NewService(users.NewPostgresStore(f.h.db), auth.NewPostgresTokenStore(f.h.db), gate, f.verifier, testRefreshTTL)
			var issued auth.TokenPair
			issuance := make(chan error, 1)
			go func() {
				var err error
				if tc.rotate {
					issued, err = gated.Refresh(ctx, initial.RefreshToken, "")
				} else {
					issued, err = gated.Login(ctx, targetEmail, testPassword, "", "")
				}
				issuance <- err
			}()
			select {
			case <-gate.inserted:
			case err := <-issuance:
				t.Fatalf("issuance finished before the barrier: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			result := rc35Async(t, f.h, rc35Request(t, f.h, "DELETE", path, access, confirmation, ""))
			rc33WaitBlocked(t, f.admin, f.tag, rc35UserLockQuery)
			close(gate.release)
			require.NoError(t, <-issuance)
			(<-result).check(t, 204, "")

			var count int
			require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE user_id=$1 AND revoked_at IS NULL`, target).Scan(&count))
			require.Zero(t, count)
			_, err = f.verifier.VerifyAccess(t.Context(), issued.AccessToken)
			require.ErrorIs(t, err, auth.ErrInvalidToken)
			_, err = f.auth.Refresh(t.Context(), issued.RefreshToken, "")
			b4Unauthorized(t, err)
		})
	}
}

func TestRC35AdminRevocationCommitsBeforeLoginAndRefresh(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	access, actor := f.login(t, email, b4Secret)
	target, targetEmail := f.account(t, users.RoleUser, "")
	initial, err := f.auth.Login(t.Context(), targetEmail, testPassword, "", "")
	require.NoError(t, err)
	op := rc34Operation{Action: administration.ActionRevokeSessions, TargetID: target, Values: []byte("{}")}
	confirmation := rc35Issue(t, f, actor, op)
	login := b4Service(rc33Open(t, f.taggedDSN(t, "rc35_login_wait")))
	refresh := b4Service(rc33Open(t, f.taggedDSN(t, "rc35_refresh_wait")))

	// Pause revocation before COMMIT while it holds the target's user lock.
	_, err = f.admin.Exec(`CREATE FUNCTION rc35_pause_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(1717367941,35); RETURN NEW; END $$;
		CREATE TRIGGER rc35_pause_audit BEFORE INSERT ON admin_audit
		FOR EACH ROW EXECUTE FUNCTION rc35_pause_audit()`)
	require.NoError(t, err)
	lock, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Rollback() })
	_, err = lock.Exec(`SELECT pg_advisory_xact_lock(1717367941,35)`)
	require.NoError(t, err)
	path := rc35Users + "/" + target.String() + "/sessions"
	revoked := rc35Async(t, f.h, rc35Request(t, f.h, "DELETE", path, access, confirmation, "{}"))
	rc33WaitBlocked(t, f.admin, f.tag, "INSERT INTO admin_audit%")

	loggedIn, refreshed := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := login.Login(t.Context(), targetEmail, testPassword, "", "")
		loggedIn <- err
	}()
	go func() {
		_, err := refresh.Refresh(t.Context(), initial.RefreshToken, "")
		refreshed <- err
	}()
	rc33WaitBlocked(t, f.admin, "rc35_login_wait", "SELECT %FOR UPDATE")
	rc33WaitBlocked(t, f.admin, "rc35_refresh_wait", "SELECT %FOR UPDATE")
	require.NoError(t, lock.Commit())
	(<-revoked).check(t, 204, "")
	b4Unauthorized(t, <-loggedIn)
	b4Unauthorized(t, <-refreshed)

	var count int
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE user_id=$1`, target).Scan(&count))
	require.Equal(t, 1, count)
	fresh, err := f.auth.Login(t.Context(), targetEmail, testPassword, "", "")
	require.NoError(t, err)
	_, err = f.verifier.VerifyAccess(t.Context(), fresh.AccessToken)
	require.NoError(t, err)
}

func TestRC35AdminAuditRollbackAndUnknownCommit(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	access, actor := f.login(t, email, b4Secret)
	target, targetEmail := f.account(t, users.RoleUser, "")
	targetAccess, _ := f.login(t, targetEmail, "")
	op := rc34Update(target, `{"blocked":true,"quota_bytes":"0"}`)
	token := rc35Issue(t, f, actor, op)
	path := rc35Users + "/" + target.String()
	rc33DenyAudit(t, f.admin)
	rc35Send(f.h, rc35Request(t, f.h, "PATCH", path, access, token, string(op.Values))).check(t, 500, "internal_error")
	f.assertState(t, target, 128, 1, 0)
	_, err := f.verifier.VerifyAccess(t.Context(), targetAccess)
	require.NoError(t, err)
	rc33AllowAudit(t, f.admin)
	rc35Send(f.h, rc35Request(t, f.h, "PATCH", path, access, token, string(op.Values))).check(t, 200, "")

	newID := uuid.New()
	create, requestBody := rc35Create(newID, "commit@creation.test", "")
	token = rc35Issue(t, f, actor, create)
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
	t.Cleanup(func() { require.NoError(t, faulty.Close()) })
	h := newConfiguredDBHarness(t, f.h.db, nil, nil, false, func(deps *httpapi.Deps, authentication *auth.Service) {
		deps.Confirmations, err = administration.NewConfirmations(administration.New(faulty), authentication, testJWTSecret)
		require.NoError(t, err)
	})
	r := rc35Send(h, rc35Request(t, h, "POST", rc35Users, access, token, requestBody)).check(t, 500, "commit_outcome_unknown")
	require.True(t, dropped.Load())
	require.EqualValues(t, 1, commits.Load())
	require.Empty(t, r.Header.Get("Location"))
	type commitResult struct {
		OperationID uuid.UUID `json:"operation_id"`
	}
	outcome := decodeJSON[commitResult](t, r.Body)
	require.NotEqual(t, uuid.Nil, outcome.OperationID)
	require.NotEqual(t, newID, outcome.OperationID)
	synced := rc36Read(t, f.h, "audit?operation_id="+outcome.OperationID.String(), access, 200)
	entries := decodeJSON[rc35Page](t, synced.Body).Items
	require.Len(t, entries, 1)
	entry := entries[0]
	require.Equal(t, outcome.OperationID.String(), entry["operation_id"])
	require.Equal(t, newID.String(), entry["target_id"])
	require.Equal(t, "create_user", entry["action"])
	require.NotContains(t, string(synced.Body), rc35Temp)
	var targetID uuid.UUID
	require.NoError(t, f.admin.QueryRow(`SELECT target_id FROM admin_audit WHERE id=$1 AND action='create_user'`, outcome.OperationID).Scan(&targetID))
	require.Equal(t, newID, targetID)
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "create_user"))
	var quota int64
	require.NoError(t, f.admin.QueryRow(`SELECT quota_bytes FROM users WHERE id=$1`, newID).Scan(&quota))
	require.EqualValues(t, -1, quota)
	rc35Send(f.h, rc35Request(t, f.h, "POST", rc35Users, access, token, requestBody)).check(t, 409, "invalid_confirmation")
}
