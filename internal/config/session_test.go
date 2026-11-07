package config

import (
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestRefreshFamilyLifetimeConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	t.Setenv("REFRESH_FAMILY_MAX_AGE", "")
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, 30*24*time.Hour, cfg.RefreshFamilyMaxAge)
	for _, value := range []string{"0s", "-1h", "8761h", "999999999999999999999h", "nonsense"} {
		t.Run(value, func(t *testing.T) { t.Setenv("REFRESH_FAMILY_MAX_AGE", value); _, err := Load(); require.Error(t, err) })
	}
	t.Setenv("REFRESH_FAMILY_MAX_AGE", "2h")
	cfg, err = Load()
	require.NoError(t, err)
	require.Equal(t, 2*time.Hour, cfg.RefreshFamilyMaxAge)
}
