package diagnostics

import (
	"runtime/metrics"
	"strconv"
)

// RuntimeSnapshot samples a fixed set of process metrics without a collector.
func RuntimeSnapshot() map[string]any {
	samples := []metrics.Sample{
		{Name: "/sched/goroutines:goroutines"},
		{Name: "/sched/gomaxprocs:threads"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
		{Name: "/gc/gomemlimit:bytes"},
		{Name: "/gc/cycles/total:gc-cycles"},
		{Name: "/cpu/classes/gc/total:cpu-seconds"},
	}
	names := [...]string{
		"goroutines", "gomaxprocs", "heap_objects_bytes", "go_mapped_bytes",
		"go_released_bytes", "go_memory_limit_bytes", "gc_cycles", "gc_cpu_seconds",
	}

	metrics.Read(samples)
	result := make(map[string]any, len(samples))
	for i, sample := range samples {
		var value any
		switch sample.Value.Kind() {
		case metrics.KindUint64:
			value = strconv.FormatUint(sample.Value.Uint64(), 10)
		case metrics.KindFloat64:
			value = sample.Value.Float64()
		}
		result[names[i]] = value
	}
	return result
}
