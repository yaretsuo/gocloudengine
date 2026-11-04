//go:build integration

package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

type zeroUploadBytes struct{}

func (zeroUploadBytes) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// Explicit GOCLOUD_ACCEPTANCE_BYTES=1073741824 with -benchtime=1x exercises
// the default maximum without keeping the payload in memory. TempDir owns all
// bytes, and the test uses only its disposable PostgreSQL schema.
func BenchmarkProductionHTTPUpload(b *testing.B) {
	size := int64(1 << 20)
	if text := os.Getenv("GOCLOUD_ACCEPTANCE_BYTES"); text != "" {
		var err error
		size, err = strconv.ParseInt(text, 10, 64)
		require.NoError(b, err)
	}
	require.Greater(b, size, int64(0))
	require.LessOrEqual(b, size, int64(1<<30))
	s := newRecoveryFixture(b)
	var pipeline *upload.Pipeline
	h := newDBHarness(b, s.db, s.blobs, func(j *files.UploadOperations, blobs *storage.Local, p upload.Policy) (files.UploadWriter, error) {
		p.MaxUploadBytes = size
		var err error
		pipeline, err = upload.NewPipeline(j, j, blobs, p)
		return pipeline, err
	}, false)
	token, _, err := auth.NewTokenIssuer(testJWTSecret, testTokenTTL).Issue(s.owner)
	require.NoError(b, err)
	b.SetBytes(size)
	b.ResetTimer()
	for range b.N {
		ctx, cancel := context.WithTimeout(b.Context(), time.Minute)
		reader, writer := io.Pipe()
		mw := multipart.NewWriter(writer)
		type result struct {
			hash string
			err  error
		}
		sent := make(chan result, 1)
		go func() {
			hash := sha256.New()
			part, err := mw.CreateFormFile("file", "max.bin")
			if err == nil {
				_, err = io.Copy(io.MultiWriter(part, hash), io.LimitReader(zeroUploadBytes{}, size))
			}
			if err == nil {
				err = mw.Close()
			}
			writer.CloseWithError(err)
			sent <- result{hex.EncodeToString(hash.Sum(nil)), err}
		}()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.server.URL+"/api/v1/files", reader)
		require.NoError(b, err)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		r, err := h.server.Client().Do(req)
		if err != nil {
			cancel()
			reader.Close()
			writer.Close()
			<-sent
			require.NoError(b, err)
		}
		data, err := io.ReadAll(r.Body)
		r.Body.Close()
		require.NoError(b, err)
		require.Equal(b, 201, r.StatusCode, string(data))
		written := <-sent
		require.NoError(b, written.err)
		var file struct {
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		}
		require.NoError(b, json.Unmarshal(data, &file))
		require.Equal(b, size, file.Size)
		require.Equal(b, written.hash, file.SHA256)
		cancel()
	}
	b.StopTimer()
	m := pipeline.Metrics()
	b.ReportMetric(float64(m.FinalizeLatency)/float64(time.Millisecond)/float64(b.N), "finalize_ms/op")
	b.ReportMetric(float64(m.FSLatency)/float64(time.Millisecond)/float64(b.N), "storage_ms/op")
}
