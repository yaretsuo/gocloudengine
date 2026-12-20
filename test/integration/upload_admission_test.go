//go:build integration

package integration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

type admissionFault struct {
	*files.UploadOperations
	mode              string
	creates, confirms int
	id                uuid.UUID
	intent            files.UploadIntent
	release           chan struct{}
	done              chan error
}

func (f *admissionFault) CreatePendingUpload(ctx context.Context, owner, id uuid.UUID, in files.UploadIntent) error {
	f.creates++
	f.id = id
	f.intent = in
	if f.mode == "uncommitted admission" {
		ready := make(chan struct{})
		release, done := make(chan struct{}), make(chan error, 1)
		f.release, f.done = release, done
		oldCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		go func() {
			defer cancel()
			done <- f.WithTx(oldCtx, owner, id, func(tx *files.UploadOperationTx) error {
				_, err := tx.Create(in)
				close(ready)
				if err != nil {
					return err
				}
				select {
				case <-release:
					return nil
				case <-oldCtx.Done():
					return oldCtx.Err()
				}
			})
		}()
		select {
		case <-ready:
			return io.ErrUnexpectedEOF
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if f.mode == "rollback" {
		return f.WithTx(ctx, owner, id, func(tx *files.UploadOperationTx) error {
			if _, err := tx.Create(in); err != nil {
				return err
			}
			return io.ErrUnexpectedEOF
		})
	}
	if err := f.UploadOperations.CreatePendingUpload(ctx, owner, id, in); err != nil {
		return err
	}
	if f.mode == "admission timeout" {
		<-ctx.Done()
		return ctx.Err()
	}
	if f.mode == "lost COMMIT response" {
		return io.ErrUnexpectedEOF
	}
	return nil
}
func (f *admissionFault) ConfirmPendingUpload(ctx context.Context, owner, id uuid.UUID) (files.PendingConfirmation, error) {
	f.confirms++
	if id != f.id {
		return files.PendingConfirmation{}, io.ErrUnexpectedEOF
	}
	confirmation, err := f.UploadOperations.ConfirmPendingUpload(ctx, owner, id)
	if err == nil && f.mode == "lost confirmation response" {
		return confirmation, io.ErrUnexpectedEOF
	}
	return confirmation, err
}

type admissionStorage struct {
	upload.LockedUploadStorage
	calls int
}

func (s *admissionStorage) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	s.calls++
	return s.LockedUploadStorage.PutUpload(ctx, id, r)
}

func TestIsolatedAdmissionCommitRollbackAndTimeout(t *testing.T) {
	for _, mode := range []string{"success", "lost COMMIT response", "rollback", "admission timeout", "lost confirmation response", "database unavailable", "uncommitted admission"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			owner := h.createUser(t, 1<<20)
			operations := files.NewUploadOperations(testDB)
			if mode == "database unavailable" {
				db, err := sql.Open("pgx", testDSN)
				require.NoError(t, err)
				require.NoError(t, db.Close())
				operations = files.NewUploadOperations(db)
			}
			journal := &admissionFault{UploadOperations: operations, mode: mode}
			defer func() {
				if journal.release != nil {
					close(journal.release)
					require.NoError(t, <-journal.done)
				}
			}()
			root := t.TempDir()
			local, err := storage.NewLocal(root)
			require.NoError(t, err)
			defer local.Close()
			blobs := &admissionStorage{LockedUploadStorage: local}
			policy := upload.Policy{MaxUploadBytes: 1024, MinBytesPerSecond: 1 << 20, AllowedPauses: time.Second, IdleTimeout: time.Second, PublishMargin: time.Second, FinalizeMargin: time.Second, SafetyMargin: time.Second, AdmissionTimeout: 200 * time.Millisecond, ResolutionTimeout: time.Second}
			receiver, err := upload.NewReceiver(journal, blobs, policy)
			require.NoError(t, err)
			type outcome struct {
				staged upload.StagedUpload
				err    error
			}
			results := make(chan outcome, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				staged, err := receiver.StageHTTP(w, r, owner.ID, nil)
				results <- outcome{staged, err}
				if err != nil {
					w.WriteHeader(500)
				} else {
					w.WriteHeader(200)
				}
			}))
			defer server.Close()
			const payload = "admission bytes"
			body := "--bound\r\nContent-Disposition: form-data; name=\"file\"; filename=\"file.txt\"\r\n\r\n" + payload + "\r\n--bound--\r\n"
			resp, err := http.Post(server.URL, "multipart/form-data; boundary=bound", strings.NewReader(body))
			require.NoError(t, err)
			resp.Body.Close()
			var got outcome
			select {
			case got = <-results:
			case <-time.After(5 * time.Second):
				t.Fatal("receiver did not complete")
			}
			require.Equal(t, 1, journal.creates)
			var count int
			require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM files WHERE owner_id=$1`, owner.ID).Scan(&count))
			require.Zero(t, count, "stage 4 must never create visible files")
			success := mode == "success" || mode == "lost COMMIT response" || mode == "admission timeout"
			if success {
				require.Equal(t, 2, journal.confirms)
				require.NoError(t, got.err)
				require.Equal(t, 1, blobs.calls)
				op := got.staged.Operation
				require.Equal(t, journal.id, op.ID)
				require.Equal(t, journal.intent.FileID, op.FileID)
				require.Equal(t, journal.intent.StorageKey, op.StorageKey)
				var state string
				var storedFile uuid.UUID
				var key string
				require.NoError(t, testDB.QueryRow(`SELECT state,file_id,storage_key FROM upload_operations WHERE id=$1`, op.ID).Scan(&state, &storedFile, &key))
				require.Equal(t, "pending", state)
				require.Equal(t, op.FileID, storedFile)
				require.Equal(t, op.StorageKey, key)
				reader, _, err := local.Open(t.Context(), key)
				require.NoError(t, err)
				data, err := io.ReadAll(reader)
				reader.Close()
				require.NoError(t, err)
				require.Equal(t, payload, string(data))
				sum := sha256.Sum256(data)
				require.Equal(t, sum[:], got.staged.Content.SHA256)
			} else {
				require.Equal(t, 1, journal.confirms)
				require.Error(t, got.err)
				require.Zero(t, blobs.calls)
				objects := 0
				require.NoError(t, local.Walk(t.Context(), func(string, int64) error { objects++; return nil }))
				require.Zero(t, objects)
			}
			if journal.release != nil {
				close(journal.release)
				journal.release = nil
				require.NoError(t, <-journal.done)
			}
			require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM upload_operations WHERE owner_id=$1`, owner.ID).Scan(&count))
			if mode == "rollback" || mode == "database unavailable" {
				require.Zero(t, count)
			} else {
				require.Equal(t, 1, count, "resolution must never repeat INSERT with a fresh ID")
			}
		})
	}
}

func TestPendingConfirmationRejectsTerminalExpiredAndForeign(t *testing.T) {
	for _, state := range []string{"aborted", "committed", "expired", "foreign"} {
		t.Run(state, func(t *testing.T) {
			ttl := time.Hour
			if state == "expired" {
				ttl = 10 * time.Millisecond
			}
			r, owner, id, _ := operationFixture(t, ttl)
			if state == "aborted" {
				require.NoError(t, r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Abort("test", false); return err }))
			}
			if state == "committed" {
				require.NoError(t, r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Finalize(operationContent()); return err }))
			}
			if state == "expired" {
				require.Eventually(t, func() bool {
					var expired bool
					err := testDB.QueryRow(`SELECT expires_at<=clock_timestamp() FROM upload_operations WHERE id=$1`, id).Scan(&expired)
					return err == nil && expired
				}, time.Second, time.Millisecond)
			}
			if state == "foreign" {
				_, owner, _, _ = operationFixture(t, time.Hour)
			}
			confirmation, err := r.ConfirmPendingUpload(t.Context(), owner, id)
			require.Error(t, err)
			require.Equal(t, files.PendingConfirmation{}, confirmation)
		})
	}
}
