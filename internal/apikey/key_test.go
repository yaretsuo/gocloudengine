package apikey

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestKeys(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id, raw, hash := Generate()
		parsed, ok := parse(raw)
		require.True(t, ok)
		require.Equal(t, id, parsed)
		require.Len(t, hash, 32)
		require.False(t, seen[string(hash)])
		seen[string(hash)] = true
		for _, bad := range []string{"", raw + "=", raw[:len(raw)-1], raw[:len(raw)-1] + "B", strings.ToUpper(raw), strings.Replace(raw, "v1", "v2", 1)} {
			_, ok := parse(bad)
			require.False(t, ok)
		}
	}
	for m := Mask(1); m <= 15; m++ {
		v, err := ParsePermissions(m.Names())
		require.NoError(t, err)
		require.Equal(t, m, v)
		require.False(t, m.Allows(0))
	}
	for _, bad := range [][]string{nil, {"admin"}, {"read", "read"}, {"Write"}} {
		_, err := ParsePermissions(bad)
		require.Error(t, err)
	}
}
