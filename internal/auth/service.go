package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

type UserStore = users.AuthStore

// TokenPair is the response of login and refresh.
type TokenPair struct {
	AccessToken      string    `json:"access_token"`
	TokenType        string    `json:"token_type"`
	ExpiresIn        int       `json:"expires_in"`
	RefreshToken     string    `json:"refresh_token"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at"`
}

// TOTPSetup is the enrollment payload returned by the setup step. Secret is
// the base32 TOTP secret to persist; QRCode is a base64-encoded PNG rendering of
// the QR code for scanning; OtpauthURL is the otpauth:// URI for manual entry.
type TOTPSetup struct {
	Secret     string `json:"otp_secret"`
	QRCode     string `json:"otp_qr_code"`
	OtpauthURL string `json:"otpauth_url"`
}

type Service struct {
	users        UserStore
	tokens       TokenStore
	tx           database.Transactor
	issuer       *TokenIssuer
	refreshTTL   time.Duration
	familyMaxAge time.Duration
	now          func() time.Time
	passwords    *resource.Pool
	verifyHash   func(encoded, password string) (bool, error)
}

var defaultPasswordPool = func() *resource.Pool { p, _ := resource.NewPool(1, 8); return p }()

func (s *Service) WithPasswordPool(pool *resource.Pool) *Service {
	clone := *s
	clone.passwords = pool
	return &clone
}

// WithPasswordHeapReclaim enables synchronous heap reclaim for heavier PHCs.
func (s *Service) WithPasswordHeapReclaim() *Service {
	clone := *s
	clone.verifyHash = users.VerifyPasswordWithReclaim
	return &clone
}

// NewService constructs the authentication service with its default password pool.
func NewService(store UserStore, tokens TokenStore, tx database.Transactor, issuer *TokenIssuer, refreshTTL time.Duration) *Service {
	return &Service{
		users:        store,
		tokens:       tokens,
		tx:           tx,
		issuer:       issuer,
		refreshTTL:   refreshTTL,
		familyMaxAge: 30 * 24 * time.Hour,
		now:          time.Now,
		passwords:    defaultPasswordPool,
		verifyHash:   users.VerifyPassword,
	}
}

// Auth lock-then-read protocols require a fresh snapshot after owner-lock
// acquisition, independent of the database/role default isolation setting.
func (s *Service) withTx(ctx context.Context, fn func(context.Context, database.Querier) error) error {
	return s.tx.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
		if q != nil {
			if _, err := q.ExecContext(ctx, `SET TRANSACTION ISOLATION LEVEL READ COMMITTED`); err != nil {
				return err
			}
		}
		return fn(ctx, q)
	})
}

func (s *Service) Login(ctx context.Context, email, password, totpCode, userAgent string) (TokenPair, error) {
	user, err := s.verifyPassword(ctx, email, password)
	if err != nil {
		return TokenPair{}, err
	}

	var pair TokenPair
	err = s.withTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.users.WithAuthTx(q)
		fresh, e := lockPasswordAccount(ctx, store, user)
		if e != nil {
			return e
		}
		if fresh.PasswordChangeRequired {
			return apperr.New(http.StatusForbidden, "password_change_required", "change the temporary password to sign in")
		}
		if fresh.OTPSecret != "" {
			if e := s.consumeOTP(ctx, store, fresh, totpCode); e != nil {
				return e
			}
		}
		pair, e = s.newPair(ctx, s.tokens.WithTx(q), fresh, uuid.New(), s.now().Add(s.familyMaxAge), userAgent)
		return e
	})
	if err != nil {
		return TokenPair{}, err
	}
	return pair, nil
}

