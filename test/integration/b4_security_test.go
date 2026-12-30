//go:build integration

package integration

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const b4Secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

func b4Service(db *sql.DB) *auth.Service {
	return auth.NewService(users.NewPostgresStore(db), auth.NewPostgresTokenStore(db), database.NewTransactor(db), auth.NewTokenIssuer(testJWTSecret, testTokenTTL), testRefreshTTL)
}
func b4Account(t *testing.T, s *recoveryFixture, secret string) users.User {
	t.Helper()
	hash, err := users.HashPassword(testPassword)
	require.NoError(t, err)
	_, err = s.db.Exec(`UPDATE users SET password_hash=$2,otp_secret=NULLIF($3,'') WHERE id=$1`, s.owner, hash, secret)
	require.NoError(t, err)
	u, err := users.NewPostgresStore(s.db).ByID(t.Context(), s.owner)
	require.NoError(t, err)
	return u
}
func b4Code(t *testing.T, secret string, offset time.Duration) string {
	t.Helper()
	code, err := totp.GenerateCode(secret, time.Now().Add(offset))
	require.NoError(t, err)
	return code
}
func b4Unauthorized(t *testing.T, err error) {
	t.Helper()
	var ae *apperr.Error
	require.ErrorAs(t, err, &ae)
	require.Equal(t, 401, ae.Status)
}

func TestB4TOTPConcurrentLoginAndRollback(t *testing.T) {
	s := newRecoveryFixture(t)
	u := b4Account(t, s, b4Secret)
	code := b4Code(t, b4Secret, 0)
	results := b3Contend(t, s, 2, func(ctx context.Context, db *sql.DB, _ int) error {
		_, err := b4Service(db).Login(ctx, u.Email, testPassword, code, "")
		return err
	})
	accepted := 0
	for _, err := range results {
		if err == nil {
			accepted++
		} else {
			b4Unauthorized(t, err)
		}
	}
	require.Equal(t, 1, accepted)
	_, err := b4Service(s.db).Login(t.Context(), u.Email, testPassword, code, "")
	b4Unauthorized(t, err)
	// A rollback after ConsumeOTP must leave the next timestep usable.
	code = b4Code(t, b4Secret, 30*time.Second)
	svc := auth.NewService(users.NewPostgresStore(s.db), b4FailCreate{auth.NewPostgresTokenStore(s.db)}, database.NewTransactor(s.db), auth.NewTokenIssuer(testJWTSecret, testTokenTTL), testRefreshTTL)
	_, err = svc.Login(t.Context(), u.Email, testPassword, code, "")
	require.ErrorContains(t, err, "injected")
	_, err = b4Service(s.db).Login(t.Context(), u.Email, testPassword, code, "")
	require.NoError(t, err)
	// Moving backwards inside the skew window does not reopen a used counter.
	_, err = b4Service(s.db).Login(t.Context(), u.Email, testPassword, b4Code(t, b4Secret, 0), "")
	b4Unauthorized(t, err)
}

type b4FailCreate struct{ auth.TokenStore }

func (s b4FailCreate) WithTx(q database.Querier) auth.TokenStore {
	return b4FailCreate{s.TokenStore.WithTx(q)}
}
func (s b4FailCreate) Create(context.Context, auth.RefreshToken) error {
	return errors.New("injected token insertion failure")
}

func TestB4ConcurrentEnrollmentAndSessionRevocation(t *testing.T) {
	s := newRecoveryFixture(t)
	u := b4Account(t, s, "")
	svc := b4Service(s.db)
	pair, err := svc.Login(t.Context(), u.Email, testPassword, "", "")
	require.NoError(t, err)
	setup, err := svc.SetupTOTP(t.Context(), s.owner, testPassword)
	require.NoError(t, err)
	// A pending secret does not participate in login.
	_, err = svc.Login(t.Context(), u.Email, testPassword, "", "")
	require.NoError(t, err)
	code := b4Code(t, setup.Secret, 0)
	results := b3Contend(t, s, 2, func(ctx context.Context, db *sql.DB, _ int) error {
		return b4Service(db).ConfirmTOTP(ctx, s.owner, code)
	})
	accepted := 0
	for _, err := range results {
		if err == nil {
			accepted++
		}
	}
	require.Equal(t, 1, accepted)
	verifier := auth.NewTokenIssuer(testJWTSecret, testTokenTTL).WithSessionValidation(s.db)
	_, err = verifier.VerifyAccess(t.Context(), pair.AccessToken)
	require.Error(t, err)
	_, err = svc.Refresh(t.Context(), pair.RefreshToken, "")
	b4Unauthorized(t, err)
	_, err = svc.Login(t.Context(), u.Email, testPassword, code, "")
	b4Unauthorized(t, err)
	fresh, err := svc.Login(t.Context(), u.Email, testPassword, b4Code(t, setup.Secret, 30*time.Second), "")
	require.NoError(t, err)
	_, err = verifier.VerifyAccess(t.Context(), fresh.AccessToken)
	require.NoError(t, err)
}

