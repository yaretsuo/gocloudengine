package config

import (
	"os"
	"path/filepath"
	"testing"
)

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
