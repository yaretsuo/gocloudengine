//go:build integration

package integration

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

type admissionHTTPFault struct {
	upload.Journal
	create  func(context.Context, uuid.UUID, uuid.UUID, files.UploadIntent) error
	confirm func(context.Context, uuid.UUID, uuid.UUID) (files.PendingConfirmation, error)
}

func (j admissionHTTPFault) CreatePendingUpload(ctx context.Context, o, id uuid.UUID, in files.UploadIntent) error {
	if j.create != nil {
		return j.create(ctx, o, id, in)
	}
	return j.Journal.CreatePendingUpload(ctx, o, id, in)
}
func (j admissionHTTPFault) ConfirmPendingUpload(ctx context.Context, o, id uuid.UUID) (files.PendingConfirmation, error) {
	if j.confirm != nil {
		return j.confirm(ctx, o, id)
	}
	return j.Journal.ConfirmPendingUpload(ctx, o, id)
}

func TestProductionAdmissionBeforeStorage(t *testing.T) {
	for _, mode := range []string{"commit_eof", "rollback", "primary_unknown"} {
		t.Run(mode, func(t *testing.T) {
			var key atomic.Value
			h := newUploadHarness(t, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
				journal := admissionHTTPFault{Journal: j}
				executor := &completionExecutor{UploadExecutor: j}
				switch mode {
				case "commit_eof":
					journal.create = func(ctx context.Context, o, id uuid.UUID, in files.UploadIntent) error {
						if err := j.CreatePendingUpload(ctx, o, id, in); err != nil {
							return err
						}
						return io.ErrUnexpectedEOF
					}
				case "rollback":
					journal.create = func(ctx context.Context, o, id uuid.UUID, in files.UploadIntent) error {
						return j.WithTx(ctx, o, id, func(tx *files.UploadOperationTx) error {
							if _, err := tx.Create(in); err != nil {
								return err
							}
							return io.ErrUnexpectedEOF
						})
					}
				case "primary_unknown":
					journal.confirm = func(context.Context, uuid.UUID, uuid.UUID) (files.PendingConfirmation, error) {
						return files.PendingConfirmation{}, io.ErrUnexpectedEOF
					}
					executor.t3 = func(context.Context, func() error) error { return io.ErrUnexpectedEOF }
				}
				return upload.NewPipeline(journal, executor, &captureUploadStore{uploadGuardStorage: &uploadGuardStorage{Local: s}, key: &key}, p)
			}, false)
			u, token := h.userToken(t, 1<<20)
			buf, ct := multipartUpload(t, "admission.txt", []byte("payload"), 0)
			r := h.call(t, http.MethodPost, "/api/v1/files", token, buf, ct)
			if mode == "commit_eof" {
				require.Equal(t, 201, r.Status, string(r.Body))
				require.NotNil(t, key.Load())
			} else {
				require.NotEqual(t, 201, r.Status)
				require.Nil(t, key.Load(), "Put is forbidden without confirmed pending")
			}
			var pending, committed int
			require.NoError(t, h.db.QueryRow(`SELECT count(*)FILTER(WHERE state='pending'),count(*)FILTER(WHERE state='committed') FROM upload_operations WHERE owner_id=$1`, u.ID).Scan(&pending, &committed))
			switch mode {
			case "commit_eof":
				require.Equal(t, 1, committed)
			case "rollback":
				require.Zero(t, pending+committed)
			case "primary_unknown":
				require.Equal(t, http.StatusInternalServerError, r.Status, string(r.Body))
				require.Equal(t, "internal_error", errorCode(t, r.Body))
				require.NotContains(t, string(r.Body), "unexpected EOF")
				require.Equal(t, 1, pending)
				require.Zero(t, committed)
			}
		})
	}
}
