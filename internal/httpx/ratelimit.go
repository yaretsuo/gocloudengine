package httpx

import (
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

const (
	rateLimitIdleTTL = 10 * time.Minute
	rateLimitSweep   = time.Minute
	rateLimitMaxKeys = 10_000
)

type rateVisitor struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// RateLimiter is a small per-key (normally per-IP) token bucket. It is intended
// for brute-force protection on authentication endpoints, not as a general
// quota mechanism.
type RateLimiter struct {
	mu          sync.Mutex
	visitors    map[string]*rateVisitor
	limit       rate.Limit
	burst       int
	now         func() time.Time
	lastCleanup time.Time
}

func NewRateLimiter(limit rate.Limit, burst int) *RateLimiter {
	if burst < 1 {
		burst = 1
	}
	now := time.Now
	return &RateLimiter{
		visitors:    make(map[string]*rateVisitor),
		limit:       limit,
		burst:       burst,
		now:         now,
		lastCleanup: now(),
	}
}

// Allow reports whether key may perform another request now.
func (l *RateLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()

	l.sweepLocked(now)

	v, ok := l.visitors[key]
	if !ok {
		// Keep existing buckets/rate history; fail closed for new keys until
		// a scheduled sweep reclaims idle entries. Memory remains bounded.
		if len(l.visitors) >= rateLimitMaxKeys {
			return false
		}
		v = &rateVisitor{limiter: rate.NewLimiter(l.limit, l.burst)}
		l.visitors[key] = v
	}
	v.lastSeen = now
	return v.limiter.AllowN(now, 1)
}

func (l *RateLimiter) sweepLocked(now time.Time) {
	// Capacity never bypasses the cadence: at most one O(capacity) pass per
	// minute, including rejected new keys. No worker or shutdown hook is needed.
	if now.Sub(l.lastCleanup) < rateLimitSweep {
		return
	}
	l.lastCleanup = now
	for key, v := range l.visitors {
		// Dropping a partially depleted slow bucket would mint an early burst.
		if now.Sub(v.lastSeen) > rateLimitIdleTTL && v.limiter.TokensAt(now) >= float64(l.burst) {
			delete(l.visitors, key)
		}
	}
}

func (l *RateLimiter) retryAfterSeconds() int {
	if l.limit <= 0 || math.IsInf(float64(l.limit), 0) {
		return 60
	}
	seconds := int(math.Ceil(1 / float64(l.limit)))
	if seconds < 1 {
		return 1
	}
	return seconds
}

// Middleware rejects requests over the limit with 429 and a Retry-After header.
func (l *RateLimiter) Middleware(next http.Handler) http.Handler {
	return l.keyMiddleware(next, clientKey)
}

// AccountMiddleware shares a bucket across all sessions of the authenticated account.
func (l *RateLimiter) AccountMiddleware(next http.Handler) http.Handler {
	return l.keyMiddleware(next, func(r *http.Request) string {
		session, _ := SessionFrom(r.Context())
		return session.UserID.String()
	})
}

func (l *RateLimiter) keyMiddleware(next http.Handler, key func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !l.Allow(key(r)) {
			w.Header().Set("Retry-After", strconv.Itoa(l.retryAfterSeconds()))
			WriteError(w, r, apperr.New(http.StatusTooManyRequests, "rate_limited", "too many requests"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RateLimit returns a per-IP rate-limiting middleware.
func RateLimit(limit rate.Limit, burst int) func(http.Handler) http.Handler {
	return NewRateLimiter(limit, burst).Middleware
}

func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		if ip, err := netip.ParseAddr(host); err == nil {
			return ip.Unmap().String()
		}
		return host
	}
	if ip, err := netip.ParseAddr(r.RemoteAddr); err == nil {
		return ip.Unmap().String()
	}
	return r.RemoteAddr
}
