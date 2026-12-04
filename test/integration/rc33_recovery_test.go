//go:build integration

package integration

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

type rc33Terminal struct {
	password string
	newKey   string
	code     func(string) (string, error)
}

func (p *rc33Terminal) ReadSecret(_ context.Context, prompt string) (string, error) {
	if strings.HasPrefix(prompt, "Current") {
		return p.password, nil
	}
	return p.code(p.newKey)
}

func (p *rc33Terminal) ShowTOTPSecret(secret string) error {
	p.newKey = secret
	return nil
}

// Ensure the prompts occur with neither the administrative lock nor the
// account lock held. Check the old factor in the same SQL snapshot.
func rc33ProbeUnchangedFactor(t *testing.T, db *sql.DB, account users.User) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var available, oldFactor bool
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(1717367941, 2)`).Scan(&available))
	require.True(t, available)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT otp_secret=$2 FROM users WHERE id=$1 FOR UPDATE NOWAIT`,
		account.ID, account.OTPSecret).Scan(&oldFactor))
	require.True(t, oldFactor)
}

func TestRC33RecoverAdminTOTP(t *testing.T) {
	f := newRC33DB(t, false)
	ctx := t.Context()
	svc := administration.New(f.admin)
	store := users.NewPostgresStore(f.admin)
	account := rc33User(t, f.admin, "admin@example.com")
	require.NoError(t, svc.PromoteAdmin(ctx, account.Email))
	_, err := f.admin.Exec(`UPDATE users SET otp_secret=$2 WHERE id=$1`, account.ID, b4Secret)
	require.NoError(t, err)

	pair, err := b4Service(f.admin).Login(ctx, account.Email, testPassword, b4Code(t, b4Secret, 0), "")
	require.NoError(t, err)
	account, err = store.ByID(ctx, account.ID)
	require.NoError(t, err)

	wrongPassword := &rc33Terminal{password: "incorrect password"}
	require.ErrorContains(t, svc.RecoverAdminTOTP(ctx, account.Email, wrongPassword), "invalid administrator password")
	require.True(t, wrongPassword.newKey == "", "secret was shown before password verification")
	wrongCode := &rc33Terminal{password: testPassword, code: func(string) (string, error) {
		rc33ProbeUnchangedFactor(t, f.admin, account)
		return "invalid", nil
	}}
	require.ErrorIs(t, svc.RecoverAdminTOTP(ctx, account.Email, wrongCode), auth.ErrInvalidTOTP)
	rc33CheckSession(t, f.admin, pair, false)

	other := rc33User(t, f.admin, "other@example.com")
	_, err = f.admin.Exec(`UPDATE users SET role='admin' WHERE id=$1`, other.ID)
	require.NoError(t, err)
	require.ErrorContains(t, svc.RecoverAdminTOTP(ctx, account.Email, wrongPassword), "only active administrator")
	_, err = f.admin.Exec(`UPDATE users SET role='user' WHERE id=$1`, other.ID)
	require.NoError(t, err)
	secondDuringPrompt := &rc33Terminal{password: testPassword, code: func(secret string) (string, error) {
		rc33ProbeUnchangedFactor(t, f.admin, account)
		_, err := f.admin.Exec(`UPDATE users SET role='admin' WHERE id=$1`, other.ID)
		require.NoError(t, err)
		return auth.NewTOTP(secret).GenerateCode()
	}}
	require.ErrorContains(t, svc.RecoverAdminTOTP(ctx, account.Email, secondDuringPrompt), "only active administrator")
	_, err = f.admin.Exec(`UPDATE users SET role='user' WHERE id=$1`, other.ID)
	require.NoError(t, err)

	// A B4 login can consume a step without changing the security version.
	changed := &rc33Terminal{password: testPassword, code: func(secret string) (string, error) {
		rc33ProbeUnchangedFactor(t, f.admin, account)
		require.NoError(t, database.NewTransactor(f.admin).WithTx(ctx, func(ctx context.Context, q database.Querier) error {
			txStore := users.NewPostgresStore(q)
			u, err := txStore.LockByID(ctx, account.ID)
			if err != nil {
				return err
			}
			return txStore.ConsumeOTP(ctx, u.ID, u.OTPSecret, *u.OTPLastStep+1)
		}))
		return auth.NewTOTP(secret).GenerateCode()
	}}
	require.ErrorContains(t, svc.RecoverAdminTOTP(ctx, account.Email, changed), "security state changed")
	require.Zero(t, rc33AuditCount(t, f.admin, "recover_admin_totp"))
	rc33CheckSession(t, f.admin, pair, false)

	var code string
	confirmed := &rc33Terminal{password: testPassword, code: func(secret string) (string, error) {
		rc33ProbeUnchangedFactor(t, f.admin, account)
		var err error
		code, err = auth.NewTOTP(secret).GenerateCode()
		return code, err
	}}
	rc33DenyAudit(t, f.admin)
	require.ErrorContains(t, svc.RecoverAdminTOTP(ctx, account.Email, confirmed), "could not record administrative audit")
	rc33CheckSession(t, f.admin, pair, false)
	afterFailure, err := store.ByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, account.SecurityVersion, afterFailure.SecurityVersion)
	require.True(t, account.OTPSecret == afterFailure.OTPSecret, "factor changed after rollback")
	rc33AllowAudit(t, f.admin)

	require.NoError(t, svc.RecoverAdminTOTP(ctx, strings.ToUpper(account.Email), confirmed))
	after, err := store.ByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, after.OTPSecret == confirmed.newKey && after.OTPSecret != account.OTPSecret, "factor was not replaced")
	require.Equal(t, account.SecurityVersion+1, after.SecurityVersion)
	require.NotNil(t, after.OTPLastStep)
	rc33CheckSession(t, f.admin, pair, true)
	_, err = b4Service(f.admin).Login(ctx, account.Email, testPassword, code, "")
	b4Unauthorized(t, err)
	_, err = b4Service(f.admin).Login(ctx, account.Email, testPassword, b4Code(t, confirmed.newKey, 30*time.Second), "")
	require.NoError(t, err)
	var typed bool
	require.NoError(t, f.admin.QueryRow(`SELECT source='cli' AND actor_id IS NULL AND target_id=$1
		AND old_email IS NULL AND new_email IS NULL AND old_role IS NULL AND new_role IS NULL
		AND old_blocked IS NULL AND new_blocked IS NULL AND old_quota_bytes IS NULL AND new_quota_bytes IS NULL
		AND family_id IS NULL FROM admin_audit WHERE action='recover_admin_totp'`, account.ID).Scan(&typed))
	require.True(t, typed)
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "recover_admin_totp"))
}
