//go:build integration

package integration

import (
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func rc33User(t *testing.T, db *sql.DB, email string) users.User {
	t.Helper()
	u, err := users.NewService(users.NewPostgresStore(db), 128).Create(t.Context(), email, testPassword, 0)
	require.NoError(t, err)
	return u
}

func rc33CheckSession(t *testing.T, db *sql.DB, pair auth.TokenPair, revoked bool) {
	t.Helper()
	issuer := auth.NewTokenIssuer(testJWTSecret, testTokenTTL).WithSessionValidation(db)
	_, err := issuer.VerifyAccess(t.Context(), pair.AccessToken)
	var revokedAt *time.Time
	require.NoError(t, db.QueryRow(`SELECT revoked_at FROM refresh_tokens WHERE token_hash=$1`,
		auth.HashRefreshToken(pair.RefreshToken)).Scan(&revokedAt))
	if revoked {
		require.Error(t, err)
		require.NotNil(t, revokedAt)
		_, err := b4Service(db).Refresh(t.Context(), pair.RefreshToken, "")
		b4Unauthorized(t, err)
	} else {
		require.NoError(t, err)
		require.Nil(t, revokedAt)
	}
}

func rc33RequiresPasswordChange(t *testing.T, db *sql.DB, email, password string) {
	t.Helper()
	pair, err := b4Service(db).Login(t.Context(), email, password, "", "")
	var appErr *apperr.Error
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, "password_change_required", appErr.Code)
	require.Empty(t, pair)
}

