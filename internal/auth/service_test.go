package auth

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

type fakeUserStore struct {
	byEmail map[string]users.User
	byID    map[uuid.UUID]users.User
	err     error
}

func (f *fakeUserStore) ByEmail(_ context.Context, email string) (users.User, error) {
	if f.err != nil {
		return users.User{}, f.err
	}
	u, ok := f.byEmail[email]
	if !ok {
		return users.User{}, apperr.NotFound("user not found")
	}
	return u, nil
}

func (f *fakeUserStore) ByID(_ context.Context, id uuid.UUID) (users.User, error) {
	if f.err != nil {
		return users.User{}, f.err
	}
	u, ok := f.byID[id]
	if !ok {
		return users.User{}, apperr.NotFound("user not found")
	}
	return u, nil
}

func (f *fakeUserStore) save(u users.User) {
	f.byID[u.ID] = u
	if u.Email != "" {
		f.byEmail[u.Email] = u
	}
}

func (f *fakeUserStore) SetOTPSecretPending(_ context.Context, id uuid.UUID, secret string) error {
	if f.err != nil {
		return f.err
	}
	u, ok := f.byID[id]
	if !ok {
		return apperr.NotFound("user not found")
	}
	u.OTPSecretPending = secret
	f.save(u)
	return nil
}

func (f *fakeUserStore) ActivateOTPSecret(_ context.Context, id uuid.UUID, pendingSecret string) error {
	if f.err != nil {
		return f.err
	}
	u, ok := f.byID[id]
	if !ok {
		return apperr.NotFound("user not found")
	}
	if u.OTPSecretPending != pendingSecret || pendingSecret == "" {
		return apperr.Conflict("two-factor enrollment is no longer pending")
	}
	u.OTPSecret = u.OTPSecretPending
	u.OTPSecretPending = ""
	f.save(u)
	return nil
}

func (f *fakeUserStore) WithAuthTx(database.Querier) users.AuthStore { return f }
func (f *fakeUserStore) LockByID(ctx context.Context, id uuid.UUID) (users.User, error) {
	return f.ByID(ctx, id)
}
func (f *fakeUserStore) CompletePasswordChange(ctx context.Context, id uuid.UUID, hash string) (int64, error) {
	u, err := f.ByID(ctx, id)
	if err != nil {
		return 0, err
	}
	u.PasswordHash = hash
	u.PasswordChangeRequired = false
	u.SecurityVersion++
	f.save(u)
	return u.SecurityVersion, nil
}
func (f *fakeUserStore) ConsumeOTP(ctx context.Context, id uuid.UUID, secret string, step int64) error {
	u, e := f.ByID(ctx, id)
	if e != nil {
		return e
	}
	if u.OTPSecret != secret || (u.OTPLastStep != nil && step <= *u.OTPLastStep) {
		return apperr.New(401, "invalid_otp", "invalid or already used otp code")
	}
	u.OTPLastStep = &step
	f.save(u)
	return nil
}
func (f *fakeUserStore) StageOTP(ctx context.Context, id uuid.UUID, secret string, until time.Time) error {
	u, e := f.ByID(ctx, id)
	if e != nil {
		return e
	}
	u.OTPSecretPending = secret
	u.OTPPendingUntil = &until
	f.save(u)
	return nil
}
func (f *fakeUserStore) ActivateOTP(ctx context.Context, id uuid.UUID, secret string, step int64) error {
	if err := f.ActivateOTPSecret(ctx, id, secret); err != nil {
		return err
	}
	u, _ := f.ByID(ctx, id)
	u.SecurityVersion++
	u.OTPLastStep = &step
	u.OTPPendingUntil = nil
	f.save(u)
	return nil
}
func (f *fakeUserStore) DisableOTP(ctx context.Context, id uuid.UUID) error {
	u, e := f.ByID(ctx, id)
	if e != nil {
		return e
	}
	u.SecurityVersion++
	u.OTPSecret = ""
	u.OTPSecretPending = ""
	u.OTPLastStep = nil
	u.OTPPendingUntil = nil
	f.save(u)
	return nil
}

type fakeTokenStore struct {
	tokens map[uuid.UUID]*RefreshToken
}

func newFakeTokenStore() *fakeTokenStore {
	return &fakeTokenStore{tokens: map[uuid.UUID]*RefreshToken{}}
}

