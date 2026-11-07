package httpx

import (
	"fmt"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fullLimiter(t *testing.T) (*RateLimiter, time.Time) {
	t.Helper()
	now := time.Unix(1700000000, 0)
	l := NewRateLimiter(rate.Every(time.Second), 1)
	l.now = func() time.Time { return now }
	l.lastCleanup = now
	for i := range rateLimitMaxKeys {
		require.True(t, l.Allow(fmt.Sprint(i)))
	}
	return l, now
}
func TestFullLimiterDoesNotSweepPerRequest(t *testing.T) {
	l, now := fullLimiter(t)
	l.visitors["0"].lastSeen = now.Add(-rateLimitIdleTTL - time.Second)
	for range 1000 {
		require.False(t, l.Allow("1"), "existing exhausted bucket must not be reset")
		require.False(t, l.Allow("new"), "new keys fail closed at capacity")
	}
	require.Len(t, l.visitors, rateLimitMaxKeys)
	require.Contains(t, l.visitors, "0", "expired sentinel is retained until scheduled sweep")
	require.Equal(t, now, l.lastCleanup)
	now = now.Add(rateLimitSweep)
	l.now = func() time.Time { return now }
	require.True(t, l.Allow("new"), "scheduled sweep frees the expired entry")
	require.NotContains(t, l.visitors, "0")
	require.Len(t, l.visitors, rateLimitMaxKeys)
	require.True(t, l.Allow("1"), "an existing bucket refills normally")
	require.False(t, l.Allow("1"))
}
func TestLimiterIdleExpiryAndAdmission(t *testing.T) {
	now := time.Unix(1700000000, 0)
	l := NewRateLimiter(rate.Every(time.Second), 1)
	l.now = func() time.Time { return now }
	l.lastCleanup = now
	require.True(t, l.Allow("idle"))
	require.True(t, l.Allow("active"))
	now = now.Add(rateLimitIdleTTL)
	require.True(t, l.Allow("active"))
	require.Contains(t, l.visitors, "idle", "expiry boundary is strictly greater than idle TTL")
	now = now.Add(rateLimitSweep)
	require.True(t, l.Allow("new"))
	require.NotContains(t, l.visitors, "idle")
	require.Contains(t, l.visitors, "active")
}
func TestFullLimiterParallelExistingAndNewKeys(t *testing.T) {
	l, _ := fullLimiter(t)
	// Leave one free slot. Concurrent admission must allocate only one bucket.
	delete(l.visitors, "0")
	var accepted atomic.Int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if l.Allow(fmt.Sprintf("new-%d", i)) {
				accepted.Add(1)
			}
			for range 100 {
				l.Allow("1")
			}
		}(i)
	}
	close(start)
	wg.Wait()
	require.EqualValues(t, 1, accepted.Load())
	require.Len(t, l.visitors, rateLimitMaxKeys)
}
func TestLimiterParallelBurstIsExact(t *testing.T) {
	now := time.Unix(1700000000, 0)
	l := NewRateLimiter(0, 10)
	l.now = func() time.Time { return now }
	l.lastCleanup = now
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for range 128 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.Allow("same") {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 10, accepted.Load())
}

func TestIdleCleanupDoesNotResetUnrefilledBucket(t *testing.T) {
	now := time.Unix(1700000000, 0)
	l := NewRateLimiter(rate.Every(time.Hour), 1)
	l.now = func() time.Time { return now }
	l.lastCleanup = now
	require.True(t, l.Allow("slow"))
	now = now.Add(rateLimitIdleTTL + rateLimitSweep)
	require.False(t, l.Allow("slow"), "idle expiry cannot grant an early burst")
	now = now.Add(time.Hour)
	require.True(t, l.Allow("slow"))
}
