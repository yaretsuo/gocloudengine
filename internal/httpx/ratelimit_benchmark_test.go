package httpx

import (
	"fmt"
	"golang.org/x/time/rate"
	"testing"
	"time"
)

// Fixed time excludes scheduled cleanup and isolates the steady-state full-map
// regression. Initialization/key formatting is outside the measured region.
func BenchmarkRateLimiter(b *testing.B) {
	for _, size := range []int{1000, 10000} {
		for _, parallel := range []bool{false, true} {
			name := fmt.Sprintf("keys=%d/parallel=%t", size, parallel)
			b.Run(name, func(b *testing.B) {
				now := time.Unix(1700000000, 0)
				l := NewRateLimiter(rate.Inf, 1)
				l.now = func() time.Time { return now }
				l.lastCleanup = now
				keys := make([]string, size)
				for i := range keys {
					keys[i] = fmt.Sprintf("192.0.%d.%d", i/256, i%256)
					l.Allow(keys[i])
				}
				b.ReportAllocs()
				b.ResetTimer()
				if parallel {
					b.RunParallel(func(pb *testing.PB) {
						i := 0
						for pb.Next() {
							l.Allow(keys[i%size])
							i++
						}
					})
				} else {
					for i := range b.N {
						l.Allow(keys[i%size])
					}
				}
			})
		}
	}
	b.Run("full/new_key_denied", func(b *testing.B) {
		now := time.Unix(1700000000, 0)
		l := NewRateLimiter(rate.Inf, 1)
		l.now = func() time.Time { return now }
		l.lastCleanup = now
		for i := range rateLimitMaxKeys {
			l.Allow(fmt.Sprint(i))
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if l.Allow("new") {
				b.Fatal("capacity must deny new keys")
			}
		}
	})
}
