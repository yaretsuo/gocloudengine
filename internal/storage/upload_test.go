package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func uploadLocal(t *testing.T) (*Local, string, UploadIdentity) {
	t.Helper()
	root := t.TempDir()
	l, err := NewLocal(root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, l.Close()) })
	return l, root, UploadIdentity{OperationID: uuid.New(), Key: NewKey()}
}

type failingUploadReader struct{}

func (failingUploadReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestUploadPartialWriteDoesNotPublish(t *testing.T) {
	l, _, id := uploadLocal(t)
	_, err := l.PutUpload(t.Context(), id, io.MultiReader(strings.NewReader("partial"), failingUploadReader{}))
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	_, err = l.Stat(t.Context(), id.Key)
	require.ErrorIs(t, err, ErrNotFound)
	dir, err := uploadTempDirectory(id)
	require.NoError(t, err)
	requireUploadDirsGone(t, l, dir)
}

func TestPublicationDoesNotOverwriteConcurrentObjects(t *testing.T) {
	for _, journaled := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "journaled"}[journaled], func(t *testing.T) {
			l, root, id := uploadLocal(t)
			other, err := NewLocal(root)
			require.NoError(t, err)
			defer other.Close()
			type result struct {
				payload string
				err     error
			}
			results := make(chan result, 2)
			start := make(chan struct{})
			for i, store := range []*Local{l, other} {
				go func() {
					payload := strings.Repeat(fmtByte(i), 8192)
					<-start
					var err error
					if journaled {
						_, err = store.PutUpload(context.Background(), UploadIdentity{OperationID: uuid.New(), Key: id.Key}, strings.NewReader(payload))
					} else {
						_, err = store.Put(context.Background(), id.Key, strings.NewReader(payload))
					}
					results <- result{payload, err}
				}()
			}
			close(start)
			var winner string
			failures := 0
			for range 2 {
				r := <-results
				if r.err == nil {
					require.Empty(t, winner)
					winner = r.payload
				} else {
					require.ErrorIs(t, r.err, ErrAlreadyExists)
					failures++
				}
			}
			require.Equal(t, 1, failures)
			body, _, err := l.Open(t.Context(), id.Key)
			require.NoError(t, err)
			defer body.Close()
			got, err := io.ReadAll(body)
			require.NoError(t, err)
			require.Equal(t, winner, string(got))
			_, err = l.PutUpload(t.Context(), id, strings.NewReader("replacement"))
			require.ErrorIs(t, err, ErrAlreadyExists)
		})
	}
}

func fmtByte(i int) string {
	if i == 0 {
		return "a"
	}
	return "b"
}

func TestUploadCleanupIsScopedAndPreservesUnknownTemp(t *testing.T) {
	l, _, id := uploadLocal(t)
	tmp, err := l.uploadTemp(id)
	require.NoError(t, err)
	require.NoError(t, l.root.MkdirAll(filepath.Dir(tmp), 0o750))
	require.NoError(t, l.root.WriteFile(tmp, []byte("partial"), 0o600))
	otherID := UploadIdentity{OperationID: uuid.New(), Key: id.Key}
	other, err := l.uploadTemp(otherID)
	require.NoError(t, err)
	require.NoError(t, l.root.MkdirAll(filepath.Dir(other), 0o750))
	require.NoError(t, l.root.WriteFile(other, []byte("other writer"), 0o600))
	unknown := filepath.Join(filepath.Dir(tmp), "unrecognized-temp")
	legacy := filepath.Join(tempDir, uuid.NewString())
	for _, name := range []string{unknown, legacy} {
		require.NoError(t, l.root.WriteFile(name, []byte("keep"), 0o600))
	}
	_, err = l.PutUpload(t.Context(), id, strings.NewReader("final"))
	require.NoError(t, err)
	old := time.Now().Add(-72 * time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(l.root.Name(), tmp), old, old))
	// The age API cannot descend into the managed upload namespace.
	n, err := l.CleanupTemp(t.Context(), time.Now().Add(-24*time.Hour))
	require.NoError(t, err)
	require.Zero(t, n)
	for range 2 {
		require.NoError(t, l.DeleteUpload(t.Context(), id))
	}
	_, err = l.root.Stat(tmp)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = l.Stat(t.Context(), id.Key)
	require.ErrorIs(t, err, ErrNotFound)
	for _, name := range []string{other, unknown, legacy} {
		_, err = l.root.Stat(name)
		require.NoError(t, err)
	}
	// A late publish can reappear after a successful missing pass. Only an
	// explicit subsequent cleanup removes it; there is no scheduler here.
	_, err = l.PutUpload(t.Context(), id, strings.NewReader("late writer"))
	require.NoError(t, err)
	require.NoError(t, l.DeleteUpload(t.Context(), id))
	_, err = l.Stat(t.Context(), id.Key)
	require.ErrorIs(t, err, ErrNotFound)
}

