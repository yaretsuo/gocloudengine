package maintenance

import (
	"context"
	"encoding/binary"
	"fmt"
	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"io"
	"log/slog"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

type generatedFsckStore struct{ n int }

func benchID(n int) uuid.UUID {
	var id uuid.UUID
	binary.BigEndian.PutUint64(id[8:], uint64(n))
	return id
}
func benchRecord(n int) FileRecord {
	return FileRecord{ID: benchID(n), StorageKey: fmt.Sprintf("00/00/%s", benchID(n)), Size: 0}
}
func (s generatedFsckStore) AllFiles(context.Context) ([]FileRecord, error) {
	return s.records(1, s.n), nil
}
func (s generatedFsckStore) records(first, last int) []FileRecord {
	rows := make([]FileRecord, 0, max(0, last-first+1))
	for i := first; i <= last; i++ {
		rows = append(rows, benchRecord(i))
	}
	return rows
}
func (s generatedFsckStore) FileScanEnd(context.Context) (*uuid.UUID, error) {
	end := benchID(s.n)
	return &end, nil
}
func (s generatedFsckStore) FilesPage(_ context.Context, after *uuid.UUID, end uuid.UUID, limit int) ([]FileRecord, error) {
	first := 1
	if after != nil {
		first = int(binary.BigEndian.Uint64(after[8:])) + 1
	}
	last := min(s.n, int(binary.BigEndian.Uint64(end[8:])), first+limit-1)
	return s.records(first, last), nil
}
func (s generatedFsckStore) CurrentFile(_ context.Context, id uuid.UUID) (FileRecord, bool, error) {
	n := int(binary.BigEndian.Uint64(id[8:]))
	return benchRecord(n), n > 0 && n <= s.n, nil
}
func (s generatedFsckStore) Referenced(context.Context, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

type emptyFsckStorage struct{ storage.Storage }

func (emptyFsckStorage) Walk(context.Context, func(string, int64) error) error { return nil }
func (emptyFsckStorage) Stat(context.Context, string) (storage.ObjectInfo, error) {
	return storage.ObjectInfo{}, storage.ErrNotFound
}
func BenchmarkFsckLarge(b *testing.B) {
	for _, n := range []int{10000, 100000, 500000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var peak uint64
			b.ReportAllocs()
			for range b.N {
				runtime.GC()
				var base runtime.MemStats
				runtime.ReadMemStats(&base)
				done := make(chan struct{})
				stopped := make(chan struct{})
				var observed atomic.Uint64
				sample := func() {
					var m runtime.MemStats
					runtime.ReadMemStats(&m)
					if m.HeapAlloc > base.HeapAlloc {
						v := m.HeapAlloc - base.HeapAlloc
						for old := observed.Load(); v > old && !observed.CompareAndSwap(old, v); old = observed.Load() {
						}
					}
				}
				go func() {
					defer close(stopped)
					timer := time.NewTicker(time.Millisecond)
					defer timer.Stop()
					for {
						select {
						case <-done:
							return
						case <-timer.C:
							sample()
						}
					}
				}()
				report, err := NewInspector(generatedFsckStore{n}, emptyFsckStorage{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Run(context.Background(), FsckOptions{})
				sample()
				close(done)
				<-stopped
				if err != nil {
					b.Fatal(err)
				}
				if report.Files != n {
					b.Fatal(report.Files)
				}
				runtime.KeepAlive(report)
				peak = max(peak, observed.Load())
			}
			b.ReportMetric(float64(peak), "peak_heap_bytes")
		})
	}
}