// CompletePasswordChange replaces a verified temporary password and starts a
// session with the version produced by the password change.
func (s *Service) CompletePasswordChange(ctx context.Context, email, temporaryPassword, newPassword, totpCode, userAgent string) (TokenPair, error) {
	if err := users.ValidatePassword(newPassword); err != nil {
		return TokenPair{}, err
	}
	user, err := s.verifyPassword(ctx, email, temporaryPassword)
	if err != nil {
		return TokenPair{}, err
	}
	if !user.PasswordChangeRequired {
		return TokenPair{}, apperr.Unauthorized("invalid email or password")
	}
	if newPassword == temporaryPassword {
		return TokenPair{}, apperr.Validation("new password must differ from the temporary password")
	}

	hash, err := s.HashPassword(ctx, newPassword)
	if err != nil {
		return TokenPair{}, err
	}

	var pair TokenPair
	err = s.withTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.users.WithAuthTx(q)
		fresh, err := lockPasswordAccount(ctx, store, user)
		if err != nil {
			return err
		}
		if !fresh.PasswordChangeRequired {
			return apperr.Unauthorized("invalid email or password")
		}
		if fresh.OTPSecret != "" {
			if err := s.consumeOTP(ctx, store, fresh, totpCode); err != nil {
				return err
			}
		}
		fresh.SecurityVersion, err = store.CompletePasswordChange(ctx, fresh.ID, hash)
		if err != nil {
			return err
		}
		pair, err = s.newPair(ctx, s.tokens.WithTx(q), fresh, uuid.New(), s.now().Add(s.familyMaxAge), userAgent)
		return err
	})
	if err != nil {
		return TokenPair{}, err
	}
	return pair, nil
}

func lockPasswordAccount(ctx context.Context, store users.AuthStore, verified users.User) (users.User, error) {
	fresh, err := store.LockByID(ctx, verified.ID)
	if err != nil {
		if apperr.IsNotFound(err) {
			return users.User{}, apperr.Unauthorized("invalid email or password")
		}
		return users.User{}, err
	}
	if fresh.BlockedAt != nil || fresh.PasswordHash != verified.PasswordHash || fresh.SecurityVersion != verified.SecurityVersion {
		return users.User{}, apperr.Unauthorized("invalid email or password")
	}
	return fresh, nil
}

// validateTOTP checks a TOTP code against a user secret, using the service's
// clock so tests stay deterministic.
func (s *Service) validateTOTP(secret, code string) error {
	v := NewTOTP(secret)
	v.now = s.now
	return v.Validate(code)
}

// verifyPassword resolves the account by email and checks the password,
// using a dummy hash for unknown emails and blocked accounts.
func (s *Service) verifyPassword(ctx context.Context, email, password string) (users.User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || password == "" {
		return users.User{}, apperr.Unauthorized("invalid email or password")
	}
	user, err := s.users.ByEmail(ctx, email)
	if err != nil && !apperr.IsNotFound(err) {
		return users.User{}, err
	}
	if apperr.IsNotFound(err) || user.BlockedAt != nil {
		if err := s.passwords.Do(ctx, func() error {
			_, err := s.verifyHash(users.DummyPasswordHash(), password)
			return err
		}); err != nil {
			return users.User{}, err
		}
		return users.User{}, apperr.Unauthorized("invalid email or password")
	}

	if err := s.VerifyAccountPassword(ctx, user, password); err != nil {
		return users.User{}, err
	}
	return user, nil
}

// HashPassword hashes a validated password using the shared Argon2 pool.
func (s *Service) HashPassword(ctx context.Context, password string) (string, error) {
	var hash string
	err := s.passwords.Do(ctx, func() error {
		var err error
		hash, err = users.HashPassword(password)
		return err
	})
	return hash, err
}