// The child exits without defers before/after the actual publication primitive.
// Hard-link publication replaces rename; after it, BOTH names may survive.
func TestUploadCrashChild(t *testing.T) {
	phase := os.Getenv("GCE_UPLOAD_CRASH_PHASE")
	if phase == "" {
		return
	}
	l, err := NewLocal(os.Getenv("GCE_UPLOAD_CRASH_ROOT"))
	require.NoError(t, err)
	op, err := uuid.Parse(os.Getenv("GCE_UPLOAD_CRASH_ID"))
	require.NoError(t, err)
	id := UploadIdentity{OperationID: op, Key: os.Getenv("GCE_UPLOAD_CRASH_KEY")}
	tmp, err := l.uploadTemp(id)
	require.NoError(t, err)
	f, err := l.openTemp(t.Context(), tmp)
	require.NoError(t, err)
	_, err = f.Write([]byte("crash payload"))
	require.NoError(t, err)
	require.NoError(t, f.Sync())
	require.NoError(t, f.Close())
	if phase == "after" {
		require.NoError(t, l.publish(tmp, id.Key))
	}
	os.Exit(23)
}

func requireUploadDirsGone(t *testing.T, l *Local, dir string) {
	t.Helper()
	for _, name := range []string{dir, filepath.Dir(dir)} {
		_, err := l.root.Stat(name)
		require.ErrorIs(t, err, os.ErrNotExist, name)
	}
	info, err := l.root.Stat(filepath.Join(tempDir, "uploads"))
	require.NoError(t, err)
	require.True(t, info.IsDir(), "shared staging namespace must remain")
}

func TestPutUploadReclaimsEmptyStagingDirectories(t *testing.T) {
	l, _, id := uploadLocal(t)
	dir, err := uploadTempDirectory(id)
	require.NoError(t, err)
	n, err := l.PutUpload(t.Context(), id, strings.NewReader("keep final"))
	require.NoError(t, err)
	require.Equal(t, int64(len("keep final")), n)
	requireUploadDirsGone(t, l, dir)
	// Directory-only cleanup may be repeated for committed operations. It
	// must neither authorize nor attempt deletion of their final content.
	for range 2 {
		require.NoError(t, l.removeEmptyUploadDirs(dir))
	}
	_, err = l.PutUpload(t.Context(), id, strings.NewReader("collision"))
	require.ErrorIs(t, err, ErrAlreadyExists)
	requireUploadDirsGone(t, l, dir)
	body, _, err := l.Open(t.Context(), id.Key)
	require.NoError(t, err)
	defer body.Close()
	data, err := io.ReadAll(body)
	require.NoError(t, err)
	require.Equal(t, "keep final", string(data))
}

type stagingPauseReader struct {
	io.Reader
	once            sync.Once
	entered, resume chan struct{}
}

func (r *stagingPauseReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.entered); <-r.resume })
	return r.Reader.Read(p)
}

func TestPutUploadCleanupPreservesConcurrentAttempts(t *testing.T) {
	for _, siblingKey := range []bool{false, true} {
		name := "same key"
		if siblingKey {
			name = "sibling key of same operation"
		}
		t.Run(name, func(t *testing.T) {
			l, _, id := uploadLocal(t)
			activeID := id
			if siblingKey {
				activeID.Key = NewKey()
			}
			r := &stagingPauseReader{Reader: strings.NewReader("active data"), entered: make(chan struct{}), resume: make(chan struct{})}
			done := make(chan error, 1)
			go func() { _, err := l.PutUpload(context.Background(), activeID, r); done <- err }()
			var resume sync.Once
			waited := false
			defer func() {
				resume.Do(func() { close(r.resume) })
				if !waited {
					<-done
				}
			}()
			select {
			case <-r.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("upload did not create its temp file")
			}
			activeDir, err := uploadTempDirectory(activeID)
			require.NoError(t, err)
			entries, err := os.ReadDir(filepath.Join(l.root.Name(), activeDir))
			require.NoError(t, err)
			require.Len(t, entries, 1)
			activeFile := filepath.Join(activeDir, entries[0].Name())
			_, err = l.PutUpload(t.Context(), id, strings.NewReader("winner"))
			require.NoError(t, err)
			_, err = l.root.Stat(activeFile)
			require.NoError(t, err, "successful attempt cleanup must preserve active temp")
			_, err = l.PutUpload(t.Context(), id, io.MultiReader(strings.NewReader("partial"), failingUploadReader{}))
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			_, err = l.root.Stat(activeFile)
			require.NoError(t, err, "failed attempt cleanup must preserve active temp")
			// No attempt except the paused writer may remain in its directory.
			remaining, err := os.ReadDir(filepath.Join(l.root.Name(), activeDir))
			require.NoError(t, err)
			require.Len(t, remaining, 1)
			require.Equal(t, entries[0].Name(), remaining[0].Name())
			resume.Do(func() { close(r.resume) })
			err = <-done
			waited = true
			if siblingKey {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrAlreadyExists)
			}
			requireUploadDirsGone(t, l, activeDir)
		})
	}
}

