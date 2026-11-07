//go:build integration

package integration

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

func TestProductionHTTPBodyBudgets(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		for _, mode := range []string{"parsing_hard", "idle", "data_hard", "slow_valid"} {
			t.Run(fmt.Sprintf("h2=%v/%s", h2, mode), func(t *testing.T) {
				h := newUploadHarness(t, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
					p.MaxUploadBytes = 1024
					p.MinBytesPerSecond = 64 << 20
					p.AdmissionTimeout = time.Second
					p.ResolutionTimeout = time.Second
					p.PublishMargin = 100 * time.Millisecond
					p.FinalizeMargin = time.Second
					p.SafetyMargin = 100 * time.Millisecond
					p.AllowedPauses = time.Second
					p.IdleTimeout = 150 * time.Millisecond
					if mode == "parsing_hard" || mode == "data_hard" {
						p.AllowedPauses = 0
						p.IdleTimeout = time.Second
					}
					return upload.NewPipeline(j, j, s, p)
				}, h2)
				u, token := h.userToken(t, 1<<20)
				reader, writer := io.Pipe()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				done := make(chan struct{})
				go func() {
					defer close(done)
					defer writer.Close()
					if mode == "parsing_hard" {
						_, _ = io.WriteString(writer, "--deadline\r\nContent-Dis")
						<-ctx.Done()
						return
					}
					_, err := io.WriteString(writer, "--deadline\r\nContent-Disposition: form-data; name=\"file\"; filename=\"timeout.txt\"\r\n\r\n")
					if err != nil {
						return
					}
					if mode == "slow_valid" {
						for range 8 {
							if _, err = io.WriteString(writer, "bytes"); err != nil {
								return
							}
							select {
							case <-time.After(20 * time.Millisecond):
							case <-ctx.Done():
								return
							}
						}
						_, _ = io.WriteString(writer, "\r\n--deadline--\r\n")
						return
					}
					_, _ = io.WriteString(writer, "first")
					<-ctx.Done()
				}()
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.server.URL+"/api/v1/files", reader)
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", "multipart/form-data; boundary=deadline")
				response, requestErr := h.server.Client().Do(req)
				if mode == "slow_valid" {
					require.NoError(t, requestErr)
					data, err := io.ReadAll(response.Body)
					response.Body.Close()
					require.NoError(t, err)
					require.Equal(t, 201, response.StatusCode, string(data))
				} else {
					if response != nil {
						require.NotEqual(t, 201, response.StatusCode)
						response.Body.Close()
					}
					require.NoError(t, ctx.Err(), "server budget must interrupt Read before the client timeout")
				}
				cancel()
				reader.Close()
				writer.Close()
				<-done
				var pending, committed, aborted int
				require.Eventually(t, func() bool {
					err := h.db.QueryRow(`SELECT count(*)FILTER(WHERE state='pending'),count(*)FILTER(WHERE state='committed'),count(*)FILTER(WHERE state='aborted') FROM upload_operations WHERE owner_id=$1`, u.ID).Scan(&pending, &committed, &aborted)
					return err == nil && pending == 0
				}, 3*time.Second, 10*time.Millisecond)
				switch mode {
				case "parsing_hard":
					require.Zero(t, committed+aborted)
				case "slow_valid":
					require.Equal(t, 1, committed)
				default:
					require.Equal(t, 1, aborted)
					require.Zero(t, committed)
				}
			})
		}
	}
}

func TestProductionOversizeAndReaderError(t *testing.T) {
	h := newUploadHarness(t, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
		p.MaxUploadBytes = 5
		return upload.NewPipeline(j, j, s, p)
	}, false)
	u, token := h.userToken(t, 1<<20)
	buf, ct := multipartUpload(t, "large.txt", []byte("123456"), 0)
	r := h.call(t, http.MethodPost, "/api/v1/files", token, buf, ct)
	require.Equal(t, 413, r.Status, string(r.Body))
	require.Equal(t, "payload_too_large", errorCode(t, r.Body))
	journal := files.NewUploadOperations(h.db)
	p := integrationUploadPolicy()
	pipeline, err := upload.NewPipeline(journal, journal, h.store, p)
	require.NoError(t, err)
	_, err = pipeline.Upload(t.Context(), files.UploadInput{OwnerID: u.ID, Name: "broken", Reader: io.MultiReader(strings.NewReader("partial"), io.LimitReader(brokenUploadReader{}, 1))})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	var n int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM files WHERE owner_id=$1`, u.ID).Scan(&n))
	require.Zero(t, n)
}

func TestProductionTruncatedMultipartIsClientError(t *testing.T) {
	h := newUploadHarness(t, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
		return upload.NewPipeline(j, j, s, p)
	}, false)
	u, token := h.userToken(t, 1<<20)
	body := []byte("--broken\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.txt\"\r\n\r\nincomplete")
	r := h.call(t, http.MethodPost, "/api/v1/files", token, strings.NewReader(string(body)), "multipart/form-data; boundary=broken")
	require.Equal(t, http.StatusBadRequest, r.Status, string(r.Body))
	require.Equal(t, "validation_error", errorCode(t, r.Body))
	var count int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM files WHERE owner_id=$1`, u.ID).Scan(&count))
	require.Zero(t, count)
}

type brokenUploadReader struct{}

func (brokenUploadReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

type slowPublishStorage struct{ upload.PipelineStorage }

func (s slowPublishStorage) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	n, err := s.PipelineStorage.PutUpload(ctx, id, r)
	if err != nil {
		return n, err
	}
	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return n, nil
	case <-ctx.Done():
		return n, ctx.Err()
	}
}

func TestProductionPublishMarginAfterMultipartEOF(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("http2=%v", h2), func(t *testing.T) {
			h := newUploadHarness(t, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
				p.MaxUploadBytes = 1024
				p.MinBytesPerSecond = 64 << 20
				p.AllowedPauses = 0
				p.IdleTimeout = time.Second
				p.PublishMargin = 500 * time.Millisecond
				p.FinalizeMargin = time.Second
				p.SafetyMargin = 100 * time.Millisecond
				return upload.NewPipeline(j, j, slowPublishStorage{s}, p)
			}, h2)
			_, token := h.userToken(t, 1<<20)
			buf, ct := multipartUpload(t, "published", []byte("payload"), 16<<10)
			r := h.call(t, http.MethodPost, "/api/v1/files", token, buf, ct)
			require.Equal(t, 201, r.Status, string(r.Body))
		})
	}
}