// VerifyAccountPassword checks the snapshot using the shared Argon2 pool.
// Callers must recheck the account under lock before making security changes.
func (s *Service) VerifyAccountPassword(ctx context.Context, user users.User, password string) error {
	var ok bool
	err := s.passwords.Do(ctx, func() error {
		var err error
		ok, err = s.verifyHash(user.PasswordHash, password)
		if err != nil {
			return errors.New("stored password verification failed")
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		return apperr.Unauthorized("invalid email or password")
	}
	return nil
}

// Enabled reports whether the account has two-factor authentication turned on.
// It backs the Web UI login form, which renders the TOTP field only for such
// accounts.
func (s *Service) Enabled(ctx context.Context, email string) (bool, error) {
	user, err := s.users.ByEmail(ctx, email)
	if err != nil {
		return false, err
	}
	return user.OTPSecret != "", nil
}

func (s *Service) WithFamilyLifetime(age time.Duration) *Service {
	clone := *s
	clone.familyMaxAge = age
	return &clone
}

func (s *Service) consumeOTP(ctx context.Context, store users.AuthStore, user users.User, code string) error {
	v := NewTOTP(user.OTPSecret)
	v.now = s.now
	step, err := v.MatchedStep(code)
	if err != nil {
		return apperr.New(http.StatusUnauthorized, "invalid_otp", "invalid otp code")
	}
	return store.ConsumeOTP(ctx, user.ID, step)
}

// HTTP factor changes revalidate the caller's session under the account lock.
func (s *Service) checkTOTPWriteSession(ctx context.Context, q database.Querier, userID uuid.UUID) error {
	session, ok := httpx.SessionFrom(ctx)
	if !ok {
		return nil // Trusted service callers supply the account directly.
	}
	if session.UserID != userID {
		return invalidSession()
	}
	return s.checkWriteSession(ctx, q, session)
}

// SetupTOTP verifies the caller's password and stages a freshly generated TOTP
// secret in otp_secret_pending. The active factor is intentionally left
// untouched until ConfirmTOTP proves that the caller can produce a code from
// the pending secret. This prevents a password-only attacker from replacing an
// existing second factor and also avoids locking a user out if enrollment is
// abandoned halfway through.
func (s *Service) SetupTOTP(ctx context.Context, userID uuid.UUID, password string, currentCode ...string) (TOTPSetup, error) {
	user, err := s.users.ByID(ctx, userID)
	if err != nil {
		return TOTPSetup{}, err
	}
	if err := s.VerifyAccountPassword(ctx, user, password); err != nil {
		return TOTPSetup{}, err
	}
	key, err := GenerateTOTPKey(user.Email)
	if err != nil {
		return TOTPSetup{}, err
	}
	qr, err := QRCodePNG(key, 256, 256)
	if err != nil {
		return TOTPSetup{}, err
	}
	err = s.withTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.users.WithAuthTx(q)
		fresh, e := store.LockByID(ctx, userID)
		if e != nil {
			return e
		}
		if fresh.BlockedAt != nil || fresh.PasswordChangeRequired || fresh.SecurityVersion != user.SecurityVersion || fresh.PasswordHash != user.PasswordHash {
			return apperr.Unauthorized("authentication changed; sign in again")
		}
		if err := s.checkTOTPWriteSession(ctx, q, userID); err != nil {
			return err
		}
		if fresh.OTPSecret != "" {
			code := ""
			if len(currentCode) > 0 {
				code = currentCode[0]
			}
			if e := s.consumeOTP(ctx, store, fresh, code); e != nil {
				return e
			}
		}
		return store.StageOTP(ctx, userID, key.Secret(), s.now().Add(10*time.Minute))
	})
	if err != nil {
		return TOTPSetup{}, err
	}
	return TOTPSetup{Secret: key.Secret(), QRCode: base64.StdEncoding.EncodeToString(qr), OtpauthURL: key.URL()}, nil
}

func (s *Service) ConfirmTOTP(ctx context.Context, userID uuid.UUID, code string) error {
	return s.withTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.users.WithAuthTx(q)
		user, err := store.LockByID(ctx, userID)
		if err != nil {
			return err
		}
		if user.BlockedAt != nil || user.PasswordChangeRequired {
			return apperr.Unauthorized("authentication changed; sign in again")
		}
		if err := s.checkTOTPWriteSession(ctx, q, userID); err != nil {
			return err
		}
		if user.OTPSecretPending == "" || user.OTPPendingUntil == nil || !user.OTPPendingUntil.After(s.now()) {
			return apperr.Validation("two-factor enrollment expired or has not been started")
		}
		v := NewTOTP(user.OTPSecretPending)
		v.now = s.now
		step, err := v.MatchedStep(code)
		if err != nil {
			return apperr.New(http.StatusUnauthorized, "invalid_otp", "invalid otp code")
		}
		if err := store.ActivateOTP(ctx, userID, user.OTPSecretPending, step); err != nil {
			return err
		}
		return s.tokens.WithTx(q).RevokeUser(ctx, userID, s.now())
	})
}

func (s *Service) DisableTOTP(ctx context.Context, id uuid.UUID, password, code string) error {
	user, err := s.users.ByID(ctx, id)
	if err != nil {
		return err
	}
	if err := s.VerifyAccountPassword(ctx, user, password); err != nil {
		return err
	}
	return s.withTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.users.WithAuthTx(q)
		fresh, err := store.LockByID(ctx, id)
		if err != nil {
			return err
		}
		if fresh.BlockedAt != nil || fresh.PasswordChangeRequired || fresh.SecurityVersion != user.SecurityVersion || fresh.PasswordHash != user.PasswordHash {
			return apperr.Unauthorized("authentication changed; sign in again")
		}
		if err := s.checkTOTPWriteSession(ctx, q, id); err != nil {
			return err
		}
		if fresh.OTPSecret == "" {
			return apperr.Validation("two-factor authentication is not enabled")
		}
		if err := s.consumeOTP(ctx, store, fresh, code); err != nil {
			return err
		}
		if err := store.DisableOTP(ctx, id); err != nil {
			return err
		}
		return s.tokens.WithTx(q).RevokeUser(ctx, id, s.now())
	})
}