func TestRC33OperatorCLI(t *testing.T) {
	binary := rc33BuildCLI(t)
	f := newRC33DB(t, true)
	root := t.TempDir()
	ctx := t.Context()
	call := func(input string, args ...string) (string, error) {
		out, err := rc33CLI(ctx, binary, root, f.dsn, input, args...).CombinedOutput()
		if input != "" && strings.Contains(string(out), strings.TrimSpace(input)) {
			t.Fatal("CLI disclosed a password")
		}
		return string(out), err
	}
	run := func(input string, args ...string) string {
		t.Helper()
		out, err := call(input, args...)
		require.NoError(t, err, out)
		return out
	}

	legacy := rc33User(t, f.admin, "legacy@example.com")
	pair, err := b4Service(f.admin).Login(ctx, legacy.Email, testPassword, "", "")
	require.NoError(t, err)
	pool, err := resource.NewPool(1, 0)
	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, rc33SetupRequest(ctx, rc33Setup(t, f.admin, pool), "someone@example.com", rc33Token))
	require.Contains(t, run("", "status"), "app user promote-admin --email")
	blocked := rc33User(t, f.admin, "blocked@example.com")
	_, err = f.admin.Exec(`UPDATE users SET blocked_at=clock_timestamp() WHERE id=$1`, blocked.ID)
	require.NoError(t, err)
	other := rc33User(t, f.admin, "other@example.com")

	for _, email := range []string{"missing@example.com", blocked.Email} {
		_, err := call("", "promote-admin", "--email", email)
		require.Error(t, err)
	}
	rc33DenyAudit(t, f.admin)
	out, err := call("", "promote-admin", "--email", legacy.Email)
	require.Error(t, err)
	require.Contains(t, out, "could not record administrative audit")
	rc33CheckSession(t, f.admin, pair, false)
	rc33AllowAudit(t, f.admin)

	run("", "promote-admin", "--email", "  "+strings.ToUpper(legacy.Email)+" ")
	rc33CheckSession(t, f.admin, pair, true)
	freshPair, err := b4Service(f.admin).Login(ctx, legacy.Email, testPassword, "", "")
	require.NoError(t, err)
	run("", "promote-admin", "--email", legacy.Email)
	rc33CheckSession(t, f.admin, freshPair, false)
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "promote_admin"))
	out, err = call("", "promote-admin", "--email", other.Email)
	require.Error(t, err)
	require.Contains(t, out, "an active administrator already exists")
	require.Contains(t, run("", "status"), "An active administrator is configured")

	for _, test := range []struct {
		email string
		flags []string
		quota int64
	}{
		{"default@example.com", nil, 128},
		{"zero-create@example.com", []string{"--quota-bytes", "0"}, 128},
		{"unlimited@example.com", []string{"--unlimited"}, -1},
		{"max@example.com", []string{"--quota-bytes", "9223372036854775807"}, 1<<63 - 1},
	} {
		run(testPassword+"\n", append([]string{"create", "--email", test.email, "--password-stdin"}, test.flags...)...)
		account, err := users.NewPostgresStore(f.admin).ByEmail(ctx, test.email)
		require.NoError(t, err)
		require.True(t, account.PasswordChangeRequired)
		require.Equal(t, users.RoleUser, account.Role)
		require.Equal(t, test.quota, account.QuotaBytes)
	}
	_, err = call(testPassword, "create", "--email", "overflow@example.com", "--password-stdin", "--quota-bytes", "9223372036854775808")
	require.Error(t, err)
	rc33RequiresPasswordChange(t, f.admin, "default@example.com", testPassword)
	_, err = b4Service(f.admin).CompletePasswordChange(ctx, "default@example.com", testPassword, rc32NewPassword, "", "")
	require.NoError(t, err)
	for _, test := range []struct {
		flags    []string
		from, to int64
	}{
		{[]string{"--quota-bytes", "0"}, 128, 0},
		{[]string{"--unlimited"}, 0, -1},
	} {
		run("", append([]string{"set-quota", "--email", "default@example.com"}, test.flags...)...)
		var audited bool
		require.NoError(t, f.admin.QueryRow(`SELECT EXISTS (SELECT FROM admin_audit
			WHERE source='cli' AND action='update_user' AND old_quota_bytes=$1 AND new_quota_bytes=$2)`,
			test.from, test.to).Scan(&audited))
		require.True(t, audited)
	}
	require.Equal(t, 4, rc33AuditCount(t, f.admin, "create_user"))

	_, err = f.admin.Exec(`UPDATE users SET otp_secret=$2 WHERE id=$1`, legacy.ID, b4Secret)
	require.NoError(t, err)
	used := b4Code(t, b4Secret, 0)
	pair, err = b4Service(f.admin).Login(ctx, legacy.Email, testPassword, used, "")
	require.NoError(t, err)
	_, err = f.admin.Exec(`UPDATE users SET otp_secret_pending=$2,otp_pending_until=now()+interval '10 minutes' WHERE id=$1`, legacy.ID, b4Secret)
	require.NoError(t, err)
	store := users.NewPostgresStore(f.admin)
	before, err := store.ByID(ctx, legacy.ID)
	require.NoError(t, err)
	const temporary = "temporary operator password"

	rc33DenyAudit(t, f.admin)
	for _, args := range [][]string{
		{"create", "--email", "rollback@example.com", "--password-stdin"},
		{"reset-password", "--email", legacy.Email, "--password-stdin"},
		{"set-quota", "--email", legacy.Email, "--quota-bytes", "0"},
	} {
		out, err := call(temporary, args...)
		require.Error(t, err)
		require.Contains(t, out, "could not record administrative audit")
	}
	afterFailure, err := store.ByID(ctx, legacy.ID)
	require.NoError(t, err)
	require.Equal(t, before.SecurityVersion, afterFailure.SecurityVersion)
	require.Equal(t, before.QuotaBytes, afterFailure.QuotaBytes)
	require.False(t, afterFailure.PasswordChangeRequired)
	_, err = store.ByEmail(ctx, "rollback@example.com")
	require.True(t, apperr.IsNotFound(err))
	rc33CheckSession(t, f.admin, pair, false)
	rc33AllowAudit(t, f.admin)

	run(temporary+"\r\n", "reset-password", "--email", strings.ToUpper(legacy.Email), "--password-stdin")
	rc33CheckSession(t, f.admin, pair, true)
	rc33RequiresPasswordChange(t, f.admin, legacy.Email, temporary)
	after, err := store.ByID(ctx, legacy.ID)
	require.NoError(t, err)
	require.True(t, after.OTPSecret == before.OTPSecret)
	require.Equal(t, before.OTPLastStep, after.OTPLastStep)
	require.True(t, after.OTPSecretPending == "", "pending enrollment was retained")
	require.Nil(t, after.OTPPendingUntil)
	_, err = b4Service(f.admin).CompletePasswordChange(ctx, legacy.Email, temporary, rc32NewPassword, used, "")
	b4Unauthorized(t, err)
	_, err = b4Service(f.admin).CompletePasswordChange(ctx, legacy.Email, temporary, rc32NewPassword, b4Code(t, b4Secret, 30*time.Second), "")
	require.NoError(t, err)
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "reset_password"))
}

