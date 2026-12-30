//go:build integration

package integration

import (
	"context"
	"database/sql"
	"io"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

func TestRC3CleanSchema(t *testing.T) {
	db := isolatedMigrationDB(t)
	require.NoError(t, database.Up(t.Context(), db))
	require.NoError(t, upload.CheckReady(t.Context(), db))
	var role string
	var blocked, changeRequired bool
	require.NoError(t, db.QueryRow(`INSERT INTO users(email,password_hash)
		VALUES('new@test.invalid','fixture')
		RETURNING role, blocked_at IS NOT NULL, password_change_required`).Scan(&role, &blocked, &changeRequired))
	require.Equal(t, "user", role)
	require.False(t, blocked)
	require.False(t, changeRequired)

	for _, invalid := range []struct {
		role any
		code string
	}{{"owner", "23514"}, {"ADMIN", "23514"}, {nil, "23502"}} {
		_, err := db.Exec(`UPDATE users SET role=$1`, invalid.role)
		requireSQLState(t, err, invalid.code)
	}
	_, err := db.Exec(`UPDATE users SET role='admin'`)
	require.NoError(t, err)
	var predicate string
	require.NoError(t, db.QueryRow(`SELECT pg_get_expr(indpred,indrelid)
		FROM pg_index WHERE indexrelid='users_active_admin_idx'::regclass`).Scan(&predicate))
	require.Contains(t, predicate, "role = 'admin'")
	require.Contains(t, predicate, "blocked_at IS NULL")

	for _, row := range []struct {
		source, action string
	}{{"unknown", "create_user"}, {"web", "unknown"}, {"web", "revoke_session"}} {
		_, err := db.Exec(`INSERT INTO admin_audit(id,source,target_id,action)
			VALUES(gen_random_uuid(),$1,gen_random_uuid(),$2)`, row.source, row.action)
		requireSQLState(t, err, "23514")
	}
	_, err = db.Exec(`UPDATE schema_migrations SET dirty=true`)
	require.NoError(t, err)
	require.ErrorContains(t, upload.CheckReady(t.Context(), db), "clean schema 23")
}

// Create a B4 family and rotate it through the real service so both bearer and
// refresh validation exercise the normal token format.
func rc3Session(t *testing.T, db *sql.DB, owner uuid.UUID) auth.TokenPair {
	t.Helper()
	raw, hash, err := auth.GenerateRefreshToken()
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO refresh_tokens(user_id,family_id,token_hash,expires_at,family_expires_at,security_version,mfa)
		SELECT id,gen_random_uuid(),$2,now()+interval '1 hour',now()+interval '2 hours',
			security_version,otp_secret IS NOT NULL FROM users WHERE id=$1`, owner, hash)
	require.NoError(t, err)
	session, err := b4Service(db).Refresh(t.Context(), raw, "")
	require.NoError(t, err)
	return session
}

// Schema 15 is offline during the migration. Seed the RC2 token format before
// upgrading, then verify both credentials through the RC3 service.
func rc3LegacySession(t *testing.T, db *sql.DB, owner uuid.UUID) auth.TokenPair {
	t.Helper()
	raw, hash, err := auth.GenerateRefreshToken()
	require.NoError(t, err)
	family := uuid.New()
	now := time.Now()
	var version int64
	var mfa bool
	require.NoError(t, db.QueryRow(`SELECT security_version,COALESCE(otp_secret,'')<>'' FROM users WHERE id=$1`, owner).Scan(&version, &mfa))
	tokens := auth.NewPostgresTokenStore(db)
	active := auth.RefreshToken{
		ID: uuid.New(), UserID: owner, FamilyID: family, TokenHash: hash,
		ExpiresAt: now.Add(testRefreshTTL), FamilyExpiresAt: now.Add(48 * time.Hour),
		SecurityVersion: version, MFA: mfa,
	}
	old := active
	_, old.TokenHash, err = auth.GenerateRefreshToken()
	require.NoError(t, err)
	old.ID = uuid.New()
	require.NoError(t, tokens.Create(t.Context(), old))
	require.NoError(t, tokens.Revoke(t.Context(), old.ID, time.Now()))
	require.NoError(t, tokens.Create(t.Context(), active))
	access, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": owner.String(), "iss": "gocloudengine", "aud": []string{"gocloudengine-api"},
		"exp": now.Add(testTokenTTL).Unix(), "iat": now.Unix(), "jti": uuid.NewString(),
		"typ": "access", "sid": family.String(), "sv": version, "mfa": mfa,
	}).SignedString([]byte(testJWTSecret))
	require.NoError(t, err)
	return auth.TokenPair{AccessToken: access, RefreshToken: raw}
}

func TestRC3UpgradePreservesUsersAndSessions(t *testing.T) {
	db, owner := legacyMigrationFixture(t, 15)
	require.ErrorContains(t, upload.CheckReady(t.Context(), db), "clean schema 23")
	_, err := db.Exec(`UPDATE users SET quota_bytes=-1,otp_last_step=123,
		otp_secret_pending='PENDING',otp_pending_until=now()+interval '10 minutes' WHERE id=$1`, owner)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users(email,password_hash,quota_bytes) VALUES('second@test.invalid','other fixture',0)`)
	require.NoError(t, err)
	session := rc3LegacySession(t, db, owner)

	const usersQuery = `SELECT jsonb_agg(to_jsonb(u) - ARRAY['role','blocked_at','password_change_required','deletion_started_at','deleted_at','deletion_next_at','deletion_upload_cursor','deletion_file_cursor','deletion_folder_cursor','deletion_error_code','start_page'] ORDER BY id)::text FROM users u`
	const sessionsQuery = `SELECT jsonb_agg(to_jsonb(r) ORDER BY id)::text FROM refresh_tokens r`
	var usersBefore, usersAfter, sessionsBefore, sessionsAfter string
	require.NoError(t, db.QueryRow(usersQuery).Scan(&usersBefore))
	require.NoError(t, db.QueryRow(sessionsQuery).Scan(&sessionsBefore))

	require.NoError(t, database.Up(t.Context(), db))
	require.NoError(t, upload.CheckReady(t.Context(), db))
	require.NoError(t, db.QueryRow(usersQuery).Scan(&usersAfter))
	require.NoError(t, db.QueryRow(sessionsQuery).Scan(&sessionsAfter))
	require.Equal(t, usersBefore, usersAfter)
	require.Equal(t, sessionsBefore, sessionsAfter)
	var usersWithDefaults int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM users
		WHERE role='user' AND blocked_at IS NULL AND NOT password_change_required AND start_page='home'`).Scan(&usersWithDefaults))
	require.Equal(t, 2, usersWithDefaults)

	issuer := auth.NewTokenIssuer(testJWTSecret, testTokenTTL).WithSessionValidation(db)
	_, err = issuer.VerifyAccess(t.Context(), session.AccessToken)
	require.NoError(t, err)
	_, err = b4Service(db).Refresh(t.Context(), session.RefreshToken, "")
	require.NoError(t, err)
}

func TestRC3SecurityChange(t *testing.T) {
	db := isolatedMigrationDB(t)
	require.NoError(t, database.Up(t.Context(), db))
	issuer := auth.NewTokenIssuer(testJWTSecret, testTokenTTL).WithSessionValidation(db)

	for _, tc := range []struct {
		name             string
		initiallyBlocked bool
		set              string
		wantRevoked      bool
	}{
		{name: "role", set: "role='admin'", wantRevoked: true},
		{name: "block", set: "blocked_at=now()", wantRevoked: true},
		{name: "unblock", initiallyBlocked: true, set: "blocked_at=NULL", wantRevoked: true},
		{name: "email", set: "email='updated@test.invalid'", wantRevoked: true},
		{name: "explicit_revoke", set: "security_version=security_version+1", wantRevoked: true},
		{name: "combined", set: "role='admin',blocked_at=now(),password_hash='replacement',security_version=security_version+1", wantRevoked: true},
		{name: "unchanged", set: "email=email,role=role,blocked_at=NULL,password_hash=password_hash,otp_secret=otp_secret,security_version=security_version"},
		{name: "unchanged_blocked", initiallyBlocked: true, set: "role=role,blocked_at=blocked_at"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner := uuid.New()
			_, err := db.Exec(`INSERT INTO users(id,email,password_hash,blocked_at,security_version,
				otp_secret,otp_last_step,otp_secret_pending,otp_pending_until)
				VALUES($1,$2,'fixture',CASE WHEN $3::boolean THEN now() END,10,$4,123,'PENDING',now()+interval '10 minutes')`,
				owner, owner.String()+"@test.invalid", tc.initiallyBlocked, b4Secret)
			require.NoError(t, err)
			var sessions []auth.TokenPair
			if !tc.initiallyBlocked {
				sessions = []auth.TokenPair{rc3Session(t, db, owner), rc3Session(t, db, owner)}
			}
			_, err = db.Exec(`UPDATE users SET `+tc.set+` WHERE id=$1`, owner)
			require.NoError(t, err)
			var version, lastStep int64
			var active int
			var secret string
			var pending sql.NullString
			var pendingUntil sql.NullTime
			require.NoError(t, db.QueryRow(`SELECT security_version,otp_secret,otp_last_step,otp_secret_pending,otp_pending_until,
				(SELECT count(*) FROM refresh_tokens WHERE user_id=$1 AND revoked_at IS NULL)
				FROM users WHERE id=$1`, owner).Scan(&version, &secret, &lastStep, &pending, &pendingUntil, &active))
			require.Equal(t, b4Secret, secret)
			require.EqualValues(t, 123, lastStep)
			if tc.wantRevoked {
				require.EqualValues(t, 11, version)
				require.Zero(t, active)
				require.False(t, pending.Valid)
				require.False(t, pendingUntil.Valid)
			} else {
				require.EqualValues(t, 10, version)
				require.Equal(t, len(sessions), active)
				require.Equal(t, sql.NullString{String: "PENDING", Valid: true}, pending)
				require.True(t, pendingUntil.Valid)
			}
			for _, session := range sessions {
				_, accessErr := issuer.VerifyAccess(t.Context(), session.AccessToken)
				_, refreshErr := b4Service(db).Refresh(t.Context(), session.RefreshToken, "")
				if tc.wantRevoked {
					require.ErrorIs(t, accessErr, auth.ErrInvalidToken)
					b4Unauthorized(t, refreshErr)
				} else {
					require.NoError(t, accessErr)
					require.NoError(t, refreshErr)
				}
			}
		})
	}
}

func TestRC3AuditRetention(t *testing.T) {
	db := isolatedMigrationDB(t)
	require.NoError(t, database.Up(t.Context(), db))
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()

	const retention = int64(90 * 24 * time.Hour / time.Microsecond)
	boundary, newer := uuid.New(), uuid.New()
	_, err = tx.Exec(`INSERT INTO admin_audit(id,occurred_at,source,target_id,action)
		SELECT gen_random_uuid(),transaction_timestamp()-interval '2160 hours'-i*interval '1 microsecond',
			'cli',gen_random_uuid(),'create_user' FROM generate_series(1,1002) i`)
	require.NoError(t, err)
	_, err = tx.Exec(`INSERT INTO admin_audit(id,occurred_at,source,target_id,action)
		SELECT id,transaction_timestamp()-interval '2160 hours'+delta, 'cli',gen_random_uuid(),'create_user'
		FROM (VALUES ($1::uuid,interval '0'),($2::uuid,interval '1 microsecond')) AS events(id,delta)`, boundary, newer)
	require.NoError(t, err)

	for _, call := range []struct {
		retention, batch any
		want             int
	}{
		{nil, 1000, 0}, {0, 1000, 0}, {retention, nil, 0}, {retention, -1, 0},
		{retention, 1, 1}, {retention, 100000, 1000}, {retention, 1000, 1}, {retention, 1000, 0},
	} {
		var removed int
		require.NoError(t, tx.QueryRow(`SELECT prune_admin_audit($1,$2)`, call.retention, call.batch).Scan(&removed))
		require.Equal(t, call.want, removed)
	}
	var survivors int
	require.NoError(t, tx.QueryRow(`SELECT count(*) FROM admin_audit WHERE id IN ($1,$2)`, boundary, newer).Scan(&survivors))
	require.Equal(t, 2, survivors)
}

func TestRC3RuntimeGrants(t *testing.T) {
	ctx := t.Context()
	name := "rc3_grants_" + uuid.NewString()[:8]
	_, err := testDB.ExecContext(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := testDB.ExecContext(ctx, "DROP DATABASE "+name)
		require.NoError(t, err)
	})
	script, err := os.ReadFile("../../deploy/postgres/roles.sql")
	require.NoError(t, err)
	const scriptPath = "/tmp/rc3_roles.sql"
	require.NoError(t, testContainer.CopyToContainer(ctx, script, scriptPath, 0o600))
	const runtimePassword, migrationPassword = "rc3_runtime_fixture", "rc3_migration_fixture"
	grants := func() {
		code, output, err := testContainer.Exec(ctx, []string{
			"env", "GCE_RUNTIME_PASSWORD=" + runtimePassword, "GCE_MIGRATION_PASSWORD=" + migrationPassword,
			"psql", "-X", "-U", "gocloud", "-d", name, "-v", "ON_ERROR_STOP=1", "-f", scriptPath,
		}, tcexec.Multiplexed())
		require.NoError(t, err)
		body, err := io.ReadAll(output)
		require.NoError(t, err)
		require.Zero(t, code, string(body))
	}
	open := func(role, password string) *sql.DB {
		dsn, err := url.Parse(testDSN)
		require.NoError(t, err)
		dsn.Path, dsn.User = "/"+name, url.UserPassword(role, password)
		db, err := database.Open(ctx, dsn.String())
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		return db
	}
	grants()
	migration := open("gce_migration", migrationPassword)
	require.NoError(t, database.Up(ctx, migration))
	grants()

	runtime := open("gce_runtime", runtimePassword)
	require.NoError(t, database.CheckRuntimeRole(ctx, runtime))
	id, owner := uuid.New(), uuid.New()
	_, err = runtime.Exec(`INSERT INTO users(id,email,password_hash) VALUES($1,'admin@test.invalid','fixture')`, owner)
	require.NoError(t, err)
	var version int
	require.NoError(t, runtime.QueryRow(`UPDATE users SET role='admin' WHERE id=$1 RETURNING security_version`, owner).Scan(&version))
	require.Equal(t, 2, version)
	var stampedByDB bool
	require.NoError(t, runtime.QueryRow(`INSERT INTO admin_audit(id,source,target_id,action)
		VALUES($1,'cli',$2,'create_user') RETURNING occurred_at BETWEEN statement_timestamp() AND clock_timestamp()`, id, owner).Scan(&stampedByDB))
	require.True(t, stampedByDB)
	for _, statement := range []string{
		`INSERT INTO admin_audit(id,occurred_at,source,target_id,action)
			VALUES(gen_random_uuid(),now(),'cli',gen_random_uuid(),'create_user')`,
		`UPDATE admin_audit SET source='web'`,
		`DELETE FROM admin_audit`,
		`TRUNCATE admin_audit`,
		`UPDATE admin_confirmations SET expires_at=now()`,
		`DELETE FROM upload_operations`,
		`UPDATE schema_migrations SET dirty=true`,
		`UPDATE personal_api_keys SET permissions=15`,
		`UPDATE personal_api_keys SET secret_hash=decode(repeat('00',32),'hex')`,
		`UPDATE personal_api_keys SET expires_at=now()`,
		`TRUNCATE personal_api_keys`,
	} {
		_, err := runtime.Exec(statement)
		requireSQLState(t, err, "42501")
	}

	for _, signature := range []string{"prune_admin_audit(bigint,integer)", "guard_security_change()", "invalidate_user_keys()", "record_key_change()", "protect_upload_key()"} {
		var publicExecute bool
		require.NoError(t, migration.QueryRow(`SELECT EXISTS (SELECT FROM aclexplode(coalesce(proacl,acldefault('f',proowner)))
			WHERE grantee=0 AND privilege_type='EXECUTE')
			FROM pg_proc WHERE oid=$1::regprocedure`, signature).Scan(&publicExecute))
		require.False(t, publicExecute, signature)
	}

	_, err = migration.Exec(`INSERT INTO admin_audit(id,occurred_at,source,target_id,action)
		VALUES(gen_random_uuid(),now()-interval '1 day','cli',$1,'create_user')`, owner)
	require.NoError(t, err)
	var removed int
	require.NoError(t, runtime.QueryRow(`SELECT prune_admin_audit(3600000000,1)`).Scan(&removed))
	require.Equal(t, 1, removed)

	hash := make([]byte, 32)
	_, err = runtime.Exec(`INSERT INTO admin_confirmations(token_hash,admin_id,family_id,security_version,expires_at,request_hmac)
		VALUES($1,$2,gen_random_uuid(),$3,now()+interval '2 minutes',$1)`, hash[:31], owner, version)
	requireSQLState(t, err, "23514")
	_, err = runtime.Exec(`INSERT INTO admin_confirmations(token_hash,admin_id,family_id,security_version,expires_at,request_hmac)
		VALUES($1,$2,gen_random_uuid(),$3,now()+interval '2 minutes',$1)`, hash, owner, version)
	require.NoError(t, err)
	var consumed uuid.UUID
	const consume = `DELETE FROM admin_confirmations WHERE token_hash=$1 RETURNING admin_id`
	require.NoError(t, runtime.QueryRow(consume, hash).Scan(&consumed))
	require.Equal(t, owner, consumed)
	require.ErrorIs(t, runtime.QueryRow(consume, hash).Scan(&consumed), sql.ErrNoRows)
}
