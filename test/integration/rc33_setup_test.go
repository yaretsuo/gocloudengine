//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/users"
	"github.com/yaretsuo/gocloudengine/internal/web"
)

const rc33Token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type rc33DB struct {
	admin *sql.DB
	dsn   string
}

func newRC33DB(t *testing.T, oci bool) rc33DB {
	t.Helper()
	ctx := t.Context()
	name := "rc33_" + uuid.NewString()[:8]
	_, err := testDB.ExecContext(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := testDB.ExecContext(ctx, "DROP DATABASE "+name)
		require.NoError(t, err)
	})
	dsn, err := url.Parse(testDSN)
	require.NoError(t, err)
	dsn.Path = "/" + name
	db, err := database.Open(ctx, dsn.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, database.Up(ctx, db))
	if oci {
		runRC33SQLScript(t, name, "../../deploy/postgres/roles.sql",
			"\\setenv GCE_RUNTIME_PASSWORD rc33_runtime_fixture\n\\setenv GCE_MIGRATION_PASSWORD rc33_migration_fixture\n")
		runRC33SQLScript(t, name, "../../deploy/oci/installation.sql", "")
		dsn.User = url.UserPassword("gce_runtime", "rc33_runtime_fixture")
	}
	return rc33DB{db, dsn.String()}
}

func runRC33SQLScript(t *testing.T, dbName, path, prelude string) {
	t.Helper()
	script, err := os.ReadFile(path)
	require.NoError(t, err)
	if testContainer == nil {
		dsn, err := url.Parse(testDSN)
		require.NoError(t, err)
		dsn.Path = "/" + dbName
		cmd := exec.CommandContext(t.Context(), "psql", "-X", "-d", dsn.String(), "-v", "ON_ERROR_STOP=1")
		cmd.Stdin = bytes.NewReader(append([]byte(prelude), script...))
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, string(output))
		return
	}
	dest := "/tmp/rc33-" + uuid.NewString() + ".sql"
	require.NoError(t, testContainer.CopyToContainer(t.Context(), append([]byte(prelude), script...), dest, 0o600))
	status, out, err := testContainer.Exec(t.Context(), []string{
		"psql", "-X", "-U", "gocloud", "-d", dbName, "-v", "ON_ERROR_STOP=1", "-f", dest,
	}, tcexec.Multiplexed())
	require.NoError(t, err)
	body, err := io.ReadAll(out)
	require.NoError(t, err)
	require.Zero(t, status, string(body))
}

func (f rc33DB) taggedDSN(t *testing.T, tag string) string {
	t.Helper()
	dsn, err := url.Parse(f.dsn)
	require.NoError(t, err)
	q := dsn.Query()
	q.Set("application_name", tag)
	// Every admin write must explicitly override the database default.
	q.Set("default_transaction_isolation", "serializable")
	dsn.RawQuery = q.Encode()
	return dsn.String()
}

func rc33Open(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := database.Open(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func rc33BuildCLI(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "app")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-p=2", "-o", binary, "../../cmd/app")
	msg, err := cmd.CombinedOutput()
	require.NoError(t, err, string(msg))
	return binary
}

func rc33CLI(ctx context.Context, binary, root, dsn, input string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, binary, append([]string{"user"}, args...)...)
	cmd.Dir = root
	cmd.Env = []string{
		"DATABASE_URL=" + dsn, "DEFAULT_QUOTA_BYTES=128", "STORAGE_ROOT=" + root,
		"APP_ENV=oci", "PUBLIC_BASE_URL=http://127.0.0.1:8080", "SETUP_TOKEN_HASH=" + rc33TokenHash(),
	}
	cmd.Stdin = strings.NewReader(input)
	return cmd
}

func rc33TokenHash() string {
	digest := sha256.Sum256([]byte(rc33Token))
	return hex.EncodeToString(digest[:])
}

func rc33Setup(t *testing.T, db *sql.DB, pool *resource.Pool) *web.Installation {
	t.Helper()
	return &web.Installation{DB: db, Admin: administration.New(db), Passwords: pool, TokenHash: rc33TokenHash()}
}

func rc33SetupRequest(ctx context.Context, setup *web.Installation, email, token string) int {
	form := url.Values{"email": {email}, "password": {testPassword}, "confirm_password": {testPassword}, "token": {token}}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/setup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	setup.ServeHTTP(rec, req)
	return rec.Code
}

