package storage_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/storage"
)

func newLocal(t *testing.T) (*storage.Local, string) {
	t.Helper()
	dir := t.TempDir()
	l, err := storage.NewLocal(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l, dir
}

func TestLocalRoundTrip(t *testing.T) {
	ctx := context.Background()
	l, root := newLocal(t)

	key := storage.NewKey()
	payload := bytes.Repeat([]byte("cloud"), 1024)

	n, err := l.Put(ctx, key, bytes.NewReader(payload))
	require.NoError(t, err)
	require.Equal(t, int64(len(payload)), n)

	onDisk := filepath.Join(root, "objects", filepath.FromSlash(key))
	info, err := os.Stat(onDisk)
	require.NoError(t, err)
	require.Equal(t, int64(len(payload)), info.Size())
	require.Equal(t, os.FileMode(0o640), info.Mode().Perm())

	obj, err := l.Stat(ctx, key)
	require.NoError(t, err)
	require.Equal(t, key, obj.Key)
	require.Equal(t, int64(len(payload)), obj.Size)
	require.False(t, obj.ModTime.IsZero())

	rc, size, err := l.Open(ctx, key)
	require.NoError(t, err)
	require.Equal(t, int64(len(payload)), size)
	got, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())
	require.Equal(t, payload, got)

	var walked []string
	require.NoError(t, l.Walk(ctx, func(k string, size int64) error {
		walked = append(walked, k)
		require.Equal(t, int64(len(payload)), size)
		return nil
	}))
	require.Equal(t, []string{key}, walked)

	require.NoError(t, l.Delete(ctx, key))
	_, _, err = l.Open(ctx, key)
	require.ErrorIs(t, err, storage.ErrNotFound)
	_, err = l.Stat(ctx, key)
	require.ErrorIs(t, err, storage.ErrNotFound)

	// Deleting twice is idempotent.
	require.NoError(t, l.Delete(ctx, key))
	_, err = l.Stat(ctx, "../escape")
	require.ErrorIs(t, err, storage.ErrInvalidKey)
}

func TestLocalPutIsAtomicOnReaderError(t *testing.T) {
	ctx := context.Background()
	l, _ := newLocal(t)

	key := storage.NewKey()
	boom := errors.New("boom")
	n, err := l.Put(ctx, key, io.MultiReader(strings.NewReader("partial"), errReader{boom}))
	require.ErrorIs(t, err, boom)
	require.Equal(t, int64(0), n)

	var count int
	require.NoError(t, l.Walk(ctx, func(string, int64) error { count++; return nil }))
	require.Zero(t, count)
}

func TestLocalPutStopsOnCancelledContext(t *testing.T) {
	l, _ := newLocal(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := l.Put(ctx, storage.NewKey(), strings.NewReader("data"))
	require.ErrorIs(t, err, context.Canceled)

	var count int
	require.NoError(t, l.Walk(context.Background(), func(string, int64) error { count++; return nil }))
	require.Zero(t, count)
}

func TestLocalWalkSkipsTempFiles(t *testing.T) {
	ctx := context.Background()
	l, root := newLocal(t)

	require.NoError(t, os.WriteFile(filepath.Join(root, "objects", ".tmp", "leftover"), []byte("x"), 0o600))

	var count int
	require.NoError(t, l.Walk(ctx, func(string, int64) error { count++; return nil }))
	require.Zero(t, count)
}

func TestLocalCleanupTempPreservesLegacyRegardlessOfAge(t *testing.T) {
	ctx := context.Background()
	l, root := newLocal(t)
	tmp := filepath.Join(root, "objects", ".tmp")

	old := filepath.Join(tmp, "old-upload")
	fresh := filepath.Join(tmp, "fresh-upload")
	require.NoError(t, os.WriteFile(old, []byte("old"), 0o600))
	require.NoError(t, os.WriteFile(fresh, []byte("fresh"), 0o600))

	past := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(old, past, past))

	removed, err := l.CleanupTemp(ctx, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.Zero(t, removed)

	_, err = os.Stat(old)
	require.NoError(t, err)
	_, err = os.Stat(fresh)
	require.NoError(t, err)
}

func TestLocalRejectsTraversalKeys(t *testing.T) {
	ctx := context.Background()
	l, _ := newLocal(t)

	keys := []string{
		"",
		"../etc/passwd",
		"/etc/passwd",
		"ab/cd/../../etc/passwd",
		`ab\cd\file`,
		"ab/cd/not-a-uuid",
		"AB/CD/00000000-0000-0000-0000-000000000000",
		"ab/cd/00000000-0000-0000-0000-000000000000/extra",
		"ab/cd/00000000-0000-0000-0000-00000000000\x00",
	}
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			_, err := l.Put(ctx, key, strings.NewReader("x"))
			require.ErrorIs(t, err, storage.ErrInvalidKey)
			_, _, err = l.Open(ctx, key)
			require.ErrorIs(t, err, storage.ErrInvalidKey)
			require.ErrorIs(t, l.Delete(ctx, key), storage.ErrInvalidKey)
		})
	}
}

func TestLocalHealth(t *testing.T) {
	l, _ := newLocal(t)
	require.NoError(t, l.Health(context.Background()))
}

func TestNewKeyShape(t *testing.T) {
	key := storage.NewKey()
	require.NoError(t, storage.ValidateKey(key))
	parts := strings.Split(key, "/")
	require.Len(t, parts, 3)
	require.Len(t, parts[2], 36)
	require.Equal(t, parts[2][0:2], parts[0])
	require.Equal(t, parts[2][2:4], parts[1])
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// Acquisition deadlines are intentionally independent of reader ownership.
// Download handlers cancel their metadata context before serving HEAD/Range.
func TestOpenReaderOutlivesAcquisitionContext(t *testing.T) {
	l, _ := newLocal(t)
	key := storage.NewKey()
	_, err := l.Put(t.Context(), key, strings.NewReader("0123456789"))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	reader, size, err := l.Open(ctx, key)
	require.NoError(t, err)
	defer func() { _ = reader.Close() }()
	cancel()
	require.EqualValues(t, 10, size)
	_, err = reader.Seek(4, io.SeekStart)
	require.NoError(t, err)
	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Equal(t, "456789", string(data))
	_, _, err = l.Open(ctx, key)
	require.ErrorIs(t, err, context.Canceled)
}
