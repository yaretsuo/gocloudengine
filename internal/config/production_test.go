package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOCIPublicURLIngress(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("APP_ENV", "oci")
	t.Setenv("APP_STOP_GRACE_PERIOD", "1m")
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("DATABASE_URL_FILE", "")
	t.Setenv("JWT_SECRET_FILE", "")
	t.Setenv("SETUP_TOKEN_HASH", strings.Repeat("a", 64))
	t.Setenv("SETUP_TOKEN_HASH_FILE", "")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	t.Setenv("APP_UNIX_SOCKET", "")
	t.Setenv("TRUSTED_PROXY_UID", "")
	t.Setenv("TRUSTED_PROXY_CIDRS", "")
	t.Setenv("TRUST_PROXY", "false")

	for _, scheme := range []string{"https", "HTTPS", "Https"} {
		t.Run(scheme, func(t *testing.T) {
			origin := scheme + "://cloud.example.com"
			t.Setenv("PUBLIC_BASE_URL", origin)
			_, err := Load()
			require.ErrorContains(t, err, "production requires explicitly trusted TLS proxies")

			t.Setenv("TRUST_PROXY", "true")
			_, err = Load()
			require.ErrorContains(t, err, "TRUSTED_PROXY_CIDRS")

			t.Setenv("TRUSTED_PROXY_CIDRS", "10.0.0.2/32")
			cfg, err := Load()
			require.NoError(t, err)
			require.True(t, cfg.Production)
			require.True(t, cfg.TrustProxy)
			require.Len(t, cfg.TrustedProxies, 1)
			require.Equal(t, origin, cfg.PublicURL)
		})
	}

	t.Setenv("PUBLIC_BASE_URL", "http://127.0.0.1:8080")
	cfg, err := Load()
	require.NoError(t, err)
	require.False(t, cfg.Production)
	require.False(t, cfg.TrustProxy)
	for _, origin := range []string{"http://cloud.example.com", "HTTPS://[bad", "ftp://127.0.0.1", "Https://cloud.example.com/path"} {
		t.Run(origin, func(t *testing.T) {
			t.Setenv("PUBLIC_BASE_URL", origin)
			_, err := Load()
			require.Error(t, err)
		})
	}
	t.Setenv("TRUST_PROXY", "true")
	t.Setenv("TRUSTED_PROXY_CIDRS", "10.0.0.2/32")
	_, err = Load()
	require.ErrorContains(t, err, "OCI HTTP requires")
}

func TestProductionSecretsAndProxyValidation(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("UPLOAD_ROLLOUT_ENABLED", "false")
	t.Setenv("APP_ENV", "production")
	t.Setenv("APP_STOP_GRACE_PERIOD", "1m")
	t.Setenv("PUBLIC_BASE_URL", "https://cloud.example.com")
	t.Setenv("TRUST_PROXY", "true")
	t.Setenv("TRUSTED_PROXY_CIDRS", "10.0.0.2/32")
	root := t.TempDir()
	path := filepath.Join(root, "jwt")
	want := "production-test-0123456789abcdef0123456789"
	if err := os.WriteFile(path, []byte(want+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JWT_SECRET_FILE", path)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.Production || c.JWTSecret != want || len(c.TrustedProxies) != 1 {
		t.Fatal("file secrets/production proxy config not loaded")
	}
	t.Setenv("PUBLIC_BASE_URL", "http://cloud.example.com")
	if _, err := Load(); err == nil {
		t.Fatal("production accepted cleartext public URL")
	}
	t.Setenv("PUBLIC_BASE_URL", "https://cloud.example.com")
	t.Setenv("TRUSTED_PROXY_CIDRS", "")
	if _, err := Load(); err == nil {
		t.Fatal("proxy switch accepted without allowlist")
	}
	t.Setenv("TRUSTED_PROXY_CIDRS", "10.0.0.2")
	t.Setenv("JWT_SECRET_FILE", filepath.Join(root, "missing"))
	if _, err := Load(); err == nil {
		t.Fatal("missing secret fell back to environment")
	}
}

func TestLightweightIngressAndPoolValidation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Unix ingress requires Linux")
	}
	t.Setenv("APP_ENV", "production")
	t.Setenv("APP_STOP_GRACE_PERIOD", "1m")
	t.Setenv("DATABASE_URL", "postgres://unused/test")
	t.Setenv("PUBLIC_BASE_URL", "https://cloud.example.com")
	t.Setenv("TRUST_PROXY", "true")
	t.Setenv("APP_UNIX_SOCKET", "/run/gce/backend.sock")
	t.Setenv("TRUSTED_PROXY_UID", strconv.Itoa(os.Geteuid()+1))
	t.Setenv("DB_MAX_OPEN_CONNS", "6")
	t.Setenv("DB_MAX_IDLE_CONNS", "2")
	t.Setenv("ARGON2_RECLAIM_HEAP", "true")
	cfg, err := Load()
	if err != nil || cfg.DBMaxOpen != 6 || cfg.DBMaxIdle != 2 || cfg.ProxyUID == 0 || !cfg.ArgonHeapReclaim {
		t.Fatalf("load lightweight configuration: %v", err)
	}

	for _, test := range []struct{ key, value string }{
		{"TRUSTED_PROXY_UID", ""}, {"TRUSTED_PROXY_UID", "0"},
		{"TRUSTED_PROXY_CIDRS", "127.0.0.1/32"}, {"APP_UNIX_SOCKET", "relative.sock"},
		{"DB_MAX_OPEN_CONNS", "1"}, {"DB_MAX_IDLE_CONNS", "7"},
	} {
		t.Run(test.key+"="+test.value, func(t *testing.T) {
			t.Setenv(test.key, test.value)
			if _, err := Load(); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}
