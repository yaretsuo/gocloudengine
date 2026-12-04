// Package diagnostics provides bounded, process-local Prometheus metrics without
// a collector dependency. It never labels metrics with URLs, IPs or identifiers.
package diagnostics

import (
	"database/sql"
	"fmt"
	"net/http"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync/atomic"
	"time"
)

type Metrics struct {
	DB          *sql.DB
	StorageRoot string
	Extra       func() map[string]float64
	started     time.Time
	active      [3]atomic.Int64
	responses   [6]atomic.Uint64
	buckets     [7]atomic.Uint64
	latency     atomic.Uint64
}

var bounds = [...]float64{.01, .1, 1, 10, 60, 600}

func New(db *sql.DB, root string) *Metrics {
	return &Metrics{DB: db, StorageRoot: root, started: time.Now()}
}

type response struct {
	http.ResponseWriter
	status int
}

func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *response) WriteHeader(code int) {
	if code < 200 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if w.status == 0 {
		w.status = code
		w.ResponseWriter.WriteHeader(code)
	}
}
func (w *response) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (m *Metrics) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" || r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		kind := 0
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/files" {
			kind = 1
		}
		if r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, "/s/") || strings.HasSuffix(r.URL.Path, "/content")) {
			kind = 2
		}
		start := time.Now()
		m.active[kind].Add(1)
		rec := &response{ResponseWriter: w}
		defer func() {
			panicValue := recover()
			m.active[kind].Add(-1)
			code := rec.status
			if code == 0 {
				code = http.StatusOK
				if panicValue != nil {
					code = http.StatusInternalServerError
				}
			}
			if code/100 < len(m.responses) {
				m.responses[code/100].Add(1)
			}
			elapsed := time.Since(start)
			m.latency.Add(uint64(elapsed))
			bucket := len(bounds)
			for i, bound := range bounds {
				if elapsed.Seconds() <= bound {
					bucket = i
					break
				}
			}
			m.buckets[bucket].Add(1)
			if panicValue != nil {
				panic(panicValue)
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	metric := func(name string, value any) { fmt.Fprintf(w, "gce_%s %v\n", name, value) }
	metric("uptime_seconds", time.Since(m.started).Seconds())
	metric("goroutines", runtime.NumGoroutine())
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	metric("heap_bytes", mem.Alloc)
	metric("heap_inuse_bytes", mem.HeapInuse)
	metric("go_memory_bytes", mem.Sys-mem.HeapReleased)
	metric("go_gc_cycles_total", mem.NumGC)
	metric("go_gc_pause_seconds_total", float64(mem.PauseTotalNs)/float64(time.Second))
	samples := []metrics.Sample{{Name: "/cpu/classes/gc/total:cpu-seconds"}, {Name: "/gc/gomemlimit:bytes"}, {Name: "/gc/gogc:percent"}}
	metrics.Read(samples)
	metric("go_gc_cpu_seconds_total", samples[0].Value.Float64())
	metric("go_memory_limit_bytes", samples[1].Value.Uint64())
	metric("go_gc_percent", samples[2].Value.Uint64())
	metric("go_max_procs", runtime.GOMAXPROCS(0))
	for i, kind := range []string{"other", "upload", "download"} {
		fmt.Fprintf(w, "gce_http_in_flight{kind=%q} %d\n", kind, m.active[i].Load())
	}
	for i := 2; i < len(m.responses); i++ {
		fmt.Fprintf(w, "gce_http_responses_total{class=\"%dxx\"} %d\n", i, m.responses[i].Load())
	}
	var count uint64
	for i := range m.buckets {
		count += m.buckets[i].Load()
		le := "+Inf"
		if i < len(bounds) {
			le = fmt.Sprint(bounds[i])
		}
		fmt.Fprintf(w, "gce_http_duration_seconds_bucket{le=%q} %d\n", le, count)
	}
	metric("http_duration_seconds_count", count)
	metric("http_duration_seconds_sum", float64(m.latency.Load())/float64(time.Second))
	if m.DB != nil {
		s := m.DB.Stats()
		metric("db_connections_max", s.MaxOpenConnections)
		metric("db_connections_open", s.OpenConnections)
		metric("db_connections_in_use", s.InUse)
		metric("db_connections_idle", s.Idle)
		metric("db_pool_wait_total", s.WaitCount)
		metric("db_pool_wait_seconds_total", s.WaitDuration.Seconds())
	}
	bytes, inodes, err := diskAvailable(m.StorageRoot)
	if err == nil {
		metric("storage_stat_ok", 1)
		metric("storage_available_bytes", bytes)
		metric("storage_available_inodes", inodes)
	} else {
		metric("storage_stat_ok", 0)
	}
	if m.Extra != nil {
		for name, value := range m.Extra() {
			metric(name, value)
		}
	}
}
