package config

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestResourceLimitsConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	c, err := Load()
	require.NoError(t, err)
	require.Equal(t, 8, c.Resources.Uploads)
	require.Zero(t, c.Resources.StagingBytes)
	for _, tc := range []struct{ key, value string }{
		{"UPLOAD_MAX_CONCURRENT", "0"}, {"UPLOAD_MAX_CONCURRENT_PER_USER", "99"},
		{"UPLOAD_STAGING_MAX_BYTES", "-1"}, {"STORAGE_MIN_FREE_BYTES", "-1"},
		{"MAX_FILES_PER_USER", "0"}, {"ARGON2_QUEUE_SIZE", "-1"}, {"ARGON2_MAX_CONCURRENT", "100000000000000000000"},
	} {
		t.Run(tc.key, func(t *testing.T) { t.Setenv(tc.key, tc.value); _, err := Load(); require.Error(t, err) })
	}
}
