//go:build integration

package integration

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

type postPublishGate struct {
	upload.PipelineStorage
	ready, observed chan struct{}
	release         <-chan struct{}
	key             *atomic.Value
}

func (s postPublishGate) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	n, err := s.PipelineStorage.PutUpload(ctx, id, r)
	if err != nil {
		return n, err
	}
	s.key.Store(id.Key)
	close(s.ready)
	select {
	case <-ctx.Done():
		close(s.observed)
		return n, ctx.Err()
	case <-s.release:
		return n, io.ErrUnexpectedEOF
	}
}

func TestProductionRequestCancellationPreservesBytes(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		for _, phase := range []string{"after_put", "after_commit"} {
			t.Run(fmt.Sprintf("h2=%v/%s", h2, phase), func(t *testing.T) {
				ready, observed, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
				defer close(release)
				var key atomic.Value
				h := newUploadHarness(t, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
					if phase == "after_put" {
						return upload.NewPipeline(j, j, postPublishGate{PipelineStorage: s, ready: ready, observed: observed, release: release, key: &key}, p)
					}
					e := &completionExecutor{UploadExecutor: j, t2: func(ctx context.Context, run func() error) error {
						if err := run(); err != nil {
							return err
						}
						close(ready)
						select {
						case <-ctx.Done():
							close(observed)
							return ctx.Err()
						case <-release:
							return io.ErrUnexpectedEOF
						}
					}}
					return upload.NewPipeline(j, e, &captureUploadStore{uploadGuardStorage: &uploadGuardStorage{Local: s}, key: &key}, p)
				}, h2)
				u, token := h.userToken(t, 1<<20)
				buf, ct := multipartUpload(t, "cancel", []byte("payload"), 0)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.server.URL+"/api/v1/files", buf)
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", ct)
				done := make(chan error, 1)
				go func() {
					r, e := h.server.Client().Do(req)
					if r != nil {
						r.Body.Close()
					}
					done <- e
				}()
				select {
				case <-ready:
				case <-time.After(5 * time.Second):
					t.Fatal("phase barrier not reached")
				}
				cancel()
				require.Error(t, <-done)
				select {
				case <-observed:
				case <-time.After(3 * time.Second):
					t.Fatal("server did not observe request cancellation")
				}
				want := "committed"
				count := 1
				if phase == "after_put" {
					want = "aborted"
					count = 0
				}
				require.Eventually(t, func() bool {
					var state string
					return h.db.QueryRow(`SELECT state FROM upload_operations WHERE owner_id=$1`, u.ID).Scan(&state) == nil && state == want
				}, 3*time.Second, 10*time.Millisecond)
				var n int
				require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM files WHERE owner_id=$1`, u.ID).Scan(&n))
				require.Equal(t, count, n)
				body, _, err := h.store.Open(t.Context(), key.Load().(string))
				require.NoError(t, err)
				data, err := io.ReadAll(body)
				body.Close()
				require.NoError(t, err)
				require.Equal(t, "payload", string(data))
			})
		}
	}
}
