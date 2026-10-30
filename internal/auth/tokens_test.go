package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func testIssuer() *TokenIssuer {
	return NewTokenIssuer("01234567890123456789012345678901", 15*time.Minute)
}

func TestTokenIssuerRoundTrip(t *testing.T) {
	issuer := testIssuer()
	userID := uuid.New()

	raw, expiry, err := issuer.Issue(userID)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().Add(15*time.Minute), expiry, 2*time.Second)

	got, err := issuer.Verify(raw)
	require.NoError(t, err)
	require.Equal(t, userID, got)
}

func TestTokenIssuerRejectsExpiredToken(t *testing.T) {
	issuer := testIssuer()
	now := time.Now()
	issuer.now = func() time.Time { return now }

	raw, _, err := issuer.Issue(uuid.New())
	require.NoError(t, err)

	issuer.now = func() time.Time { return now.Add(16 * time.Minute) }
	_, err = issuer.Verify(raw)
	require.ErrorIs(t, err, ErrInvalidToken)
}

func TestTokenIssuerRejectsWrongSecret(t *testing.T) {
	issuer := testIssuer()
	raw, _, err := issuer.Issue(uuid.New())
	require.NoError(t, err)

	other := NewTokenIssuer("abcdefghijklmnopqrstuvwxyz123456", 15*time.Minute)
	_, err = other.Verify(raw)
	require.ErrorIs(t, err, ErrInvalidToken)
}

func TestTokenIssuerRejectsWrongAlgorithm(t *testing.T) {
	issuer := testIssuer()
	userID := uuid.New()
	now := time.Now()
	claims := accessClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID.String(),
			Issuer:    issuer.issuer,
			Audience:  jwt.ClaimStrings{issuer.audience},
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
		Type: "access",
	}
	raw, err := jwt.NewWithClaims(jwt.SigningMethodHS512, claims).SignedString(issuer.secret)
	require.NoError(t, err)

	_, err = issuer.Verify(raw)
	require.ErrorIs(t, err, ErrInvalidToken)
}

func TestTokenIssuerRejectsRefreshTypedToken(t *testing.T) {
	issuer := testIssuer()
	now := time.Now()
	claims := accessClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   uuid.NewString(),
			Issuer:    issuer.issuer,
			Audience:  jwt.ClaimStrings{issuer.audience},
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
		Type: "refresh",
	}
	raw, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(issuer.secret)
	require.NoError(t, err)

	_, err = issuer.Verify(raw)
	require.ErrorIs(t, err, ErrInvalidToken)
}

func TestRefreshTokenGeneration(t *testing.T) {
	raw, hash, err := GenerateRefreshToken()
	require.NoError(t, err)
	require.Len(t, raw, 43)
	require.Len(t, hash, 32)
	require.Equal(t, hash, HashRefreshToken(raw))

	other, _, err := GenerateRefreshToken()
	require.NoError(t, err)
	require.NotEqual(t, raw, other)
}
