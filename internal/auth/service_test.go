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

func (f *fakeUserStore) UpdateOTPSecret(_ context.Context, id uuid.UUID, secret string) error {
	if f.err != nil {
		return f.err
	}
	u, ok := f.byID[id]
	if !ok {
		return apperr.NotFound("user not found")
	}
	u.OTPSecret = secret
	f.byID[id] = u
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
		ID:           uuid.New(),
		Email:        "alice@example.com",
		PasswordHash: hash,
		QuotaBytes:   1 << 30,
		CreatedAt:    time.Now(),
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

	totp := NewTOTP(user.OTPSecret, defaultTOTPPeriod)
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
	svc, _, c, user := newTestService(t)
	user.OTPSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	store := svc.users.(*fakeUserStore)
	store.byEmail[user.Email] = user
	store.byID[user.ID] = user

	totp := NewTOTP(user.OTPSecret, defaultTOTPPeriod)
	totp.now = c.Now
	code, err := totp.GenerateCode()
	require.NoError(t, err)
	require.NoError(t, svc.ConfirmTOTP(context.Background(), user.Email, code))

	// A wrong code at login time is rejected with a dedicated error code.
	_, err = svc.Login(context.Background(), user.Email, testPassword, "000000", "")
	var ae *apperr.Error
	require.True(t, errors.As(err, &ae))
	require.Equal(t, http.StatusUnauthorized, ae.Status)
	require.Equal(t, "invalid_otp", ae.Code)
}

func TestSetupTOTPVerifiesPasswordAndStoresSecret(t *testing.T) {
	svc, _, _, user := newTestService(t)

	setup, err := svc.SetupTOTP(context.Background(), user.Email, testPassword)
	require.NoError(t, err)
	require.NotEmpty(t, setup.Secret)
	require.NotEmpty(t, setup.QRCode)
	require.Contains(t, setup.OtpauthURL, "otpauth://totp/")

	stored, ok := svc.users.(*fakeUserStore).byID[user.ID]
	require.True(t, ok)
	require.Equal(t, setup.Secret, stored.OTPSecret)
}

func TestSetupTOTPRejectsWrongPassword(t *testing.T) {
	svc, _, _, _ := newTestService(t)

	_, err := svc.SetupTOTP(context.Background(), "alice@example.com", "wrong")
	var ae *apperr.Error
	require.True(t, errors.As(err, &ae))
	require.Equal(t, http.StatusUnauthorized, ae.Status)
}

func TestConfirmTOTPValidAndInvalidCodes(t *testing.T) {
	ctx := context.Background()
	svc, _, c, user := newTestService(t)
	store := svc.users.(*fakeUserStore)
	user.OTPSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	store.byEmail[user.Email] = user
	store.byID[user.ID] = user

	setup, err := svc.SetupTOTP(ctx, user.Email, testPassword)
	require.NoError(t, err)
	store.byEmail[user.Email] = store.byID[user.ID]

	enabled := NewTOTP(setup.Secret, defaultTOTPPeriod)
	enabled.now = c.Now
	code, err := enabled.GenerateCode()
	require.NoError(t, err)
	require.NoError(t, svc.ConfirmTOTP(ctx, user.Email, code))

	err = svc.ConfirmTOTP(ctx, user.Email, "000000")
	require.Error(t, err)
	var ae *apperr.Error
	require.True(t, errors.As(err, &ae))
	require.Equal(t, http.StatusUnauthorized, ae.Status)
	require.Equal(t, "invalid_otp", ae.Code)
}