// Refresh rotates the presented token. Reusing an already-rotated token revokes
// the whole token family and is rejected.
func (s *Service) Refresh(ctx context.Context, raw, userAgent string) (TokenPair, error) {
	if raw == "" {
		return TokenPair{}, apperr.Unauthorized("invalid refresh token")
	}
	hash := HashRefreshToken(raw)

	var (
		pair    TokenPair
		invalid bool
	)
	err := s.withTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.tokens.WithTx(q)
		tok, err := store.ByHashForUpdate(ctx, hash)
		if err != nil {
			if apperr.IsNotFound(err) {
				invalid = true
				return nil
			}
			return err
		}

		now := s.now()
		user, err := s.users.WithAuthTx(q).LockByID(ctx, tok.UserID)
		if err != nil {
			return err
		}
		if user.BlockedAt != nil || user.PasswordChangeRequired {
			return apperr.Unauthorized("invalid refresh token")
		}
		if tok.RevokedAt != nil || !tok.ExpiresAt.After(now) || !tok.FamilyExpiresAt.After(now) || tok.SecurityVersion != user.SecurityVersion || tok.MFA != (user.OTPSecret != "") {
			if err := store.RevokeFamily(ctx, tok.FamilyID, now); err != nil {
				return err
			}
			invalid = true
			return nil
		}

		if err := store.Revoke(ctx, tok.ID, now); err != nil {
			return err
		}
		p, err := s.newPair(ctx, store, user, tok.FamilyID, tok.FamilyExpiresAt, userAgent)
		if err != nil {
			return err
		}
		pair = p
		return nil
	})
	if err != nil {
		return TokenPair{}, err
	}
	if invalid {
		return TokenPair{}, apperr.Unauthorized("invalid refresh token")
	}
	return pair, nil
}

// Logout revokes the entire family, including descendants of an already used
// token. It is idempotent and cannot lose a race with rotation.
func (s *Service) Logout(ctx context.Context, raw string) error {
	if raw == "" {
		return nil
	}
	hash := HashRefreshToken(raw)

	return s.withTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.tokens.WithTx(q)
		tok, err := store.ByHashForUpdate(ctx, hash)
		if err != nil {
			if apperr.IsNotFound(err) {
				return nil
			}
			return err
		}
		return store.RevokeFamily(ctx, tok.FamilyID, s.now())
	})
}

func (s *Service) newPair(ctx context.Context, store TokenStore, user users.User, familyID uuid.UUID, familyEnd time.Time, userAgent string) (TokenPair, error) {
	if s.familyMaxAge <= 0 || !familyEnd.After(s.now()) {
		return TokenPair{}, apperr.Unauthorized("session family expired")
	}
	access, accessEnd, err := s.issuer.issueSession(user.ID, user.SecurityVersion, user.OTPSecret != "", familyID, familyEnd)
	if err != nil {
		return TokenPair{}, err
	}
	raw, hash, err := GenerateRefreshToken()
	if err != nil {
		return TokenPair{}, err
	}
	refresh := RefreshToken{
		ID:              uuid.New(),
		UserID:          user.ID,
		FamilyID:        familyID,
		TokenHash:       hash,
		UserAgent:       truncateUserAgent(userAgent),
		ExpiresAt:       minTime(s.now().Add(s.refreshTTL), familyEnd),
		FamilyExpiresAt: familyEnd, SecurityVersion: user.SecurityVersion, MFA: user.OTPSecret != "",
	}
	if err := store.Create(ctx, refresh); err != nil {
		return TokenPair{}, err
	}

	return TokenPair{
		AccessToken:      access,
		TokenType:        "Bearer",
		ExpiresIn:        max(0, int(accessEnd.Sub(s.issuer.now()).Seconds())),
		RefreshToken:     raw,
		RefreshExpiresAt: refresh.ExpiresAt,
	}, nil
}

func truncateUserAgent(ua string) string {
	ua = strings.ToValidUTF8(ua, "")
	runes := []rune(ua)
	if len(runes) > 512 {
		return string(runes[:512])
	}
	return ua
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
