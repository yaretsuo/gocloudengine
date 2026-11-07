package httpx

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"golang.org/x/time/rate"
)

func TestProxySpoofCannotResetRateLimit(t *testing.T) {
	proxies, err := ParseTrustedProxies("10.0.0.2")
	if err != nil {
		t.Fatal(err)
	}
	for _, peer := range []string{"198.51.100.9:1234", "10.0.0.2:1234"} {
		t.Run(peer, func(t *testing.T) {
			h := RealIP(true, proxies...)(NewRateLimiter(rate.Limit(0), 3).Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
			for i := range 6 {
				req := httptest.NewRequest(http.MethodPost, "/login", nil)
				req.RemoteAddr = peer
				req.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d, 198.51.100.9", i+1))
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				want := http.StatusNoContent
				if i >= 3 {
					want = http.StatusTooManyRequests
				}
				if rec.Code != want {
					t.Fatalf("attempt %d status=%d want %d", i, rec.Code, want)
				}
			}
		})
	}
}
