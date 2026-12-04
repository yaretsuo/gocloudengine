//go:build integration

package integration

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPostgresVersion(t *testing.T) {
	var version string
	require.NoError(t, testDB.QueryRow(`SELECT version()`).Scan(&version))
	t.Log(version)
	var number int
	require.NoError(t, testDB.QueryRow(`SELECT current_setting('server_version_num')::integer`).Scan(&number))
	want := 17
	image, _, _ := strings.Cut(os.Getenv("GOCLOUD_TEST_POSTGRES_IMAGE"), "@")
	tag := image[strings.LastIndexByte(image, ':')+1:]
	if tag == "16" || strings.HasPrefix(tag, "16-") || strings.HasPrefix(tag, "16.") {
		want = 16
	}
	require.Equal(t, want, number/10000)
}
