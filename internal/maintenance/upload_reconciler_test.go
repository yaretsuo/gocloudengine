package maintenance

import (
	"database/sql"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

func TestUploadReconcilerRequiresBoundedPolicy(t *testing.T) {
	db := &sql.DB{}
	repo := files.NewUploadOperations(db)
	blobs, err := storage.NewLocal(t.TempDir())
	require.NoError(t, err)
	defer blobs.Close()
	valid := UploadReconcilePolicy{Batch: 100, Concurrency: 4, RatePerSecond: 20, PassTimeout: time.Minute, SQLTimeout: time.Second, IOTimeout: time.Second, Heartbeat: time.Second, Interval: time.Second, OverdueAfter: time.Hour}
	_, err = NewUploadReconciler(db, repo, blobs, valid, nil)
	require.NoError(t, err)
	for _, mutate := range []func(*UploadReconcilePolicy){
		func(p *UploadReconcilePolicy) { p.Batch = 1 }, func(p *UploadReconcilePolicy) { p.Concurrency = 0 }, func(p *UploadReconcilePolicy) { p.Concurrency = p.Batch + 1 },
		func(p *UploadReconcilePolicy) { p.RatePerSecond = 0 }, func(p *UploadReconcilePolicy) { p.RatePerSecond = math.Inf(1) }, func(p *UploadReconcilePolicy) { p.RatePerSecond = math.NaN() },
		func(p *UploadReconcilePolicy) { p.PassTimeout = 0 }, func(p *UploadReconcilePolicy) { p.SQLTimeout = 0 }, func(p *UploadReconcilePolicy) { p.IOTimeout = 0 },
		func(p *UploadReconcilePolicy) { p.Heartbeat = p.PassTimeout }, func(p *UploadReconcilePolicy) { p.Interval = 0 }, func(p *UploadReconcilePolicy) { p.OverdueAfter = 0 },
	} {
		p := valid
		mutate(&p)
		_, err := NewUploadReconciler(db, repo, blobs, p, nil)
		require.Error(t, err)
	}
}