func (s *fakeTokenStore) WithTx(database.Querier) TokenStore { return s }

func (s *fakeTokenStore) Create(_ context.Context, t RefreshToken) error {
	cp := t
	s.tokens[t.ID] = &cp
	return nil
}

func (s *fakeTokenStore) ByHashForUpdate(_ context.Context, hash []byte) (RefreshToken, error) {
	for _, t := range s.tokens {
		if bytes.Equal(t.TokenHash, hash) {
			return *t, nil
		}
	}
	return RefreshToken{}, apperr.NotFound("refresh token not found")
}

func (s *fakeTokenStore) Revoke(_ context.Context, id uuid.UUID, at time.Time) error {
	if t, ok := s.tokens[id]; ok && t.RevokedAt == nil {
		t.RevokedAt = &at
	}
	return nil
}

func (s *fakeTokenStore) RevokeFamily(_ context.Context, familyID uuid.UUID, at time.Time) error {
	for _, t := range s.tokens {
		if t.FamilyID == familyID && t.RevokedAt == nil {
			t.RevokedAt = &at
		}
	}
	return nil
}

func (s *fakeTokenStore) RevokeUser(_ context.Context, id uuid.UUID, at time.Time) error {
	for _, t := range s.tokens {
		if t.UserID == id && t.RevokedAt == nil {
			t.RevokedAt = &at
		}
	}
	return nil
}

func (s *fakeTokenStore) DeleteExpired(context.Context, time.Time) (int64, error) { return 0, nil }

type fakeTransactor struct{ calls int }

func (t *fakeTransactor) WithTx(ctx context.Context, fn func(context.Context, database.Querier) error) error {
	t.calls++
	return fn(ctx, nil)
}

type clock struct{ t time.Time }

func (c *clock) Now() time.Time          { return c.t }
func (c *clock) Advance(d time.Duration) { c.t = c.t.Add(d) }

const testPassword = "correct horse battery staple"

func newTestService(t *testing.T) (*Service, *fakeTokenStore, *clock, users.User) {
	t.Helper()
	hash, err := users.HashPassword(testPassword)
	require.NoError(t, err)

	user := users.User{
		ID:              uuid.New(),
		Email:           "alice@example.com",
		PasswordHash:    hash,
		QuotaBytes:      1 << 30,
		CreatedAt:       time.Now(),
		SecurityVersion: 1,
	}
	userStore := &fakeUserStore{
		byEmail: map[string]users.User{user.Email: user},
		byID:    map[uuid.UUID]users.User{user.ID: user},
	}
	tokens := newFakeTokenStore()
	c := &clock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}

	issuer := NewTokenIssuer(strings.Repeat("k", 32), 15*time.Minute)
	issuer.now = c.Now

	svc := NewService(userStore, tokens, &fakeTransactor{}, issuer, 30*24*time.Hour)
	svc.now = c.Now
	return svc, tokens, c, user
}

func requireStatus(t *testing.T, err error, status int) {
	t.Helper()
	require.Error(t, err)
	var ae *apperr.Error
	require.True(t, errors.As(err, &ae), "expected apperr, got %T", err)
	require.Equal(t, status, ae.Status)
}

func TestLoginIssuesTokenPair(t *testing.T) {
	svc, tokens, _, user := newTestService(t)

	pair, err := svc.Login(context.Background(), " Alice@Example.COM ", testPassword, "", "curl/8")
	require.NoError(t, err)
	require.Equal(t, "Bearer", pair.TokenType)
	require.Equal(t, 900, pair.ExpiresIn)
	require.NotEmpty(t, pair.AccessToken)
	require.NotEmpty(t, pair.RefreshToken)

	id, err := svc.issuer.Verify(pair.AccessToken)
	require.NoError(t, err)
	require.Equal(t, user.ID, id)

	require.Len(t, tokens.tokens, 1)
	for _, tok := range tokens.tokens {
		require.Equal(t, user.ID, tok.UserID)
		require.Equal(t, HashRefreshToken(pair.RefreshToken), tok.TokenHash)
		require.Equal(t, "curl/8", tok.UserAgent)
		require.Nil(t, tok.RevokedAt)
	}
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	svc, _, _, _ := newTestService(t)

	_, err := svc.Login(context.Background(), "alice@example.com", "wrong", "", "")
	requireStatus(t, err, http.StatusUnauthorized)
}

