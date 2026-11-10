package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/database"
)

var ErrInvalidToken = errors.New("invalid access token")

const (
	accessTokenIssuer   = "gocloudengine"
	accessTokenAudience = "gocloudengine-api"
	refreshTokenBytes   = 32
)

type accessClaims struct {
	jwt.RegisteredClaims
	Type            string `json:"typ"`
	SecurityVersion int64  `json:"sv"`
	MFA             bool   `json:"mfa"`
	FamilyID        string `json:"sid,omitempty"`
}

// TokenIssuer signs and verifies short-lived HS256 access tokens.
type TokenIssuer struct {
	secret    []byte
	ttl       time.Duration
	issuer    string
	audience  string
	now       func() time.Time
	sessionDB database.Querier
}

func (i *TokenIssuer) WithSessionValidation(db database.Querier) *TokenIssuer {
	clone := *i
	clone.sessionDB = db
	return &clone
}

func NewTokenIssuer(secret string, ttl time.Duration) *TokenIssuer {
	return &TokenIssuer{
		secret:   []byte(secret),
		ttl:      ttl,
		issuer:   accessTokenIssuer,
		audience: accessTokenAudience,
		now:      time.Now,
	}
}

func (i *TokenIssuer) TTL() time.Duration { return i.ttl }

// Issue is for signature tests; production authorization requires a session
// family from Login/Refresh and rejects these unbound tokens.
func (i *TokenIssuer) Issue(userID uuid.UUID) (string, time.Time, error) {
	return i.issueSession(userID, 1, false, uuid.Nil, time.Time{})
}
func (i *TokenIssuer) issueSession(userID uuid.UUID, version int64, mfa bool, family uuid.UUID, cap time.Time) (string, time.Time, error) {
	now := i.now()
	expiresAt := now.Add(i.ttl)
	if !cap.IsZero() && cap.Before(expiresAt) {
		expiresAt = cap
	}
	claims := accessClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID.String(),
			Issuer:    i.issuer,
			Audience:  jwt.ClaimStrings{i.audience},
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(now),
			ID:        uuid.NewString(),
		},
		Type:            "access",
		SecurityVersion: version, MFA: mfa,
	}
	if family != uuid.Nil {
		claims.FamilyID = family.String()
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(i.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign access token: %w", err)
	}
	return signed, expiresAt, nil
}

func (i *TokenIssuer) Verify(raw string) (uuid.UUID, error) {
	id, _, err := i.parse(raw)
	return id, err
}

func (i *TokenIssuer) parse(raw string) (uuid.UUID, accessClaims, error) {
	var claims accessClaims
	token, err := jwt.ParseWithClaims(raw, &claims,
		func(*jwt.Token) (any, error) { return i.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(i.issuer),
		jwt.WithAudience(i.audience),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(30*time.Second),
		jwt.WithTimeFunc(i.now),
	)
	if err != nil || !token.Valid || claims.Type != "access" {
		return uuid.Nil, claims, ErrInvalidToken
	}
	id, err := uuid.Parse(claims.Subject)
	if err != nil {
		return uuid.Nil, claims, ErrInvalidToken
	}
	return id, claims, nil
}

// VerifyAccess implements httpx.AccessVerifier.
func (i *TokenIssuer) VerifyAccess(ctx context.Context, raw string) (uuid.UUID, error) {
	if err := ctx.Err(); err != nil {
		return uuid.Nil, err
	}
	id, claims, err := i.parse(raw)
	if err != nil {
		return uuid.Nil, err
	}
	if err := i.validateSession(ctx, id, claims); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// validateSession is shared by ordinary access verification and scoped downloads.
func (i *TokenIssuer) validateSession(ctx context.Context, id uuid.UUID, claims accessClaims) error {
	if i.sessionDB != nil {
		if claims.FamilyID == "" {
			return ErrInvalidToken
		}
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var version int64
		var factor, live bool
		if claims.FamilyID != "" {
			if _, err := uuid.Parse(claims.FamilyID); err != nil {
				return ErrInvalidToken
			}
		}
		err := i.sessionDB.QueryRowContext(ctx, `SELECT security_version,COALESCE(otp_secret,'')<>'',
		 EXISTS(SELECT 1 FROM refresh_tokens WHERE user_id=users.id AND family_id=$2::uuid AND security_version=users.security_version AND mfa=$3 AND revoked_at IS NULL AND expires_at>clock_timestamp() AND family_expires_at>clock_timestamp())
		 FROM users WHERE id=$1`, id, claims.FamilyID, claims.MFA).Scan(&version, &factor, &live)
		if err != nil {
			return err
		}
		if claims.SecurityVersion != version || (factor && !claims.MFA) || !live {
			return ErrInvalidToken
		}
	}
	return nil
}

// GenerateRefreshToken returns the raw token for the client and the SHA-256
// hash that is persisted.
func GenerateRefreshToken() (raw string, hash []byte, err error) {
	b := make([]byte, refreshTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", nil, fmt.Errorf("generate refresh token: %w", err)
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, HashRefreshToken(raw), nil
}

func HashRefreshToken(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}
