package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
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

const accessClockLeeway = 30 * time.Second

func (i *TokenIssuer) parse(raw string) (uuid.UUID, accessClaims, error) {
	var claims accessClaims
	token, err := jwt.ParseWithClaims(raw, &claims,
		func(*jwt.Token) (any, error) { return i.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(i.issuer),
		jwt.WithAudience(i.audience),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(accessClockLeeway),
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
func (i *TokenIssuer) VerifyAccess(ctx context.Context, raw string) (httpx.SessionIdentity, error) {
	if err := ctx.Err(); err != nil {
		return httpx.SessionIdentity{}, err
	}
	id, claims, err := i.parse(raw)
	if err != nil {
		return httpx.SessionIdentity{}, err
	}
	return i.validateSession(ctx, id, claims)
}

// validateSession is shared by ordinary access verification and scoped downloads.
func (i *TokenIssuer) validateSession(ctx context.Context, id uuid.UUID, claims accessClaims) (httpx.SessionIdentity, error) {
	if i.sessionDB == nil {
		return httpx.SessionIdentity{}, ErrInvalidToken
	}
	familyID, err := uuid.Parse(claims.FamilyID)
	if err != nil {
		return httpx.SessionIdentity{}, ErrInvalidToken
	}
	session := httpx.SessionIdentity{
		UserID: id, FamilyID: familyID, SecurityVersion: claims.SecurityVersion, MFA: claims.MFA,
	}
	if claims.ExpiresAt != nil {
		session.ValidUntil = claims.ExpiresAt.Add(accessClockLeeway)
	}
	session.Role, err = CheckSession(ctx, i.sessionDB, session)
	if err != nil {
		return httpx.SessionIdentity{}, err
	}
	return session, nil
}

// CheckSession revalidates the signed identity against current account and
// family state and returns the current role. Write callers hold the user lock.
func CheckSession(ctx context.Context, q database.Querier, session httpx.SessionIdentity) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var role string
	var version int64
	var mfa, blocked, passwordChangeRequired, live bool
	err := q.QueryRowContext(ctx, `
		SELECT role, security_version, COALESCE(otp_secret,'')<>'', blocked_at IS NOT NULL, password_change_required,
		       EXISTS(SELECT 1 FROM refresh_tokens WHERE user_id=users.id AND family_id=$2
		              AND security_version=users.security_version AND mfa=$3 AND revoked_at IS NULL
		              AND expires_at>clock_timestamp() AND family_expires_at>clock_timestamp())
		FROM users WHERE id=$1`, session.UserID, session.FamilyID, session.MFA).Scan(&role, &version, &mfa, &blocked, &passwordChangeRequired, &live)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrInvalidToken
	}
	if err != nil {
		return "", err
	}
	if blocked || passwordChangeRequired || session.SecurityVersion != version || session.MFA != mfa || !live {
		return "", ErrInvalidToken
	}
	return role, nil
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
