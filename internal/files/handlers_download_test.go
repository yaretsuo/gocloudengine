package files

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type trackedDownload struct {
	*bytes.Reader
	closed bool
	reads  int
}

func (r *trackedDownload) Read(p []byte) (int, error) {
	if r.closed {
		panic("download read after Close")
	}
	r.reads++
	return r.Reader.Read(p)
}
func (r *trackedDownload) Seek(offset int64, whence int) (int64, error) {
	if r.closed {
		panic("download seek after Close")
	}
	return r.Reader.Seek(offset, whence)
}
func (r *trackedDownload) Close() error {
	if r.closed {
		panic("download closed twice")
	}
	r.closed = true
	return nil
}

type downloadStorage struct {
	storage.Storage
	reader   *trackedDownload
	acquired context.Context
}

func (s *downloadStorage) Open(ctx context.Context, _ string) (io.ReadSeekCloser, int64, error) {
	s.acquired = ctx
	return s.reader, s.reader.Size(), nil
}

func TestDownloadHandlerOwnsReaderThroughHEADAndRange(t *testing.T) {
	for _, tc := range []struct {
		method, byteRange, want string
		status                  int
	}{
		{"GET", "", "payload", 200}, {"HEAD", "", "", 200}, {"GET", "bytes=2-4", "ylo", 206}, {"GET", "bytes=99-100", "", 416},
	} {
		t.Run(tc.method+tc.byteRange, func(t *testing.T) {
			svc, repo, _ := newTestService(t, 1024, 1024)
			id := uuid.New()
			repo.files[id] = File{ID: id, OwnerID: testOwner(), Name: "file.txt", MIME: "text/plain", Size: 7, StorageKey: storage.NewKey()}
			reader := &trackedDownload{Reader: bytes.NewReader([]byte("payload"))}
			backend := &downloadStorage{reader: reader}
			svc.storage = backend
			handler := NewHandler(svc, 1024)
			router := chi.NewRouter()
			router.MethodFunc(tc.method, "/files/{id}/content", handler.Download)
			req := httptest.NewRequest(tc.method, "/files/"+id.String()+"/content", nil)
			req = req.WithContext(httpx.WithUserID(req.Context(), testOwner()))
			if tc.byteRange != "" {
				req.Header.Set("Range", tc.byteRange)
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			require.Equal(t, tc.status, response.Code)
			require.True(t, reader.closed, "caller must close even HEAD/416")
			require.ErrorIs(t, backend.acquired.Err(), context.Canceled, "metadata context ends before returning")
			if tc.status != http.StatusRequestedRangeNotSatisfiable {
				require.Equal(t, tc.want, response.Body.String())
			}
			if tc.method == http.MethodHead {
				require.Zero(t, reader.reads, "HEAD must not consume body")
			}
		})
	}
}

func TestPersonalKeyGlobalDownloadLimit(t *testing.T) {
	h := NewHandler(nil, 0)
	var releases []func()
	for range 32 {
		release, ok := h.acquireKeyDownload(uuid.New())
		require.True(t, ok)
		releases = append(releases, release)
	}
	_, ok := h.acquireKeyDownload(uuid.New())
	require.False(t, ok)
	for _, release := range releases {
		release()
	}
	require.Empty(t, h.keyDownloads.owners)
	require.Zero(t, h.keyDownloads.active)
}
