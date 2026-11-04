package config

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestUploadActivationRequiresCapacityAndValidPolicy(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	t.Setenv("UPLOAD_JOURNAL_MAX_BYTES", "0")
	c, err := Load()
	require.NoError(t, err)
	require.False(t, c.UploadEnabled)
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "true")
	_, err = Load()
	require.ErrorContains(t, err, "UPLOAD_JOURNAL_MAX_BYTES")
	t.Setenv("UPLOAD_JOURNAL_MAX_BYTES", "1073741824")
	c, err = Load()
	require.NoError(t, err)
	require.True(t, c.UploadEnabled)
	require.Equal(t, c.MaxUploadBytes, c.UploadPolicy.MaxUploadBytes)
	t.Setenv("UPLOAD_RECONCILE_RATE", "NaN")
	_, err = Load()
	require.Error(t, err)
	t.Setenv("UPLOAD_RECONCILE_RATE", "20")
	t.Setenv("UPLOAD_IDLE_TIMEOUT", "0s")
	_, err = Load()
	require.Error(t, err)
	t.Setenv("UPLOAD_IDLE_TIMEOUT", "1m")
	t.Setenv("UPLOAD_TOMBSTONE_RETENTION", "24h")
	_, err = Load()
	require.ErrorContains(t, err, "must be infinite")
	t.Setenv("UPLOAD_TOMBSTONE_RETENTION", "infinite")
	t.Setenv("UPLOAD_CLEANUP_RECHECKS", "2m,1h,24h")
	c, err = Load()
	require.NoError(t, err)
	require.Len(t, c.UploadRechecks, 3)
	t.Setenv("UPLOAD_CLEANUP_RECHECKS", "1m,2m")
	_, err = Load()
	require.Error(t, err)
}
