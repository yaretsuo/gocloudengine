//go:build integration

package integration

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

type crashPublishedStore struct{ upload.PipelineStorage }

func (s crashPublishedStore) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	n, e := s.PipelineStorage.PutUpload(ctx, id, r)
	if e == nil {
		fmt.Println("CRASH_READY")
		time.Sleep(time.Hour)
	}
	return n, e
}

func TestProductionHTTPCrashHelper(t *testing.T) {
	if os.Getenv("GOCLOUD_RECOVERY_CHILD") != "1" {
		return
	}
	db, err := database.Open(t.Context(), os.Getenv("GOCLOUD_RECOVERY_DSN"))
	require.NoError(t, err)
	defer db.Close()
	blobs, err := storage.NewLocal(os.Getenv("GOCLOUD_RECOVERY_ROOT"))
	require.NoError(t, err)
	defer blobs.Close()
	h := newDBHarness(t, db, blobs, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
		p.MaxUploadBytes = 1 << 20
		p.MinBytesPerSecond = 64 << 20
		p.AllowedPauses = 500 * time.Millisecond
		p.PublishMargin = 100 * time.Millisecond
		p.FinalizeMargin = time.Second
		p.SafetyMargin = 100 * time.Millisecond
		p.AdmissionTimeout = time.Second
		p.ResolutionTimeout = time.Second
		if os.Getenv("GOCLOUD_RECOVERY_COMMITTED") != "1" {
			return upload.NewPipeline(j, j, crashPublishedStore{s}, p)
		}
		e := &completionExecutor{UploadExecutor: j, t2: func(_ context.Context, run func() error) error {
			if e := run(); e != nil {
				return e
			}
			fmt.Println("CRASH_READY")
			time.Sleep(time.Hour)
			return io.ErrUnexpectedEOF
		}}
		return upload.NewPipeline(j, e, s, p)
	}, false)
	fmt.Println("HTTP_READY " + h.server.URL)
	time.Sleep(time.Hour)
}

func TestProductionHTTPCrashRestart(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed=%v", committed), func(t *testing.T) {
			s := newRecoveryFixture(t)
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProductionHTTPCrashHelper$")
			flag := "0"
			if committed {
				flag = "1"
			}
			cmd.Env = append(os.Environ(), "GOCLOUD_RECOVERY_CHILD=1", "GOCLOUD_RECOVERY_DSN="+s.dsn, "GOCLOUD_RECOVERY_ROOT="+s.root, "GOCLOUD_RECOVERY_COMMITTED="+flag)
			out, err := cmd.StdoutPipe()
			require.NoError(t, err)
			cmd.Stderr = os.Stderr
			require.NoError(t, cmd.Start())
			defer cmd.Process.Kill()
			events := make(chan string, 4)
			go func() {
				defer close(events)
				scan := bufio.NewScanner(out)
				for scan.Scan() {
					if strings.HasPrefix(scan.Text(), "HTTP_READY ") || scan.Text() == "CRASH_READY" {
						events <- scan.Text()
					}
				}
			}()
			var base string
			select {
			case line := <-events:
				require.True(t, strings.HasPrefix(line, "HTTP_READY "), line)
				base = strings.TrimPrefix(line, "HTTP_READY ")
			case <-time.After(5 * time.Second):
				t.Fatal("child HTTP startup missing")
			}
			token, _, err := auth.NewTokenIssuer(testJWTSecret, testTokenTTL).Issue(s.owner)
			require.NoError(t, err)
			buf, ct := multipartUpload(t, "crash.txt", []byte("payload"), 0)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/api/v1/files", buf)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", ct)
			done := make(chan error, 1)
			go func() {
				client := http.Client{Timeout: 10 * time.Second}
				r, e := client.Do(req)
				if r != nil {
					r.Body.Close()
				}
				done <- e
			}()
			select {
			case line := <-events:
				require.Equal(t, "CRASH_READY", line)
			case <-time.After(5 * time.Second):
				t.Fatal("child did not reach upload crash barrier")
			}
			require.NoError(t, cmd.Process.Kill())
			require.Error(t, cmd.Wait())
			require.Error(t, <-done)
			op := files.UploadOperation{OwnerID: s.owner}
			var state files.UploadState
			require.NoError(t, s.db.QueryRow(`SELECT id,file_id,storage_key,state,expires_at FROM upload_operations WHERE owner_id=$1`, s.owner).Scan(&op.ID, &op.FileID, &op.StorageKey, &state, &op.ExpiresAt))
			if committed {
				require.Equal(t, files.UploadCommitted, state)
			} else {
				require.Equal(t, files.UploadPending, state)
				waitRecoveryExpiry(t, s.db, op.ExpiresAt)
			}
			require.NoError(t, s.worker(t, s.repo, s.blobs, recoveryPolicy()).RunOnce(t.Context()))
			want := files.UploadAborted
			if committed {
				want = files.UploadCommitted
			}
			s.state(t, op, want, committed)
			if committed {
				h := newDBHarness(t, s.db, s.blobs, nil, false)
				requireDownloadAndShare(t, h, op.FileID, token, []byte("payload"))
			}
		})
	}
}