func TestB4ReplaceAndDisableRequireCurrentFactorAndRevokeAccess(t *testing.T) {
	for _, action := range []string{"replace", "disable"} {
		t.Run(action, func(t *testing.T) {
			s := newRecoveryFixture(t)
			u := b4Account(t, s, b4Secret)
			svc := b4Service(s.db)
			// A previous-step code can expire during password hashing at a step boundary.
			// Login uses the current step; the action proves a distinct, unused next step.
			pair, err := svc.Login(t.Context(), u.Email, testPassword, b4Code(t, b4Secret, 0), "")
			require.NoError(t, err)
			_, err = svc.SetupTOTP(t.Context(), s.owner, testPassword)
			b4Unauthorized(t, err)
			err = svc.DisableTOTP(t.Context(), s.owner, testPassword, "")
			b4Unauthorized(t, err)
			if action == "replace" {
				setup, err := svc.SetupTOTP(t.Context(), s.owner, testPassword, b4Code(t, b4Secret, 30*time.Second))
				require.NoError(t, err)
				// The old factor is still active until confirmation.
				stored, err := users.NewPostgresStore(s.db).ByID(t.Context(), s.owner)
				require.NoError(t, err)
				require.Equal(t, b4Secret, stored.OTPSecret)
				require.NoError(t, svc.ConfirmTOTP(t.Context(), s.owner, b4Code(t, setup.Secret, 0)))
			} else {
				require.NoError(t, svc.DisableTOTP(t.Context(), s.owner, testPassword, b4Code(t, b4Secret, 30*time.Second)))
			}
			_, err = auth.NewTokenIssuer(testJWTSecret, testTokenTTL).WithSessionValidation(s.db).VerifyAccess(t.Context(), pair.AccessToken)
			require.Error(t, err)
			_, err = svc.Refresh(t.Context(), pair.RefreshToken, "")
			b4Unauthorized(t, err)
			stored, err := users.NewPostgresStore(s.db).ByID(t.Context(), s.owner)
			require.NoError(t, err)
			require.Greater(t, stored.SecurityVersion, u.SecurityVersion)
		})
	}
}

func TestB4FamilyLifetimeCleanupAndOldReuse(t *testing.T) {
	s := newRecoveryFixture(t)
	u := b4Account(t, s, "")
	svc := b4Service(s.db).WithFamilyLifetime(2 * time.Hour)
	original, err := svc.Login(t.Context(), u.Email, testPassword, "", "")
	require.NoError(t, err)
	pair := original
	var end time.Time
	require.NoError(t, s.db.QueryRow(`SELECT family_expires_at FROM refresh_tokens WHERE token_hash=$1`, auth.HashRefreshToken(pair.RefreshToken)).Scan(&end))
	for range 4 {
		pair, err = svc.Refresh(t.Context(), pair.RefreshToken, "")
		require.NoError(t, err)
		var deadline time.Time
		require.NoError(t, s.db.QueryRow(`SELECT family_expires_at FROM refresh_tokens WHERE token_hash=$1`, auth.HashRefreshToken(pair.RefreshToken)).Scan(&deadline))
		require.True(t, end.Equal(deadline))
		require.False(t, pair.RefreshExpiresAt.After(end))
	}
	_, err = s.db.Exec(`UPDATE refresh_tokens SET expires_at=clock_timestamp()-interval '1 second' WHERE token_hash=$1`, auth.HashRefreshToken(original.RefreshToken))
	require.NoError(t, err)
	n, err := auth.NewPostgresTokenStore(s.db).DeleteExpired(t.Context(), time.Now().Add(1000*time.Hour))
	require.NoError(t, err)
	require.Zero(t, n, "used hashes retained while descendants can live")
	_, err = svc.Refresh(t.Context(), original.RefreshToken, "")
	b4Unauthorized(t, err)
	_, err = svc.Refresh(t.Context(), pair.RefreshToken, "")
	b4Unauthorized(t, err)
	// A new family does not inherit any deadline from the revoked one.
	pair, err = svc.Login(t.Context(), u.Email, testPassword, "", "")
	require.NoError(t, err)
	_, err = s.db.Exec(`UPDATE refresh_tokens SET family_expires_at=clock_timestamp()-interval '1 second'`)
	require.NoError(t, err)
	_, err = svc.Refresh(t.Context(), pair.RefreshToken, "")
	b4Unauthorized(t, err)
	n, err = auth.NewPostgresTokenStore(s.db).DeleteExpired(t.Context(), time.Now())
	require.NoError(t, err)
	require.Positive(t, n)
}

