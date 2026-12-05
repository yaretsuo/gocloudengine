package config

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/upload"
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
			if n >= 0 {
				require.NoError(t, err)
				require.Equal(t, n, cfg.MaxUploadBytes)
				want := min(n, upload.MaxSupportedUploadBytes)
				if n == 0 {
					want = upload.DefaultMultipartBytes
				}
				require.Equal(t, want, cfg.UploadPolicy.MaxUploadBytes)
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

func TestConfigRejectsNumericParseEdges(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("DATABASE_URL_FILE", "")
	t.Setenv("JWT_SECRET_FILE", "")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	t.Setenv("APP_ENV", "development")
	t.Setenv("PUBLIC_BASE_URL", "http://localhost:8080")
	_, err := Load()
	require.NoError(t, err, "control configuration must be valid")
	for _, tc := range []struct {
		name, key, value string
	}{
		{"upload_int64_overflow", "MAX_UPLOAD_BYTES", "9223372036854775808"},
		{"upload_int64_underflow", "MAX_UPLOAD_BYTES", "-9223372036854775809"},
		{"upload_not_an_integer", "MAX_UPLOAD_BYTES", "1.5"},
		{"quota_int64_overflow", "DEFAULT_QUOTA_BYTES", "9223372036854775808"},
		{"access_max_duration", "ACCESS_TOKEN_TTL", "9223372036854775807ns"},
		{"refresh_max_duration", "REFRESH_TOKEN_TTL", "9223372036854775807ns"},
		{"family_max_duration", "REFRESH_FAMILY_MAX_AGE", "9223372036854775807ns"},
		{"access_duration_overflow", "ACCESS_TOKEN_TTL", "9223372036854775808ns"},
		{"refresh_duration_overflow", "REFRESH_TOKEN_TTL", "9223372036854775808ns"},
		{"family_duration_overflow", "REFRESH_FAMILY_MAX_AGE", "9223372036854775808ns"},
		{"retention_duration_overflow", "TRASH_RETENTION", "9223372036854775808ns"},
		{"janitor_duration_overflow", "JANITOR_INTERVAL", "9223372036854775808ns"},
		{"shutdown_duration_overflow", "SHUTDOWN_TIMEOUT", "9223372036854775808ns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			_, err := Load()
			require.ErrorContains(t, err, tc.key)
		})
	}
}

func TestPublicURLHostLengthBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, host string
		ok         bool
	}{
		{"label_max", strings.Repeat("a", 63) + ".example", true},
		{"label_too_long", strings.Repeat("a", 64) + ".example", false},
		{"host_max", strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 61), true},
		{"host_too_long", strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 62), false},
		{"fqdn_trailing_dot", "cloud.example.com.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validatePublicURL("https://"+tc.host, true)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestPublicURLLoadPreservesDeploymentPrefix(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("DATABASE_URL_FILE", "")
	t.Setenv("JWT_SECRET_FILE", "")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	t.Setenv("APP_ENV", "development")
	for _, tc := range []struct{ value, want string }{
		{"http://localhost:8080/", "http://localhost:8080"},
		{"https://cloud.example.com/base///", "https://cloud.example.com/base"},
		{"https://cloud.example.com/space%20ok/", "https://cloud.example.com/space%20ok"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("PUBLIC_BASE_URL", tc.value)
			cfg, err := Load()
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.PublicURL)
		})
	}
}

func TestAuditRetentionConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("DATABASE_URL_FILE", "")
	t.Setenv("JWT_SECRET_FILE", "")
	t.Setenv("APP_ENV", "development")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	t.Setenv("PUBLIC_BASE_URL", "http://localhost:8080")
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", 2160 * time.Hour}, {"72h15m", 72*time.Hour + 15*time.Minute},
		{"1us", time.Microsecond}, {"9007199254740992us", (1 << 53) * time.Microsecond},
		{"0", 0}, {"-1h", 0}, {"999ns", 0}, {"1us1ns", 0}, {"72 hours", 0},
		{"9007199254740993us", 0}, {"9223372036854775808ns", 0},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("AUDIT_RETENTION", tc.value)
			cfg, err := Load()
			if tc.want == 0 {
				require.ErrorContains(t, err, "AUDIT_RETENTION")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.AuditRetention)
		})
	}
}
