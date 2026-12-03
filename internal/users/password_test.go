package users

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/argon2"
)

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=2,p=4$"))

	ok, err := VerifyPassword(hash, "correct horse battery staple")
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = VerifyPassword(hash, "wrong")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestVerifyPasswordWithReclaimSupportsLargerWorkFactor(t *testing.T) {
	const password = "legacy test password"
	salt := []byte("go-cloud-test-salt")
	key := argon2.IDKey([]byte(password), salt, 1, 66560, 1, 32)
	format := base64.RawStdEncoding
	phc := "$argon2id$v=19$m=66560,t=1,p=1$" + format.EncodeToString(salt) + "$" + format.EncodeToString(key)
	ok, err := VerifyPasswordWithReclaim(phc, password)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = VerifyPasswordWithReclaim(phc, "wrong")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestHashPasswordUsesRandomSalt(t *testing.T) {
	a, err := HashPassword("same-password")
	require.NoError(t, err)
	b, err := HashPassword("same-password")
	require.NoError(t, err)
	require.NotEqual(t, a, b)
}

func TestVerifyPasswordRejectsMalformedHash(t *testing.T) {
	cases := []string{
		"",
		"plaintext",
		"$argon2i$v=19$m=65536,t=2,p=4$c2FsdHNhbHRzYWx0c2FsdA$aaaa",
		"$argon2id$v=18$m=65536,t=2,p=4$c2FsdHNhbHRzYWx0c2FsdA$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"$argon2id$v=19$m=1,t=2,p=4$c2FsdHNhbHRzYWx0c2FsdA$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"$argon2id$v=19$m=65536,t=0,p=4$c2FsdHNhbHRzYWx0c2FsdA$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"$argon2id$v=19$m=65536,t=2,p=4$!!!$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"$argon2id$v=19$m=65536,t=2,p=4$c2FsdHNhbHRzYWx0c2FsdA$!!!",
	}
	for _, encoded := range cases {
		t.Run(encoded, func(t *testing.T) {
			ok, err := VerifyPassword(encoded, "x")
			require.Error(t, err)
			require.False(t, ok)
		})
	}
}

func TestNormalizeEmail(t *testing.T) {
	got, err := NormalizeEmail("  User@Example.COM ")
	require.NoError(t, err)
	require.Equal(t, "user@example.com", got)

	for _, bad := range []string{"", "not-an-email", "a@b", "Name <a@b.com>", "a b@example.com"} {
		_, err := NormalizeEmail(bad)
		require.Error(t, err, bad)
	}
}

func TestValidatePassword(t *testing.T) {
	require.NoError(t, ValidatePassword("12345678"))
	require.Error(t, ValidatePassword("short"))
	require.Error(t, ValidatePassword(strings.Repeat("x", maxPasswordLen+1)))
}