// Pause rotation after INSERT, before COMMIT. Revocation must block on the
// owner, then take a fresh READ COMMITTED snapshot that includes the new child.
type b4CommitGate struct {
	database.Transactor
	inserted, release chan struct{}
}

func (g b4CommitGate) WithTx(ctx context.Context, fn func(context.Context, database.Querier) error) error {
	return g.Transactor.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
		if err := fn(ctx, q); err != nil {
			return err
		}
		close(g.inserted)
		select {
		case <-g.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}
func TestB4RevokeFamilyWaitsForConcurrentRotation(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		name := "owner_lock"
		if legacy {
			name = "legacy_snapshot_negative_control"
		}
		t.Run(name, func(t *testing.T) {
			s := newRecoveryFixture(t)
			u := b4Account(t, s, "")
			pair, err := b4Service(s.db).Login(t.Context(), u.Email, testPassword, "", "")
			require.NoError(t, err)
			var family uuid.UUID
			require.NoError(t, s.db.QueryRow(`SELECT family_id FROM refresh_tokens WHERE token_hash=$1`, auth.HashRefreshToken(pair.RefreshToken)).Scan(&family))
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			gate := b4CommitGate{database.NewTransactor(s.db), make(chan struct{}), make(chan struct{})}
			svc := auth.NewService(users.NewPostgresStore(s.db), auth.NewPostgresTokenStore(s.db), gate, auth.NewTokenIssuer(testJWTSecret, testTokenTTL), testRefreshTTL)
			done := make(chan error, 2)
			go func() { _, err := svc.Refresh(ctx, pair.RefreshToken, ""); done <- err }()
			select {
			case <-gate.inserted:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			dsn, err := url.Parse(s.dsn)
			require.NoError(t, err)
			q := dsn.Query()
			tag := "b4_" + uuid.NewString()
			q.Set("application_name", tag)
			if !legacy {
				q.Set("default_transaction_isolation", "repeatable read")
			}
			dsn.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")
			db, err := database.Open(ctx, dsn.String())
			require.NoError(t, err)
			defer db.Close()
			go func() {
				if legacy {
					_, err := db.ExecContext(ctx, `UPDATE refresh_tokens SET revoked_at=$2 WHERE family_id=$1 AND revoked_at IS NULL`, family, time.Now())
					done <- err
				} else {
					done <- auth.NewPostgresTokenStore(db).RevokeFamily(ctx, family, time.Now())
				}
			}()
			for {
				var waiting bool
				require.NoError(t, s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE application_name=$1 AND wait_event_type='Lock')`, tag).Scan(&waiting))
				if waiting {
					break
				}
				if ctx.Err() != nil {
					t.Fatal(ctx.Err())
				}
				runtime.Gosched()
			}
			close(gate.release)
			require.NoError(t, <-done)
			require.NoError(t, <-done)
			var total, live int
			require.NoError(t, s.db.QueryRow(`SELECT count(*),count(*) FILTER(WHERE revoked_at IS NULL) FROM refresh_tokens WHERE family_id=$1`, family).Scan(&total, &live))
			require.Equal(t, 2, total)
			if legacy {
				require.Equal(t, 1, live, "old statement snapshot misses the concurrent child")
				require.NoError(t, auth.NewPostgresTokenStore(db).RevokeFamily(ctx, family, time.Now()))
				require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE family_id=$1 AND revoked_at IS NULL`, family).Scan(&live))
			}
			require.Zero(t, live)
		})
	}
}