func TestRC33ConcurrentPromotion(t *testing.T) {
	f := newRC33DB(t, false)
	a := rc33User(t, f.admin, "first@example.com")
	b := rc33User(t, f.admin, "second@example.com")
	first := administration.New(rc33Open(t, f.taggedDSN(t, "rc33_promote_a")))
	second := administration.New(rc33Open(t, f.taggedDSN(t, "rc33_promote_b")))

	blocker, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	_, err = blocker.Exec(`SELECT id FROM users WHERE id=$1 FOR UPDATE`, a.ID)
	require.NoError(t, err)
	results := make(chan error, 2)
	go func() { results <- first.PromoteAdmin(t.Context(), a.Email) }()
	rc33WaitBlocked(t, f.admin, "rc33_promote_a", "SELECT %FOR UPDATE")
	go func() { results <- second.PromoteAdmin(t.Context(), b.Email) }()
	rc33WaitBlocked(t, f.admin, "rc33_promote_b", "SELECT pg_advisory_xact_lock%")
	require.NoError(t, blocker.Commit())
	for range 2 {
		err := <-results
		if err != nil {
			require.ErrorContains(t, err, "an active administrator already exists")
		}
	}
	var count int
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM users WHERE role='admin' AND blocked_at IS NULL`).Scan(&count))
	require.Equal(t, 1, count)
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "promote_admin"))
	u, err := users.NewPostgresStore(f.admin).ByID(t.Context(), a.ID)
	require.NoError(t, err)
	require.Equal(t, users.RoleAdmin, u.Role)
}

func TestRC33QuotaWaitsForA02Reservation(t *testing.T) {
	f := newRC33DB(t, false)
	owner := rc33User(t, f.admin, "quota@example.com")
	reserveDB := rc33Open(t, f.taggedDSN(t, "rc33_reservation"))
	quotaDB := rc33Open(t, f.taggedDSN(t, "rc33_quota"))
	repo, err := files.NewCapacityBoundUploadOperations(reserveDB, 1<<30)
	require.NoError(t, err)

	blocker, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	_, err = blocker.Exec(`SELECT pg_advisory_xact_lock(1195595089)`)
	require.NoError(t, err)
	id := uuid.New()
	reserved, quota := make(chan error, 1), make(chan error, 1)
	go func() {
		reserved <- repo.CreatePendingUpload(t.Context(), owner.ID, id, files.UploadIntent{
			FileID: uuid.New(), StorageKey: storage.NewKey(), Name: "reserved.txt", TTL: time.Hour, ReserveBytes: 64,
		})
	}()
	rc33WaitBlocked(t, f.admin, "rc33_reservation", "SELECT pg_advisory_xact_lock(1195595089)")
	go func() { quota <- administration.New(quotaDB).SetQuota(t.Context(), owner.Email, 63) }()
	rc33WaitBlocked(t, f.admin, "rc33_quota", "SELECT %FOR UPDATE")
	require.NoError(t, blocker.Commit())
	require.NoError(t, <-reserved)
	require.ErrorContains(t, <-quota, "active upload reservations")
	require.Zero(t, rc33AuditCount(t, f.admin, "update_user"))
	var current int64
	require.NoError(t, f.admin.QueryRow(`SELECT quota_bytes FROM users WHERE id=$1`, owner.ID).Scan(&current))
	require.Equal(t, owner.QuotaBytes, current)
}

func TestRC33CommitOutcomeReportsOperationID(t *testing.T) {
	f := newRC33DB(t, false)
	u := rc33User(t, f.admin, "commit@example.com")
	_, err := f.admin.Exec(`CREATE FUNCTION rc33_reject_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected commit error'; END $$;
		CREATE CONSTRAINT TRIGGER rc33_reject_commit AFTER INSERT ON admin_audit
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION rc33_reject_commit()`)
	require.NoError(t, err)
	err = administration.New(f.admin).PromoteAdmin(t.Context(), u.Email)
	var outcome *administration.CommitOutcomeUnknown
	require.ErrorAs(t, err, &outcome)
	require.NotEqual(t, uuid.Nil, outcome.OperationID)
	require.ErrorContains(t, err, outcome.OperationID.String())
	require.Zero(t, rc33AuditCount(t, f.admin, "promote_admin"))
	after, err := users.NewPostgresStore(f.admin).ByID(t.Context(), u.ID)
	require.NoError(t, err)
	require.Equal(t, users.RoleUser, after.Role)
}