func TestLoginRejectsUnknownEmail(t *testing.T) {
	svc, _, _, _ := newTestService(t)

	_, err := svc.Login(context.Background(), "nobody@example.com", testPassword, "", "")
	requireStatus(t, err, http.StatusUnauthorized)
}

func TestLoginPropagatesStoreFailure(t *testing.T) {
	svc, _, _, _ := newTestService(t)
	svc.users = &fakeUserStore{err: errors.New("db is down")}

	_, err := svc.Login(context.Background(), "alice@example.com", testPassword, "", "")
	require.Error(t, err)
}

func TestRefreshRotatesAndKeepsFamily(t *testing.T) {
	svc, tokens, c, _ := newTestService(t)
	first, err := svc.Login(context.Background(), "alice@example.com", testPassword, "", "curl")
	require.NoError(t, err)

	c.Advance(time.Minute)
	second, err := svc.Refresh(context.Background(), first.RefreshToken, "curl")
	require.NoError(t, err)
	require.NotEqual(t, first.RefreshToken, second.RefreshToken)

	oldHash := HashRefreshToken(first.RefreshToken)
	newHash := HashRefreshToken(second.RefreshToken)
	var oldToken, newToken *RefreshToken
	for _, tok := range tokens.tokens {
		switch {
		case bytes.Equal(tok.TokenHash, oldHash):
			oldToken = tok
		case bytes.Equal(tok.TokenHash, newHash):
			newToken = tok
		}
	}
	require.NotNil(t, oldToken)
	require.NotNil(t, newToken)
	require.NotNil(t, oldToken.RevokedAt)
	require.Nil(t, newToken.RevokedAt)
	require.Equal(t, oldToken.FamilyID, newToken.FamilyID)
}

func TestRefreshReuseRevokesFamily(t *testing.T) {
	svc, _, c, _ := newTestService(t)
	first, err := svc.Login(context.Background(), "alice@example.com", testPassword, "", "")
	require.NoError(t, err)

	c.Advance(time.Minute)
	second, err := svc.Refresh(context.Background(), first.RefreshToken, "")
	require.NoError(t, err)

	// Replaying the rotated token is treated as theft.
	_, err = svc.Refresh(context.Background(), first.RefreshToken, "")
	requireStatus(t, err, http.StatusUnauthorized)

	// The whole family is now revoked, including the newest token.
	_, err = svc.Refresh(context.Background(), second.RefreshToken, "")
	requireStatus(t, err, http.StatusUnauthorized)
}

func TestRefreshRejectsExpiredToken(t *testing.T) {
	svc, _, c, _ := newTestService(t)
	pair, err := svc.Login(context.Background(), "alice@example.com", testPassword, "", "")
	require.NoError(t, err)

	c.Advance(31 * 24 * time.Hour)
	_, err = svc.Refresh(context.Background(), pair.RefreshToken, "")
	requireStatus(t, err, http.StatusUnauthorized)
}

func TestRefreshRejectsUnknownToken(t *testing.T) {
	svc, _, _, _ := newTestService(t)
	_, err := svc.Refresh(context.Background(), "not-a-token", "")
	requireStatus(t, err, http.StatusUnauthorized)
}

func TestLogoutRevokesAndIsIdempotent(t *testing.T) {
	svc, _, _, _ := newTestService(t)
	pair, err := svc.Login(context.Background(), "alice@example.com", testPassword, "", "")
	require.NoError(t, err)

	require.NoError(t, svc.Logout(context.Background(), pair.RefreshToken))
	require.NoError(t, svc.Logout(context.Background(), pair.RefreshToken))

	_, err = svc.Refresh(context.Background(), pair.RefreshToken, "")
	requireStatus(t, err, http.StatusUnauthorized)
}

func TestLogoutUnknownTokenIsNoop(t *testing.T) {
	svc, _, _, _ := newTestService(t)
	require.NoError(t, svc.Logout(context.Background(), "unknown"))
}

func TestLoginWithoutTOTPDoesNotRequireCode(t *testing.T) {
	svc, _, _, _ := newTestService(t)

	// The default test user has no TOTP secret, so the code is ignored.
	pair, err := svc.Login(context.Background(), "alice@example.com", testPassword, "ignored", "")
	require.NoError(t, err)
	require.NotEmpty(t, pair.AccessToken)
}

