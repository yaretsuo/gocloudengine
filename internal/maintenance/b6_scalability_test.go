package maintenance

import (
	"context"
	"errors"
	"fmt"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"testing"
	"time"
)

func TestFsckLargeReportIsBounded(t *testing.T) {
	const n = 200000
	i := NewInspector(generatedFsckStore{n}, emptyFsckStorage{}, nil)
	r, err := i.Run(t.Context(), FsckOptions{BatchSize: 31, SampleLimit: 7})
	require.NoError(t, err)
	require.Equal(t, n, r.Files)
	require.Equal(t, n, r.MissingCount)
	require.Len(t, r.Missing, 7)
	require.Equal(t, n, r.Problems())
}

type generatedObjects struct {
	storage.Storage
	n    int
	fail bool
}

func (s generatedObjects) Walk(ctx context.Context, fn func(string, int64) error) error {
	for n := 1; n <= s.n; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(benchRecord(n).StorageKey, 3); err != nil {
			return err
		}
	}
	return nil
}
func (s generatedObjects) Stat(_ context.Context, key string) (storage.ObjectInfo, error) {
	if s.fail {
		return storage.ObjectInfo{}, errors.New("injected stat failure")
	}
	return storage.ObjectInfo{Key: key, Size: 3, ModTime: time.Unix(1, 0)}, nil
}
func TestFsckCapsUntrackedAndErrorSamples(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			i := NewInspector(generatedFsckStore{}, generatedObjects{n: 10000, fail: fail}, nil)
			r, err := i.Run(t.Context(), FsckOptions{BatchSize: 23, SampleLimit: 5})
			require.Equal(t, 10000, r.Objects)
			if fail {
				require.Error(t, err)
				require.Less(t, len(err.Error()), 1000)
				require.Equal(t, 10000, r.ReadErrors)
			} else {
				require.NoError(t, err)
				require.Equal(t, 10000, r.OrphanCount)
				require.EqualValues(t, 30000, r.OrphanBytes())
				require.Len(t, r.Orphans, 5)
			}
		})
	}
}
func TestFsckCancellationReturnsPartialBoundedReport(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	i := NewInspector(generatedFsckStore{10000}, emptyFsckStorage{}, nil)
	r, err := i.Run(ctx, FsckOptions{BatchSize: 17, SampleLimit: 2, Progress: func(p FsckProgress) {
		if p.Phase == "metadata" {
			cancel()
		}
	}})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 17, r.Files)
	require.Len(t, r.Missing, 2)
	for _, options := range []FsckOptions{{BatchSize: -1}, {BatchSize: 1001}, {SampleLimit: -1}, {SampleLimit: 1001}} {
		_, err := i.Run(t.Context(), options)
		require.Error(t, err)
	}
}
func TestFsckMetadataOnlyDoesNotClaimHashVerification(t *testing.T) {
	i, store, blobs := newFsckFixture(t)
	r := healthyRecord(t, "aa/bb/key", []byte("abcd"))
	store.records = []FileRecord{r}
	blobs.objects[r.StorageKey] = fsckObject{data: []byte("evil"), modTime: fsckNow}
	report, err := i.Run(t.Context(), FsckOptions{MetadataOnly: true})
	require.NoError(t, err)
	require.Zero(t, report.Problems())
	require.Zero(t, report.HashedFiles)
	report, err = i.Run(t.Context(), FsckOptions{})
	require.NoError(t, err)
	require.Equal(t, 1, report.CorruptCount)
	require.Equal(t, 1, report.HashedFiles)
}
func TestJanitorBudgetProgressesPastManyFailedVictims(t *testing.T) {
	svc, store, blobs, _ := newTestJanitor(t)
	svc.fileBudget = 5
	for n := 1; n <= 20; n++ {
		f := FileRef{ID: benchID(n), StorageKey: fmt.Sprint(n)}
		store.files = append(store.files, f)
		blobs.objects[f.StorageKey] = true
		if n <= 10 {
			blobs.failKeys[f.StorageKey] = true
		}
	}
	for range 2 {
		stats, err := svc.RunOnce(t.Context())
		require.Error(t, err)
		require.EqualValues(t, 5, stats.FileAttempts)
		require.True(t, stats.BudgetExhausted)
		require.Zero(t, stats.Files)
	}
	stats, err := svc.RunOnce(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 5, stats.Files)
	require.EqualValues(t, 5, stats.FileAttempts)
	require.Len(t, store.files, 15)
	require.Equal(t, float64(10), svc.Metrics()["janitor_victim_failures_total"])
}
func TestJanitorCancellationHasNoStorageSideEffects(t *testing.T) {
	svc, store, blobs, _ := newTestJanitor(t)
	addFiles(store, blobs, 10)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := svc.RunOnce(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, blobs.deleted)
	require.Len(t, store.files, 10)
}

// Fresh reference probing must win over an earlier absent observation.
type arrivingReferences struct {
	generatedFsckStore
	calls int
}

func (s *arrivingReferences) Referenced(_ context.Context, keys []string) (map[string]bool, error) {
	s.calls++
	refs := map[string]bool{}
	if s.calls > 1 {
		for _, key := range keys {
			refs[key] = true
		}
	}
	return refs, nil
}
func TestFsckRechecksReferencesAfterStorageObservation(t *testing.T) {
	store := &arrivingReferences{}
	r, err := NewInspector(store, generatedObjects{n: 1}, nil).Run(t.Context(), FsckOptions{})
	require.NoError(t, err)
	require.Zero(t, r.OrphanCount)
	require.Equal(t, 1, r.ManagedObjects)
}

// Compile-time assurance: a no-row scan still uses the bounded store contract.
var _ FsckStore = generatedFsckStore{}
