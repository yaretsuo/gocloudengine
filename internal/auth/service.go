package auth

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

type UserStore interface {
	ByEmail(ctx context.Context, email string) (users.User, error)
}

// TokenPair is the response of login and refresh.
type TokenPair struct {
	AccessToken      string    `json:"access_token"`
	TokenType        string    `json:"token_type"`
	ExpiresIn        int       `json:"expires_in"`
	RefreshToken     string    `json:"refresh_token"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at"`
}

type Service struct {
	users      UserStore
	tokens     TokenStore
	tx         database.Transactor
	issuer     *TokenIssuer
	refreshTTL time.Duration
	now        func() time.Time
}

func NewService(users UserStore, tokens TokenStore, tx database.Transactor, issuer *TokenIssuer, refreshTTL time.Duration) *Service {
	return &Service{
		users:      users,
		tokens:     tokens,
		tx:         tx,
		issuer:     issuer,
		refreshTTL: refreshTTL,
		now:        time.Now,
	}
}

func (s *Service) Login(ctx context.Context, email, password, userAgent string) (TokenPair, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || password == "" {
		return TokenPair{}, apperr.Unauthorized("invalid email or password")
	}

	user, err := s.users.ByEmail(ctx, email)
	if err != nil {
		if apperr.IsNotFound(err) {
			// Equalize timing with the existing-user path.
			_, _ = users.VerifyPassword(users.DummyPasswordHash(), password)
			return TokenPair{}, apperr.Unauthorized("invalid email or password")
		}
		return TokenPair{}, err
	}

	ok, err := users.VerifyPassword(user.PasswordHash, password)
	if err != nil {
		return TokenPair{}, fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		return TokenPair{}, apperr.Unauthorized("invalid email or password")
	}

	return s.newPair(ctx, s.tokens, user.ID, uuid.New(), userAgent)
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
