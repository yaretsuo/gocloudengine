package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/stretchr/testify/require"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDurabilityFileSyncAndShardCreationFailures(t *testing.T) {
	for _, phase := range []string{"file_sync", "mkdir"} {
		t.Run(phase, func(t *testing.T) {
			l, _, id := uploadLocal(t)
			fault := errors.New("injected " + phase)
			l.faults = &localFaults{}
			if phase == "file_sync" {
				l.faults.fileSync = func(f *os.File) error {
					info, err := f.Stat()
					require.NoError(t, err)
					require.Equal(t, os.FileMode(0640), info.Mode().Perm())
					return fault
				}
			} else {
				l.faults.mkdir = func(string) error { return fault }
			}
			_, err := l.PutUpload(t.Context(), id, strings.NewReader("bytes"))
			require.ErrorIs(t, err, fault)
			_, err = l.Stat(t.Context(), id.Key)
			require.ErrorIs(t, err, ErrNotFound)
		})
	}
}
func TestPublishedSyncFailuresKeepBlobAndNeverOverwrite(t *testing.T) {
	for _, level := range []int{0, 1, 2} {
		t.Run(string(rune('0'+level)), func(t *testing.T) {
			l, root, id := uploadLocal(t)
			target := filepath.Dir(filepath.FromSlash(id.Key))
			for range level {
				target = filepath.Dir(target)
			}
			fired := false
			l.faults = &localFaults{dirSync: func(path string) error {
				if path == target {
					fired = true
					_, err := l.root.Stat(filepath.FromSlash(id.Key))
					require.NoError(t, err)
					return errors.New("injected directory fsync")
				}
				return nil
			}}
			_, err := l.PutUpload(t.Context(), id, strings.NewReader("original"))
			require.True(t, fired)
			require.ErrorIs(t, err, ErrPublicationUncertain)
			// Closing/reopening proves restart visibility, NOT power-loss persistence.
			other, err := NewLocal(root)
			require.NoError(t, err)
			defer other.Close()
			r, _, err := other.Open(t.Context(), id.Key)
			require.NoError(t, err)
			data, err := io.ReadAll(r)
			r.Close()
			require.NoError(t, err)
			require.Equal(t, "original", string(data))
			_, err = other.PutUpload(t.Context(), id, strings.NewReader("replacement"))
			require.ErrorIs(t, err, ErrAlreadyExists)
		})
	}
}
func TestSuccessfulPublicationSyncsNarrowParentChain(t *testing.T) {
	l, _, id := uploadLocal(t)
	var calls []string
	l.faults = &localFaults{dirSync: func(name string) error { calls = append(calls, name); return nil }}
	_, err := l.PutUpload(t.Context(), id, bytes.NewReader([]byte("blob")))
	require.NoError(t, err)
	shard := filepath.Dir(filepath.FromSlash(id.Key))
	require.GreaterOrEqual(t, len(calls), 3)
	require.Equal(t, []string{shard, filepath.Dir(shard), "."}, calls[:3])
}
func TestDurableDeleteFailureCanBeRetried(t *testing.T) {
	l, _, id := uploadLocal(t)
	_, err := l.PutUpload(t.Context(), id, strings.NewReader("blob"))
	require.NoError(t, err)
	fault := errors.New("sync deletion failed")
	l.faults = &localFaults{dirSync: func(string) error { return fault }}
	require.ErrorIs(t, l.Delete(t.Context(), id.Key), fault)
	// Missing in the namespace is not sufficient until the retry sync succeeds.
	l.faults = nil
	require.NoError(t, l.Delete(t.Context(), id.Key))
	require.NoError(t, l.Delete(t.Context(), id.Key))
}

