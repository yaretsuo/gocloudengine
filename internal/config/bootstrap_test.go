package config

import "testing"

func TestBootstrapMode(t *testing.T) {
	for _, tc := range []struct {
		name, mode, url, proxy string
		local                  bool
		invalid                bool
	}{
		{"local default", "auto", "http://127.0.0.1:8080", "false", true, false},
		{"public default", "auto", "https://cloud.example.invalid", "true", false, false},
		{"explicit token", "token", "http://127.0.0.1:8080", "false", false, false},
		{"isolated public local", "local", "https://cloud.example.invalid", "true", true, false},
		{"standalone default", "", "http://127.0.0.1:8080", "false", false, false},
		{"invalid HTTP proxy", "auto", "http://127.0.0.1:8080", "true", false, true},
		{"invalid public HTTP", "auto", "http://cloud.example.invalid", "false", false, true},
		{"invalid mode", "unknown", "http://127.0.0.1:8080", "false", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BOOTSTRAP_MODE", tc.mode)
			t.Setenv("PUBLIC_BASE_URL", tc.url)
			t.Setenv("TRUST_PROXY", tc.proxy)
			t.Setenv("BOOTSTRAP_PORT", "18081")
			cfg, err := LoadBootstrap()
			if tc.invalid {
				if err == nil {
					t.Fatal("invalid configuration accepted")
				}
				return
			}
			if err != nil || cfg.Local != tc.local || cfg.Address != "127.0.0.1:18081" {
				t.Fatalf("unexpected bootstrap config: %+v, %v", cfg, err)
			}
		})
	}
}
