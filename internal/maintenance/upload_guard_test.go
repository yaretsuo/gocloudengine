package maintenance

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type pausedUploadReader struct {
	io.Reader
	once    sync.Once
	reading chan struct{}
	resume  chan struct{}
}

func (r *pausedUploadReader) Read(p []byte) (int, error) {
	r.once.Do(func() {
		close(r.reading)
		<-r.resume
	})
	return r.Reader.Read(p)
}

func TestJanitorPreservesOldTempOfActiveUpload(t *testing.T) {
	root := t.TempDir()
	blobs, err := storage.NewLocal(root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, blobs.Close()) })
	r := &pausedUploadReader{Reader: strings.NewReader("payload"), reading: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	key := storage.NewKey()
	go func() {
		_, err := blobs.Put(context.Background(), key, r)
		done <- err
	}()
	// Always release the reader before closing storage, including on failure.
	t.Cleanup(func() {
		close(r.resume)
		require.NoError(t, <-done)
	})
	select {
	case <-r.reading:
	case <-time.After(5 * time.Second):
		t.Fatal("upload did not reach the staging write")
	}
	tempRoot := filepath.Join(root, "objects", ".tmp")
	entries, err := os.ReadDir(tempRoot)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	temp := filepath.Join(tempRoot, entries[0].Name())
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(temp, old, old))
	svc, _, _, _ := newTestJanitor(t)
	svc.storage = blobs
	stats, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Zero(t, stats.TempFiles)
	_, err = os.Stat(temp)
	require.NoError(t, err, "janitor must not unlink an active upload based on mtime")
}

func TestFsckPreservesRealOrphanAndReadOnlyScanWorks(t *testing.T) {
	blobs, err := storage.NewLocal(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, blobs.Close()) })
	key := storage.NewKey()
	_, err = blobs.Put(context.Background(), key, strings.NewReader("unresolved upload"))
	require.NoError(t, err)
	inspector := NewInspector(&fsckFakeStore{}, blobs, nil)
	_, err = inspector.Run(context.Background(), FsckOptions{DeleteOrphans: true, Grace: 0})
	require.ErrorIs(t, err, ErrDestructiveFsckDisabled)
	report, err := inspector.Run(context.Background(), FsckOptions{Grace: 0})
	require.NoError(t, err)
	require.Len(t, report.Orphans, 1)
	require.Equal(t, key, report.Orphans[0].Key)
	body, _, err := blobs.Open(context.Background(), key)
	require.NoError(t, err)
	defer body.Close()
	content, err := io.ReadAll(body)
	require.NoError(t, err)
	require.Equal(t, "unresolved upload", string(content))
}
