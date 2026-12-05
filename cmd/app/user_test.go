package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUserSecretArgumentsAreRejectedWithoutEcho(t *testing.T) {
	const input = "secret-fixture-value"
	for _, args := range [][]string{
		{"create", "--email", "user@example.com", "--password=" + input},
		{"reset-password", "--email", "user@example.com", "--password-stdin", input},
		{"set-quota", "--email", "user@example.com", "--quota-bytes", input},
		{"recover-admin-totp", "--email", "admin@example.com", "--code", input},
	} {
		err := runUser(args)
		require.ErrorContains(t, err, "usage:")
		require.NotContains(t, err.Error(), input)
	}
}

func TestUserPasswordStdin(t *testing.T) {
	for _, raw := range []string{"fixture password", "fixture password\n", "fixture password\r\n"} {
		password, err := readPasswordStdin(strings.NewReader(raw))
		require.NoError(t, err)
		require.Equal(t, "fixture password", password)
	}
	for _, raw := range []string{"first\nsecond\n", strings.Repeat("x", 4096)} {
		_, err := readPasswordStdin(strings.NewReader(raw))
		require.Error(t, err)
	}
}
