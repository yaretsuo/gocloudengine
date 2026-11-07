package auth

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

type UserStore interface {
	ByEmail(ctx context.Context, email string) (users.User, error)
	ByID(ctx context.Context, id uuid.UUID) (users.User, error)
	SetOTPSecretPending(ctx context.Context, id uuid.UUID, secret string) error
	ActivateOTPSecret(ctx context.Context, id uuid.UUID, pendingSecret string) error
}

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
	users      UserStore
	tokens     TokenStore
	tx         database.Transactor
	issuer     *TokenIssuer
	totpPeriod time.Duration
	refreshTTL time.Duration
	now        func() time.Time
	passwords  *resource.Pool
}

var defaultPasswordPool = func() *resource.Pool { p, _ := resource.NewPool(1, 8); return p }()

func (s *Service) WithPasswordPool(pool *resource.Pool) *Service {
	clone := *s
	clone.passwords = pool
	return &clone
}

func NewService(users UserStore, tokens TokenStore, tx database.Transactor, issuer *TokenIssuer, refreshTTL time.Duration) *Service {
	return &Service{
		users:      users,
		tokens:     tokens,
		tx:         tx,
		issuer:     issuer,
		totpPeriod: defaultTOTPPeriod,
		refreshTTL: refreshTTL,
		now:        time.Now,
		passwords:  defaultPasswordPool,
	}
}

func (s *Service) Login(ctx context.Context, email, password, totpCode, userAgent string) (TokenPair, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || password == "" {
		return TokenPair{}, apperr.Unauthorized("invalid email or password")
	}

	user, err := s.verifyPassword(ctx, email, password)
	if err != nil {
		return TokenPair{}, err
	}

	// Two-factor authentication: an account with a TOTP secret demands a valid
	// code before any token is issued.
	if user.OTPSecret != "" {
		if err := s.validateTOTP(user.OTPSecret, totpCode); err != nil {
			return TokenPair{}, apperr.New(http.StatusUnauthorized, "invalid_otp", "invalid otp code")
		}
	}

	return s.newPair(ctx, s.tokens, user.ID, uuid.New(), userAgent)
}

// validateTOTP checks a TOTP code against a user secret, using the service's
// clock so tests stay deterministic.
func (s *Service) validateTOTP(secret, code string) error {
	v := NewTOTP(secret, s.totpPeriod)
	v.now = s.now
	return v.Validate(code)
}

// verifyPassword resolves the account by email and checks the password,
// equalizing the unknown-email and wrong-password paths via a dummy hash.
func (s *Service) verifyPassword(ctx context.Context, email, password string) (users.User, error) {
	user, err := s.users.ByEmail(ctx, email)
	if err != nil {
		if apperr.IsNotFound(err) {
			// Equalize timing with the existing-user path.
			if err := s.passwords.Do(ctx, func() error { _, e := users.VerifyPassword(users.DummyPasswordHash(), password); return e }); err != nil {
				return users.User{}, err
			}
			return users.User{}, apperr.Unauthorized("invalid email or password")
		}
		return users.User{}, err
	}

	if err := s.verifyUserPassword(ctx, user, password); err != nil {
		return users.User{}, err
	}
	return user, nil
}

func (s *Service) verifyUserPassword(ctx context.Context, user users.User, password string) error {
	var ok bool
	err := s.passwords.Do(ctx, func() error { var e error; ok, e = users.VerifyPassword(user.PasswordHash, password); return e })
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

// SetupTOTP verifies the caller's password and stages a freshly generated TOTP
// secret in otp_secret_pending. The active factor is intentionally left
// untouched until ConfirmTOTP proves that the caller can produce a code from
// the pending secret. This prevents a password-only attacker from replacing an
// existing second factor and also avoids locking a user out if enrollment is
// abandoned halfway through.
func (s *Service) SetupTOTP(ctx context.Context, userID uuid.UUID, password string) (TOTPSetup, error) {
	user, err := s.users.ByID(ctx, userID)
	if err != nil {
		return TOTPSetup{}, err
	}
	if err := s.verifyUserPassword(ctx, user, password); err != nil {
		return TOTPSetup{}, err
	}
	key, err := GenerateTOTPKey(user.Email)
	if err != nil {
		return TOTPSetup{}, fmt.Errorf("generate totp key: %w", err)
	}
	if err := s.users.SetOTPSecretPending(ctx, user.ID, key.Secret()); err != nil {
		return TOTPSetup{}, err
	}
	qr, err := QRCodePNG(key, 256, 256)
	if err != nil {
		return TOTPSetup{}, err
	}
	return TOTPSetup{
		Secret:     key.Secret(),
		QRCode:     base64.StdEncoding.EncodeToString(qr),
		OtpauthURL: key.URL(),
	}, nil
}

// ConfirmTOTP validates a code against the pending secret and only then
// promotes it to the active factor.
func (s *Service) ConfirmTOTP(ctx context.Context, userID uuid.UUID, code string) error {
	user, err := s.users.ByID(ctx, userID)
	if err != nil {
		return err
	}
	if user.OTPSecretPending == "" {
		return apperr.Validation("two-factor enrollment has not been started")
	}
	if err := s.validateTOTP(user.OTPSecretPending, code); err != nil {
		return apperr.New(http.StatusUnauthorized, "invalid_otp", "invalid otp code")
	}
	return s.users.ActivateOTPSecret(ctx, user.ID, user.OTPSecretPending)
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
	err := s.tx.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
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
		switch {
		case tok.RevokedAt != nil:
			// Token reuse: assume theft and revoke every token in the family.
			if err := store.RevokeFamily(ctx, tok.FamilyID, now); err != nil {
				return err
			}
			invalid = true
			return nil
		case !tok.ExpiresAt.After(now):
			if err := store.Revoke(ctx, tok.ID, now); err != nil {
				return err
			}
			invalid = true
			return nil
		}

		if err := store.Revoke(ctx, tok.ID, now); err != nil {
			return err
		}
		p, err := s.newPair(ctx, store, tok.UserID, tok.FamilyID, userAgent)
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

// Logout revokes the presented refresh token. It is idempotent.
func (s *Service) Logout(ctx context.Context, raw string) error {
	if raw == "" {
		return nil
	}
	hash := HashRefreshToken(raw)

	return s.tx.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.tokens.WithTx(q)
		tok, err := store.ByHashForUpdate(ctx, hash)
		if err != nil {
			if apperr.IsNotFound(err) {
				return nil
			}
			return err
		}
		if tok.RevokedAt != nil {
			return nil
		}
		return store.Revoke(ctx, tok.ID, s.now())
	})
}

func (s *Service) newPair(ctx context.Context, store TokenStore, userID, familyID uuid.UUID, userAgent string) (TokenPair, error) {
	access, _, err := s.issuer.Issue(userID)
	if err != nil {
		return TokenPair{}, err
	}
	raw, hash, err := GenerateRefreshToken()
	if err != nil {
		return TokenPair{}, err
	}
	refresh := RefreshToken{
		ID:        uuid.New(),
		UserID:    userID,
		FamilyID:  familyID,
		TokenHash: hash,
		UserAgent: truncateUserAgent(userAgent),
		ExpiresAt: s.now().Add(s.refreshTTL),
	}
	if err := store.Create(ctx, refresh); err != nil {
		return TokenPair{}, err
	}

	return TokenPair{
		AccessToken:      access,
		TokenType:        "Bearer",
		ExpiresIn:        int(s.issuer.TTL().Seconds()),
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