func TestB4ConcurrentRotationAndReuse(t *testing.T) {
	s := newRecoveryFixture(t)
	u := b4Account(t, s, "")
	svc := b4Service(s.db)
	old, err := svc.Login(t.Context(), u.Email, testPassword, "", "")
	require.NoError(t, err)
	latest, err := svc.Refresh(t.Context(), old.RefreshToken, "")
	require.NoError(t, err)
	results := b3Contend(t, s, 2, func(ctx context.Context, db *sql.DB, i int) error {
		token := old.RefreshToken
		if i == 1 {
			token = latest.RefreshToken
		}
		_, err := b4Service(db).Refresh(ctx, token, "")
		return err
	})
	denied := 0
	for _, err := range results {
		if err != nil {
			b4Unauthorized(t, err)
			denied++
		}
	}
	require.GreaterOrEqual(t, denied, 1)
	var live int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE revoked_at IS NULL`).Scan(&live))
	require.Zero(t, live)
}

func TestB4AuthAPIDisableAndLogoutUsedToken(t *testing.T) {
	h := newHarness(t)
	u := h.createUser(t, 1<<20)
	pair := h.login(t, u.Email)
	status, body := h.json(t, http.MethodPost, "/api/v1/auth/refresh", "", map[string]string{"refresh_token": pair.RefreshToken})
	require.Equal(t, 200, status, string(body))
	rotated := decodeJSON[auth.TokenPair](t, body)
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/logout", "", map[string]string{"refresh_token": pair.RefreshToken})
	require.Equal(t, 204, status, string(body))
	status, body = h.json(t, http.MethodGet, "/api/v1/me", rotated.AccessToken, nil)
	require.Equal(t, 401, status, string(body))
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/refresh", "", map[string]string{"refresh_token": rotated.RefreshToken})
	require.Equal(t, 401, status, string(body))
	// The new endpoint requires both fresh password and current factor.
	_, err := h.db.Exec(`UPDATE users SET otp_secret=$2 WHERE id=$1`, u.ID, b4Secret)
	require.NoError(t, err)
	// Keep login proof valid across a step boundary; disable uses an unused next step.
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{"email": u.Email, "password": testPassword, "totp_code": b4Code(t, b4Secret, 0)})
	require.Equal(t, 200, status, string(body))
	pair = decodeJSON[auth.TokenPair](t, body)
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/otp/disable", pair.AccessToken, map[string]string{"password": testPassword})
	require.Equal(t, 401, status, string(body))
	status, body = h.json(t, http.MethodPost, "/api/v1/auth/otp/disable", pair.AccessToken, map[string]string{"password": testPassword, "totp_code": b4Code(t, b4Secret, 30*time.Second)})
	require.Equal(t, 200, status, string(body))
	status, body = h.json(t, http.MethodGet, "/api/v1/me", pair.AccessToken, nil)
	require.Equal(t, 401, status, string(body))
}

func TestB4MigrationPreservesFactorAndInvalidatesLegacySessions(t *testing.T) {
	s := newRecoveryFixture(t)
	b4Account(t, s, "")
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 22
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 21
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 20
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 19
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 18
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 17
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 16
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 15
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 14
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 13
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 12
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 11
	require.NoError(t, database.Down(t.Context(), s.db)) // B3 schema 10
	_, err := s.db.Exec(`UPDATE users SET otp_secret=$2,otp_secret_pending=$2 WHERE id=$1`, s.owner, b4Secret)
	require.NoError(t, err)
	raw, hash, err := auth.GenerateRefreshToken()
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO refresh_tokens(user_id,family_id,token_hash,expires_at) VALUES($1,$2,$3,clock_timestamp()+interval '1 day')`, s.owner, uuid.New(), hash)
	require.NoError(t, err)
	require.NoError(t, database.Up(t.Context(), s.db))
	user, err := users.NewPostgresStore(s.db).ByID(t.Context(), s.owner)
	require.NoError(t, err)
	require.Equal(t, b4Secret, user.OTPSecret)
	require.Empty(t, user.OTPSecretPending)
	require.EqualValues(t, 1, user.SecurityVersion)
	require.Nil(t, user.OTPLastStep)
	_, err = b4Service(s.db).Refresh(t.Context(), raw, "")
	b4Unauthorized(t, err)
	// No production route accepts JWTs unbound to a session (or old no-sv JWTs).
	unbound, _, err := auth.NewTokenIssuer(testJWTSecret, testTokenTTL).Issue(s.owner)
	require.NoError(t, err)
	_, err = auth.NewTokenIssuer(testJWTSecret, testTokenTTL).WithSessionValidation(s.db).VerifyAccess(t.Context(), unbound)
	require.Error(t, err)
	_, err = b4Service(s.db).Login(t.Context(), user.Email, testPassword, b4Code(t, b4Secret, 0), "")
	require.NoError(t, err)
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 22
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 21
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 20
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 19
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 18
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 17
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 16
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 15
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 14
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 13
	require.NoError(t, database.Down(t.Context(), s.db)) // schema 12
	require.NoError(t, database.Down(t.Context(), s.db))
	require.NoError(t, database.Down(t.Context(), s.db))
	var live int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE revoked_at IS NULL`).Scan(&live))
	require.Zero(t, live, "offline rollback revokes B4 refresh sessions too")
	require.NoError(t, database.Up(t.Context(), s.db))
	user, err = users.NewPostgresStore(s.db).ByID(t.Context(), s.owner)
	require.NoError(t, err)
	require.Equal(t, b4Secret, user.OTPSecret)
}

func TestB4AuthPinsReadCommittedIsolation(t *testing.T) {
	s := newRecoveryFixture(t)
	u := b4Account(t, s, "")
	dsn, err := url.Parse(s.dsn)
	require.NoError(t, err)
	q := dsn.Query()
	q.Set("default_transaction_isolation", "repeatable read")
	dsn.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")
	db, err := database.Open(t.Context(), dsn.String())
	require.NoError(t, err)
	defer db.Close()
	var isolation string
	require.NoError(t, db.QueryRow(`SHOW default_transaction_isolation`).Scan(&isolation))
	require.Equal(t, "repeatable read", isolation)
	svc := b4Service(db)
	pair, err := svc.Login(t.Context(), u.Email, testPassword, "", "")
	require.NoError(t, err)
	pair, err = svc.Refresh(t.Context(), pair.RefreshToken, "")
	require.NoError(t, err)
	require.NoError(t, svc.Logout(t.Context(), pair.RefreshToken))
}

func TestB4EnrollmentExpiryAndRollback(t *testing.T) {
	s := newRecoveryFixture(t)
	u := b4Account(t, s, "")
	svc := b4Service(s.db)
	pair, err := svc.Login(t.Context(), u.Email, testPassword, "", "")
	require.NoError(t, err)
	setup, err := svc.SetupTOTP(t.Context(), s.owner, testPassword)
	require.NoError(t, err)
	// Failure after promotion must roll back the trigger, version and revocation.
	failing := auth.NewService(users.NewPostgresStore(s.db), b4FailRevoke{auth.NewPostgresTokenStore(s.db)}, database.NewTransactor(s.db), auth.NewTokenIssuer(testJWTSecret, testTokenTTL), testRefreshTTL)
	err = failing.ConfirmTOTP(t.Context(), s.owner, b4Code(t, setup.Secret, 0))
	require.ErrorContains(t, err, "injected")
	stored, err := users.NewPostgresStore(s.db).ByID(t.Context(), s.owner)
	require.NoError(t, err)
	require.Empty(t, stored.OTPSecret)
	require.Equal(t, u.SecurityVersion, stored.SecurityVersion)
	require.Equal(t, setup.Secret, stored.OTPSecretPending)
	_, err = auth.NewTokenIssuer(testJWTSecret, testTokenTTL).WithSessionValidation(s.db).VerifyAccess(t.Context(), pair.AccessToken)
	require.NoError(t, err)
	_, err = s.db.Exec(`UPDATE users SET otp_pending_until=clock_timestamp()-interval '1 second' WHERE id=$1`, s.owner)
	require.NoError(t, err)
	require.Error(t, svc.ConfirmTOTP(t.Context(), s.owner, b4Code(t, setup.Secret, 0)))
}

type b4FailRevoke struct{ auth.TokenStore }

func (s b4FailRevoke) WithTx(q database.Querier) auth.TokenStore {
	return b4FailRevoke{s.TokenStore.WithTx(q)}
}
func (s b4FailRevoke) RevokeUser(context.Context, uuid.UUID, time.Time) error {
	return errors.New("injected revocation failure")
}