func TestLoginWithTOTPValidCodeIssuesTokens(t *testing.T) {
	svc, tokens, c, user := newTestService(t)
	user.OTPSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	store := svc.users.(*fakeUserStore)
	store.byEmail[user.Email] = user
	store.byID[user.ID] = user

	totp := NewTOTP(user.OTPSecret)
	totp.now = c.Now
	code, err := totp.GenerateCode()
	require.NoError(t, err)

	pair, err := svc.Login(context.Background(), user.Email, testPassword, code, "curl/8")
	require.NoError(t, err)
	require.NotEmpty(t, pair.AccessToken)
	require.NotEmpty(t, pair.RefreshToken)

	require.Len(t, tokens.tokens, 1)
	for _, tok := range tokens.tokens {
		require.Equal(t, user.ID, tok.UserID)
	}
}

func TestLoginWithTOTPInvalidCodeRejected(t *testing.T) {
	svc, _, _, user := newTestService(t)
	user.OTPSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	store := svc.users.(*fakeUserStore)
	store.save(user)

	_, err := svc.Login(context.Background(), user.Email, testPassword, "000000", "")
	var ae *apperr.Error
	require.True(t, errors.As(err, &ae))
	require.Equal(t, http.StatusUnauthorized, ae.Status)
	require.Equal(t, "invalid_otp", ae.Code)
}

func TestTOTPBoundaryLoginReplayAndFreshDisableProof(t *testing.T) {
	ctx := context.Background()
	svc, tokens, clock, user := newTestService(t)
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	user.OTPSecret = secret
	store := svc.users.(*fakeUserStore)
	store.save(user)
	clock.t = time.Unix(1234567890+29, 0) // Last second of a TOTP step.

	previous := NewTOTP(secret)
	previous.now = func() time.Time { return clock.Now().Add(-30 * time.Second) }
	previousCode, err := previous.GenerateCode()
	require.NoError(t, err)
	loginCode := totpCode(t, secret, clock)
	clock.Advance(time.Second) // Password verification crosses the step boundary.
	verifier := NewTOTP(secret)
	verifier.now = clock.Now
	require.ErrorIs(t, verifier.Validate(previousCode), ErrInvalidTOTP)
	pair, err := svc.Login(ctx, user.Email, testPassword, loginCode, "")
	require.NoError(t, err)
	require.NotEmpty(t, pair.AccessToken)
	require.Len(t, tokens.tokens, 1)

	err = svc.DisableTOTP(ctx, user.ID, testPassword, loginCode)
	requireStatus(t, err, 401)
	require.ErrorContains(t, err, "already used")
	stored, err := store.ByID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, secret, stored.OTPSecret)

	future := NewTOTP(secret)
	future.now = func() time.Time { return clock.Now().Add(30 * time.Second) }
	freshCode, err := future.GenerateCode()
	require.NoError(t, err)
	require.NoError(t, svc.DisableTOTP(ctx, user.ID, testPassword, freshCode))
	stored, err = store.ByID(ctx, user.ID)
	require.NoError(t, err)
	require.Empty(t, stored.OTPSecret)
	require.Greater(t, stored.SecurityVersion, user.SecurityVersion)
	for _, token := range tokens.tokens {
		require.NotNil(t, token.RevokedAt)
	}
}

func TestSetupTOTPStagesSecretWithoutActivatingIt(t *testing.T) {
	svc, _, _, user := newTestService(t)

	setup, err := svc.SetupTOTP(context.Background(), user.ID, testPassword)
	require.NoError(t, err)
	require.NotEmpty(t, setup.Secret)
	require.NotEmpty(t, setup.QRCode)
	require.Contains(t, setup.OtpauthURL, "otpauth://totp/")

	stored, err := svc.users.ByID(context.Background(), user.ID)
	require.NoError(t, err)
	require.Empty(t, stored.OTPSecret, "active factor must stay disabled until confirmation")
	require.Equal(t, setup.Secret, stored.OTPSecretPending)

	// Abandoning enrollment must not lock the user out: login still only
	// consults the active factor.
	_, err = svc.Login(context.Background(), user.Email, testPassword, "", "")
	require.NoError(t, err)
}

