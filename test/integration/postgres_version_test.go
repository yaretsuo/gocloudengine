//go:build integration

package integration

import (
	"github.com/stretchr/testify/require"
	"os"
	"strings"
	"testing"
)

func TestPostgresVersion(t *testing.T) {
	var version string
	require.NoError(t, testDB.QueryRow(`SELECT version()`).Scan(&version))
	t.Log(version)
	var number int
	require.NoError(t, testDB.QueryRow(`SELECT current_setting('server_version_num')::integer`).Scan(&number))
	want := 17
	if strings.Contains(os.Getenv("GOCLOUD_TEST_POSTGRES_IMAGE"), ":16-") {
		want = 16
	}
	require.Equal(t, want, number/10000)
}
