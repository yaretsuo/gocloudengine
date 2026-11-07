//go:build integration

package integration

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

// Hold a real T2 after INSERT and before COMMIT. Janitor sees old trash under
// MVCC but must skip its busy owner, never touching the newly published blob.
func TestB7JanitorDuringUploadFinalization(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	s := newRecoveryFixture(t)
	b6Trash(t, s, 1)
	op := s.intent(t, time.Hour)
	s.put(t, op)
	inserted, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	done := make(chan error, 1)
	go func() {
		done <- s.repo.WithTx(ctx, s.owner, op.ID, func(tx *files.UploadOperationTx) error {
			if _, err := tx.Finalize(operationContent()); err != nil {
				return err
			}
			close(inserted)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-inserted:
	case <-ctx.Done():
		t.Fatal("T2 barrier timed out")
	}
	janitor := b6Janitor(s, s.blobs)
	stats, err := janitor.RunOnce(ctx)
	require.Error(t, err) // Owner lock uses NOWAIT, no wall-clock ordering guess.
	require.EqualValues(t, 1, stats.VictimFailures)
	require.Zero(t, stats.Files)
	_, err = s.blobs.Stat(ctx, op.StorageKey)
	require.NoError(t, err)
	once.Do(func() { close(release) })
	select {
	case err = <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("T2 commit timed out")
	}
	stats, err = janitor.RunOnce(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, stats.Files)
	var state string
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT state FROM upload_operations WHERE id=$1`, op.ID).Scan(&state))
	require.Equal(t, "committed", state)
	var count int
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT count(*) FROM files WHERE upload_operation_id=$1`, op.ID).Scan(&count))
	require.Equal(t, 1, count)
	_, err = s.blobs.Stat(ctx, op.StorageKey)
	require.NoError(t, err)
}