func TestSetupTOTPRejectsWrongPassword(t *testing.T) {
	svc, _, _, user := newTestService(t)

	_, err := svc.SetupTOTP(context.Background(), user.ID, "wrong")
	var ae *apperr.Error
	require.True(t, errors.As(err, &ae))
	require.Equal(t, http.StatusUnauthorized, ae.Status)
}

func TestSetupTOTPDoesNotReplaceActiveSecretBeforeConfirmation(t *testing.T) {
	ctx := context.Background()
	svc, _, c, user := newTestService(t)
	oldSecret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	user.OTPSecret = oldSecret
	store := svc.users.(*fakeUserStore)
	store.save(user)
	_, err := svc.SetupTOTP(ctx, user.ID, testPassword)
	requireStatus(t, err, 401)
	setup, err := svc.SetupTOTP(ctx, user.ID, testPassword, totpCode(t, oldSecret, c))
	require.NoError(t, err)
	stored, err := store.ByID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, oldSecret, stored.OTPSecret)
	c.Advance(30 * time.Second)
	_, err = svc.Login(ctx, user.Email, testPassword, totpCode(t, setup.Secret, c), "")
	requireStatus(t, err, 401)
	_, err = svc.Login(ctx, user.Email, testPassword, totpCode(t, oldSecret, c), "")
	require.NoError(t, err)
	code := totpCode(t, setup.Secret, c)
	require.NoError(t, svc.ConfirmTOTP(ctx, user.ID, code))
	_, err = svc.Login(ctx, user.Email, testPassword, code, "")
	requireStatus(t, err, 401)
	c.Advance(30 * time.Second)
	_, err = svc.Login(ctx, user.Email, testPassword, totpCode(t, setup.Secret, c), "")
	require.NoError(t, err)
}

func TestConfirmTOTPPromotesPendingSecret(t *testing.T) {
	ctx := context.Background()
	svc, tokens, c, user := newTestService(t)
	pair, err := svc.Login(ctx, user.Email, testPassword, "", "")
	require.NoError(t, err)
	setup, err := svc.SetupTOTP(ctx, user.ID, testPassword)
	require.NoError(t, err)
	code := totpCode(t, setup.Secret, c)
	require.NoError(t, svc.ConfirmTOTP(ctx, user.ID, code))
	stored, err := svc.users.ByID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, setup.Secret, stored.OTPSecret)
	require.Empty(t, stored.OTPSecretPending)
	require.Equal(t, user.SecurityVersion+1, stored.SecurityVersion)
	for _, tok := range tokens.tokens {
		require.NotNil(t, tok.RevokedAt)
	}
	_, err = svc.Refresh(ctx, pair.RefreshToken, "")
	requireStatus(t, err, 401)
	_, err = svc.Login(ctx, user.Email, testPassword, code, "")
	requireStatus(t, err, 401)
	c.Advance(30 * time.Second)
	_, err = svc.Login(ctx, user.Email, testPassword, totpCode(t, setup.Secret, c), "")
	require.NoError(t, err)
}

func TestConfirmTOTPRequiresPendingEnrollment(t *testing.T) {
	svc, _, _, user := newTestService(t)

	err := svc.ConfirmTOTP(context.Background(), user.ID, "123456")
	var ae *apperr.Error
	require.True(t, errors.As(err, &ae))
	require.Equal(t, http.StatusBadRequest, ae.Status)
	require.Equal(t, "validation_error", ae.Code)
}

func TestConfirmTOTPRejectsWrongCodeAndKeepsPending(t *testing.T) {
	ctx := context.Background()
	svc, _, _, user := newTestService(t)

	setup, err := svc.SetupTOTP(ctx, user.ID, testPassword)
	require.NoError(t, err)
	err = svc.ConfirmTOTP(ctx, user.ID, "000000")
	var ae *apperr.Error
	require.True(t, errors.As(err, &ae))
	require.Equal(t, http.StatusUnauthorized, ae.Status)
	require.Equal(t, "invalid_otp", ae.Code)

	stored, err := svc.users.ByID(ctx, user.ID)
	require.NoError(t, err)
	require.Empty(t, stored.OTPSecret)
	require.Equal(t, setup.Secret, stored.OTPSecretPending)
}

func totpCode(t *testing.T, secret string, c *clock) string {
	t.Helper()
	v := NewTOTP(secret)
	v.now = c.Now
	code, err := v.GenerateCode()
	require.NoError(t, err)
	return code
}