func TestEmptyStagingCleanupErrorsCanBeRetried(t *testing.T) {
	l, root, id := uploadLocal(t)
	dir, err := uploadTempDirectory(id)
	require.NoError(t, err)
	require.NoError(t, l.root.MkdirAll(dir, 0o750))
	closed, err := NewLocal(root)
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	require.Error(t, closed.removeEmptyUploadDirs(dir))
	_, err = l.root.Stat(dir)
	require.NoError(t, err, "failed cleanup must leave the directory for a retry")
	require.NoError(t, l.removeEmptyUploadDirs(dir))
	require.NoError(t, l.removeEmptyUploadDirs(dir))
	requireUploadDirsGone(t, l, dir)
}

func TestOpenTempRecreatesDirectoryRemovedByConcurrentCleanup(t *testing.T) {
	l, _, id := uploadLocal(t)
	tmp, err := l.uploadTemp(id)
	require.NoError(t, err)
	dir := filepath.Dir(tmp)
	require.NoError(t, l.root.MkdirAll(dir, 0o750))
	require.NoError(t, l.removeEmptyUploadDirs(dir))
	f, err := l.openTemp(t.Context(), tmp)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	_, err = l.root.Stat(tmp)
	require.NoError(t, err)
	require.NoError(t, l.root.Remove(tmp))
	require.NoError(t, l.removeEmptyUploadDirs(dir))
	requireUploadDirsGone(t, l, dir)
}

func TestUploadProcessCrashAroundPublication(t *testing.T) {
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			l, root, id := uploadLocal(t)
			cmd := exec.Command(os.Args[0], "-test.run=^TestUploadCrashChild$")
			cmd.Env = append(os.Environ(), "GCE_UPLOAD_CRASH_PHASE="+phase, "GCE_UPLOAD_CRASH_ROOT="+root, "GCE_UPLOAD_CRASH_ID="+id.OperationID.String(), "GCE_UPLOAD_CRASH_KEY="+id.Key)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, string(output))
			require.Equal(t, 23, exit.ExitCode(), string(output))
			dir, err := uploadTempDirectory(id)
			require.NoError(t, err)
			entries, err := os.ReadDir(filepath.Join(root, "objects", dir))
			require.NoError(t, err)
			require.Len(t, entries, 1)
			_, err = l.Stat(t.Context(), id.Key)
			if phase == "before" {
				require.ErrorIs(t, err, ErrNotFound)
			} else {
				require.NoError(t, err)
				body, _, err := l.Open(t.Context(), id.Key)
				require.NoError(t, err)
				data, err := io.ReadAll(body)
				require.NoError(t, err)
				require.NoError(t, body.Close())
				require.True(t, bytes.Equal([]byte("crash payload"), data))
			}
			for range 2 {
				require.NoError(t, l.DeleteUpload(t.Context(), id))
			}
			_, err = l.Stat(t.Context(), id.Key)
			require.True(t, errors.Is(err, ErrNotFound))
		})
	}
}

func TestCommittedStageCleanupRequiresPurgedObjectAndPreservesUnknownEntries(t *testing.T) {
	l, _, id := uploadLocal(t)
	_, err := l.PutUpload(t.Context(), id, strings.NewReader("committed"))
	require.NoError(t, err)
	tmp, err := l.uploadTemp(id)
	require.NoError(t, err)
	require.NoError(t, l.root.MkdirAll(filepath.Dir(tmp), 0o750))
	require.NoError(t, l.root.WriteFile(tmp, []byte("residual"), 0o600))
	unknown := filepath.Join(filepath.Dir(tmp), "unrecognized")
	require.NoError(t, l.root.WriteFile(unknown, []byte("keep"), 0o600))
	require.ErrorIs(t, l.DeleteCommittedUploadStage(t.Context(), id), ErrStageIntegrity)
	_, err = l.Stat(t.Context(), id.Key)
	require.NoError(t, err)
	_, err = l.root.Stat(tmp)
	require.NoError(t, err)
	require.NoError(t, l.Delete(t.Context(), id.Key))
	require.NoError(t, l.DeleteCommittedUploadStage(t.Context(), id))
	_, err = l.root.Stat(tmp)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = l.root.Stat(unknown)
	require.NoError(t, err)
	require.ErrorIs(t, l.VerifyAccountUploadCleanup(t.Context(), id), ErrStageIntegrity)
	require.NoError(t, l.root.Remove(unknown))
	require.NoError(t, l.DeleteCommittedUploadStage(t.Context(), id))
	require.NoError(t, l.VerifyAccountUploadCleanup(t.Context(), id))
}
