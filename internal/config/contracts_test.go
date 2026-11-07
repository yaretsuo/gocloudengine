package config

import (
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/upload"
	"math"
	"strconv"
	"testing"
)

func TestPublicURLContract(t *testing.T) {
	for _, tc := range []struct {
		value          string
		production, ok bool
	}{
		{"http://localhost:8080", false, true}, {"http://127.0.0.1:1/prefix", false, true},
		{"https://cloud.example.com/base", true, true}, {"https://[::1]:65535", true, true},
		{"http://dev_app:8080", false, true}, {"https://xn--e1afmkfd.xn--p1ai", true, true},
		{"http://cloud.example.com", true, false}, {"", false, false}, {"/relative", false, false},
		{"//host", false, false}, {"javascript:alert(1)", false, false}, {"http:host", false, false},
		{"ftp://host", false, false}, {"https:///path", false, false}, {"https://user:pw@host", false, false},
		{"https://host?x=1", false, false}, {"https://host?", false, false}, {"https://host#frag", false, false},
		{"https://host#", false, false}, {"https://host:0", false, false}, {"https://host:65536", false, false},
		{"https://host:", false, false}, {"https://host:bad", false, false}, {"https://:443", false, false},
		{"https://[not-ip]", false, false}, {"http://::1", false, false}, {"https://a..b", false, false},
		{"https://-host", false, false}, {"https://host/a b", false, false}, {"https://host\\evil", false, false},
		{"https://host\n", false, false}, {"https://host/%20path", false, true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			err := validatePublicURL(tc.value, tc.production)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	t.Setenv("APP_ENV", "development")
	t.Setenv("PUBLIC_BASE_URL", "/relative")
	_, err := Load()
	require.ErrorContains(t, err, "PUBLIC_BASE_URL")
}
func TestUploadSizeConfigBoundaries(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	t.Setenv("UPLOAD_STAGING_MAX_BYTES", strconv.FormatInt(2*upload.MaxSupportedUploadBytes, 10))
	for _, n := range []int64{1, 1 << 30, upload.MaxSupportedUploadBytes, 0, -1, upload.MaxSupportedUploadBytes + 1, math.MaxInt64 - (4 << 20), math.MaxInt64} {
		t.Run(strconv.FormatInt(n, 10), func(t *testing.T) {
			t.Setenv("MAX_UPLOAD_BYTES", strconv.FormatInt(n, 10))
			cfg, err := Load()
			if n > 0 && n <= upload.MaxSupportedUploadBytes {
				require.NoError(t, err)
				require.Equal(t, n, cfg.MaxUploadBytes)
				require.Equal(t, n, cfg.UploadPolicy.MaxUploadBytes)
			} else {
				require.Error(t, err)
			}
		})
	}
}
func TestAuthTTLBoundaries(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	for _, tc := range []struct {
		key, value string
		ok         bool
	}{
		{"ACCESS_TOKEN_TTL", "1s", true}, {"ACCESS_TOKEN_TTL", "24h", true}, {"ACCESS_TOKEN_TTL", "24h1ns", false},
		{"ACCESS_TOKEN_TTL", "999ms", false}, {"ACCESS_TOKEN_TTL", "0s", false}, {"ACCESS_TOKEN_TTL", "-1s", false},
		{"REFRESH_TOKEN_TTL", "1s", true}, {"REFRESH_TOKEN_TTL", "8760h", true}, {"REFRESH_TOKEN_TTL", "8760h1ns", false},
		{"REFRESH_TOKEN_TTL", "1ns", false}, {"REFRESH_TOKEN_TTL", "999999999999999999999h", false},
		{"REFRESH_FAMILY_MAX_AGE", "1s", true}, {"REFRESH_FAMILY_MAX_AGE", "8760h", true},
		{"REFRESH_FAMILY_MAX_AGE", "999ms", false}, {"REFRESH_FAMILY_MAX_AGE", "8760h1ns", false},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			_, err := Load()
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
