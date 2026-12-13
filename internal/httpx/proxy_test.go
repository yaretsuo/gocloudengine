package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTrustedProxyChain(t *testing.T) {
	proxies, err := ParseTrustedProxies("10.0.0.2,2001:db8::2/128")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, peer, xff, want string
		enabled               bool
	}{
		{"direct_spoof", "198.51.100.9:1234", "192.0.2.1", "198.51.100.9:1234", true},
		{"disabled", "10.0.0.2:1234", "192.0.2.1", "10.0.0.2:1234", false},
		{"ingress", "10.0.0.2:1234", "198.51.100.9", "198.51.100.9", true},
		{"append_spoof", "10.0.0.2:1234", "192.0.2.1, 198.51.100.9", "198.51.100.9", true},
		{"trusted_hops", "10.0.0.2:1234", "192.0.2.1, 198.51.100.9, 2001:db8::2", "198.51.100.9", true},
		{"malformed", "10.0.0.2:1234", "bad, 198.51.100.9", "10.0.0.2:1234", true},
		{"empty_hop", "10.0.0.2:1234", "192.0.2.1,,198.51.100.9", "10.0.0.2:1234", true},
		{"ipv6", "[2001:db8::2]:1234", "2001:db8::9", "2001:db8::9", true},
		{"mapped", "[::ffff:10.0.0.2]:1234", "::ffff:198.51.100.9", "198.51.100.9", true},
		{"no_xff", "10.0.0.2:1234", "", "10.0.0.2:1234", true},
		{"too_many_hops", "10.0.0.2:1234", strings.Repeat("192.0.2.1,", 32) + "198.51.100.9", "10.0.0.2:1234", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.peer
			req.Header.Set("X-Forwarded-For", tc.xff)
			req.Header.Set("X-Real-IP", "192.0.2.222")
			req.Header.Set("Forwarded", "for=192.0.2.223")
			RealIP(tc.enabled, proxies...)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if r.RemoteAddr != tc.want {
					t.Errorf("IP=%q want %q", r.RemoteAddr, tc.want)
				}
				if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "" || r.Header.Get("Forwarded") != "" {
					t.Error("untrusted headers reached downstream")
				}
			})).ServeHTTP(httptest.NewRecorder(), req)
		})
	}
}

func TestTrustedProxyAllowlistRequired(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.9:1234"
	req.Header.Set("X-Forwarded-For", "192.0.2.1")
	RealIP(true)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.RemoteAddr != "198.51.100.9:1234" {
			t.Fatal("boolean switch granted trust")
		}
	})).ServeHTTP(httptest.NewRecorder(), req)
	for _, raw := range []string{"0.0.0.0/0", "::/0", "proxy.example.com", "10.0.0.2,", "::ffff:10.0.0.0/104", "fe80::1%eth0"} {
		if _, err := ParseTrustedProxies(raw); err == nil {
			t.Errorf("accepted unsafe allowlist %q", raw)
		}
	}
}

func TestTLSIngressRejectsAmbiguousProto(t *testing.T) {
	proxies, err := ParseTrustedProxies("10.0.0.2")
	if err != nil {
		t.Fatal(err)
	}
	h := RealIP(true, proxies...)(RequireTLSIngress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	for _, values := range [][]string{nil, {"https", "http"}, {"http", "https"}, {"https", "https"}, {"https, http"}} {
		req := httptest.NewRequest("GET", "/login", nil)
		req.RemoteAddr = "10.0.0.2:1234"
		req.Header.Set("X-Forwarded-For", "192.0.2.1")
		for _, value := range values {
			req.Header.Add("X-Forwarded-Proto", value)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("proto %q: got %d, want 403", values, rec.Code)
		}
	}
}

func TestProductionRequiresTLSIngress(t *testing.T) {
	proxies, err := ParseTrustedProxies("10.0.0.2")
	if err != nil {
		t.Fatal(err)
	}
	h := RealIP(true, proxies...)(RequireTLSIngress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })))
	for _, tc := range []struct {
		path, peer, proto string
		want              int
	}{
		{"/api/v1/me", "198.51.100.9:1234", "https", 403},
		{"/", "10.0.0.2:1234", "http", 403},
		{"/", "10.0.0.2:1234", "https", 204},
		{"/healthz", "127.0.0.1:1234", "", 204},
		{"/readyz", "127.0.0.1:1234", "", 204},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.RemoteAddr = tc.peer
		req.Header.Set("X-Forwarded-For", "192.0.2.1")
		req.Header.Set("X-Forwarded-Proto", tc.proto)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s peer=%s proto=%s status=%d want=%d", tc.path, tc.peer, tc.proto, rec.Code, tc.want)
		}
	}
}