func TestActiveOldStagingSurvivesAgeCleanup(t *testing.T) {
	l, _, id := uploadLocal(t)
	reader := &stagingPauseReader{Reader: strings.NewReader("active"), entered: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	go func() { _, err := l.PutUpload(t.Context(), id, reader); done <- err }()
	<-reader.entered
	dir, err := uploadTempDirectory(id)
	require.NoError(t, err)
	entries, err := os.ReadDir(filepath.Join(l.root.Name(), dir))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	path := filepath.Join(l.root.Name(), dir, entries[0].Name())
	old := time.Now().Add(-72 * time.Hour)
	require.NoError(t, os.Chtimes(path, old, old))
	n, err := l.CleanupTemp(t.Context(), time.Now().Add(-24*time.Hour))
	require.NoError(t, err)
	require.Zero(t, n)
	_, err = os.Stat(path)
	require.NoError(t, err)
	close(reader.resume)
	require.NoError(t, <-done)
	_, err = l.Stat(t.Context(), id.Key)
	require.NoError(t, err)
}

func TestUploadCleanupRejectsSymlinkedIdentityDirectory(t *testing.T) {
	l, _, id := uploadLocal(t)
	other := NewKey()
	_, err := l.Put(t.Context(), other, strings.NewReader("foreign committed bytes"))
	require.NoError(t, err)
	dir, err := uploadTempDirectory(id)
	require.NoError(t, err)
	require.NoError(t, l.root.MkdirAll(filepath.Dir(dir), 0750))
	relative, err := filepath.Rel(filepath.Dir(dir), filepath.Dir(filepath.FromSlash(other)))
	require.NoError(t, err)
	require.NoError(t, l.root.Symlink(relative, dir))
	require.Error(t, l.DeleteUpload(t.Context(), id))
	_, err = l.Stat(t.Context(), other)
	require.NoError(t, err, "cleanup must never follow an identity-directory symlink into another shard")
}

func TestWalkStreamsLargeSingleShardAndCancels(t *testing.T) {
	l, _, _ := uploadLocal(t)
	require.NoError(t, l.root.MkdirAll("aa/bb", 0750))
	require.NoError(t, l.root.WriteFile(".tmp/source", []byte("x"), 0600))
	for n := 0; n < 5000; n++ {
		key := fmt.Sprintf("aa/bb/00000000-0000-0000-0000-%012x", n)
		require.NoError(t, l.root.Link(".tmp/source", key))
	}
	count := 0
	require.NoError(t, l.Walk(t.Context(), func(key string, size int64) error {
		count++
		require.NoError(t, ValidateKey(key))
		require.EqualValues(t, 1, size)
		return nil
	}))
	require.Equal(t, 5000, count)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	count = 0
	err := l.Walk(ctx, func(string, int64) error {
		count++
		if count == 17 {
			cancel()
		}
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 17, count)
}

func TestReadOnlyOpenDoesNotInitializeOrMutateStorage(t *testing.T) {
	empty := t.TempDir()
	_, err := OpenLocalReadOnly(empty)
	require.Error(t, err)
	_, err = os.Stat(filepath.Join(empty, "objects"))
	require.ErrorIs(t, err, os.ErrNotExist)
	l, root, id := uploadLocal(t)
	_, err = l.Put(t.Context(), id.Key, strings.NewReader("keep"))
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(root, "objects", tempDir)))
	ro, err := OpenLocalReadOnly(root)
	require.NoError(t, err)
	defer ro.Close()
	_, err = ro.Stat(t.Context(), id.Key)
	require.NoError(t, err)
	_, err = ro.Put(t.Context(), NewKey(), strings.NewReader("fail"))
	require.ErrorIs(t, err, ErrReadOnly)
	_, err = ro.PutUpload(t.Context(), id, strings.NewReader("fail"))
	require.ErrorIs(t, err, ErrReadOnly)
	require.ErrorIs(t, ro.Delete(t.Context(), id.Key), ErrReadOnly)
	require.ErrorIs(t, ro.DeleteUpload(t.Context(), id), ErrReadOnly)
	_, err = os.Stat(filepath.Join(root, "objects", tempDir))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = l.Stat(t.Context(), id.Key)
	require.NoError(t, err)
	dir, err := uploadTempDirectory(id)
	require.NoError(t, err)
	require.NoError(t, l.root.MkdirAll(dir, 0750))
	_, err = ro.PutUpload(t.Context(), id, strings.NewReader("fail"))
	require.ErrorIs(t, err, ErrReadOnly)
	_, err = l.root.Stat(dir)
	require.NoError(t, err, "read-only rejected PutUpload must not run deferred directory cleanup")
}