func rc33WaitBlocked(t *testing.T, db *sql.DB, tag, query string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.Eventually(t, func() bool {
		var waiting bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE application_name=$1 AND query LIKE $2 AND cardinality(pg_blocking_pids(pid))>0)`, tag, query).Scan(&waiting)
		return err == nil && waiting
	}, 5*time.Second, 5*time.Millisecond, "%s did not wait for %s", tag, query)
}

func rc33AuditCount(t *testing.T, db *sql.DB, action string) int {
	t.Helper()
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM admin_audit WHERE action=$1`, action).Scan(&count))
	return count
}

func rc33DenyAudit(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`ALTER TABLE admin_audit ADD CONSTRAINT rc33_deny_audit CHECK (false) NOT VALID`)
	require.NoError(t, err)
}

func rc33AllowAudit(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`ALTER TABLE admin_audit DROP CONSTRAINT rc33_deny_audit`)
	require.NoError(t, err)
}

func TestRC33Setup(t *testing.T) {
	binary := rc33BuildCLI(t)
	t.Run("token_audit_rollback_and_permanent_password", func(t *testing.T) {
		f := newRC33DB(t, true)
		db := rc33Open(t, f.dsn)
		require.NoError(t, database.CheckRuntimeRole(t.Context(), db))
		var serverVersion string
		require.NoError(t, db.QueryRow(`SHOW server_version`).Scan(&serverVersion))
		t.Logf("PostgreSQL %s", serverVersion)
		pool, err := resource.NewPool(1, 2)
		require.NoError(t, err)
		setup := rc33Setup(t, db, pool)
		const email = "bootstrap@example.com"
		status, err := setup.Admin.OperatorStatus(t.Context(), true)
		require.NoError(t, err)
		require.Contains(t, status, "Use /setup")
		require.Equal(t, http.StatusForbidden, rc33SetupRequest(t.Context(), setup, email, strings.Repeat("x", 64)))
		for _, invalid := range []string{"", "-1", "0", "1.5", "1e2", "8589934592", "9223372036854775808"} {
			form := url.Values{"email": {email}, "password": {testPassword}, "confirm_password": {testPassword},
				"token": {rc33Token}, "quota_mode": {"limited"}, "quota_gib": {invalid}}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/setup", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			setup.ServeHTTP(rec, req)
			require.Equal(t, http.StatusBadRequest, rec.Code, invalid)
		}
		rc33DenyAudit(t, f.admin)
		require.Equal(t, http.StatusInternalServerError, rc33SetupRequest(t.Context(), setup, email, rc33Token))
		pending, err := administration.InstallationPending(t.Context(), db)
		require.NoError(t, err)
		require.True(t, pending)
		require.Zero(t, rc33AuditCount(t, db, "bootstrap_admin"))
		rc33AllowAudit(t, f.admin)
		require.Equal(t, http.StatusSeeOther, rc33SetupRequest(t.Context(), setup, email, rc33Token))
		account, err := users.NewPostgresStore(db).ByEmail(t.Context(), email)
		require.NoError(t, err)
		require.Equal(t, users.RoleAdmin, account.Role)
		require.False(t, account.PasswordChangeRequired)
		_, err = b4Service(db).Login(t.Context(), email, testPassword, "", "")
		require.NoError(t, err)
		var auditOK bool
		require.NoError(t, db.QueryRow(`SELECT source='setup' AND actor_id IS NULL AND target_id=$1
			AND new_role='admin' AND new_email=$2 AND new_quota_bytes=-1
			FROM admin_audit WHERE action='bootstrap_admin'`, account.ID, email).Scan(&auditOK))
		require.True(t, auditOK)

		// Once completed, deleting the last account cannot reopen setup.
		_, err = f.admin.Exec(`DELETE FROM users`)
		require.NoError(t, err)
		require.Equal(t, http.StatusNotFound, rc33SetupRequest(t.Context(), setup, email, rc33Token))
	})
	t.Run("two_setup_requests", func(t *testing.T) {
		f := newRC33DB(t, true)
		pool, err := resource.NewPool(1, 2)
		require.NoError(t, err)
		first := rc33Setup(t, rc33Open(t, f.taggedDSN(t, "rc33_first")), pool)
		second := rc33Setup(t, rc33Open(t, f.taggedDSN(t, "rc33_second")), pool)
		blocker, err := f.admin.BeginTx(t.Context(), nil)
		require.NoError(t, err)
		defer func() { _ = blocker.Rollback() }()
		_, err = blocker.Exec(`LOCK TABLE public.users IN ROW EXCLUSIVE MODE`)
		require.NoError(t, err)
		a, b := make(chan int, 1), make(chan int, 1)
		go func() { a <- rc33SetupRequest(t.Context(), first, "first@example.com", rc33Token) }()
		rc33WaitBlocked(t, f.admin, "rc33_first", "LOCK TABLE public.users%")
		go func() { b <- rc33SetupRequest(t.Context(), second, "second@example.com", rc33Token) }()
		rc33WaitBlocked(t, f.admin, "rc33_second", "SELECT pg_advisory_xact_lock%")
		active, _ := pool.Snapshot()
		require.Zero(t, active, "Argon2 slot held while waiting for SQL locks")
		require.NoError(t, blocker.Commit())
		require.Equal(t, http.StatusSeeOther, <-a)
		require.Equal(t, http.StatusNotFound, <-b)
		require.Equal(t, 1, rc33AuditCount(t, f.admin, "bootstrap_admin"))
	})
	for _, winner := range []string{"setup", "create"} {
		t.Run(winner+"_wins_setup_cli_race", func(t *testing.T) {
			f := newRC33DB(t, true)
			pool, err := resource.NewPool(1, 2)
			require.NoError(t, err)
			setup := rc33Setup(t, rc33Open(t, f.taggedDSN(t, "rc33_setup")), pool)
			if winner == "create" {
				_, err := f.admin.Exec(`CREATE FUNCTION rc33_gate_insert() RETURNS trigger LANGUAGE plpgsql AS $$
					BEGIN PERFORM pg_advisory_xact_lock(333303); RETURN NEW; END $$;
					CREATE TRIGGER rc33_gate_insert BEFORE INSERT ON users FOR EACH ROW EXECUTE FUNCTION rc33_gate_insert()`)
				require.NoError(t, err)
			}
			blocker, err := f.admin.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer func() { _ = blocker.Rollback() }()
			setupDone, cliDone := make(chan int, 1), make(chan error, 1)
			startSetup := func() {
				go func() { setupDone <- rc33SetupRequest(t.Context(), setup, "web@example.com", rc33Token) }()
			}
			cmd := rc33CLI(t.Context(), binary, t.TempDir(), f.taggedDSN(t, "rc33_cli"), testPassword,
				"create", "--email", "cli@example.com", "--password-stdin")
			startCLI := func() { go func() { cliDone <- cmd.Run() }() }
			if winner == "setup" {
				_, err = blocker.Exec(`LOCK TABLE public.users IN ROW EXCLUSIVE MODE`)
				require.NoError(t, err)
				startSetup()
				rc33WaitBlocked(t, f.admin, "rc33_setup", "LOCK TABLE public.users%")
				startCLI()
				rc33WaitBlocked(t, f.admin, "rc33_cli", "SELECT pg_advisory_xact_lock%")
			} else {
				_, err = blocker.Exec(`SELECT pg_advisory_xact_lock(333303)`)
				require.NoError(t, err)
				startCLI()
				rc33WaitBlocked(t, f.admin, "rc33_cli", "%INSERT INTO users%")
				startSetup()
				rc33WaitBlocked(t, f.admin, "rc33_setup", "SELECT pg_advisory_xact_lock%")
			}
			require.NoError(t, blocker.Commit())
			require.NoError(t, <-cliDone)
			if winner == "create" {
				require.Equal(t, http.StatusNotFound, <-setupDone)
				require.Zero(t, rc33AuditCount(t, f.admin, "bootstrap_admin"))
			} else {
				require.Equal(t, http.StatusSeeOther, <-setupDone)
				require.Equal(t, 1, rc33AuditCount(t, f.admin, "bootstrap_admin"))
			}
			require.Equal(t, 1, rc33AuditCount(t, f.admin, "create_user"))
			u, err := users.NewPostgresStore(f.admin).ByEmail(t.Context(), "cli@example.com")
			require.NoError(t, err)
			require.Equal(t, users.RoleUser, u.Role)
			require.True(t, u.PasswordChangeRequired)
		})
	}
}
