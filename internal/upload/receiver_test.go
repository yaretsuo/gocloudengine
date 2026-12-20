package upload

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type journalStub struct {
	mu                    sync.Mutex
	creates, confirms     int
	op                    files.UploadOperation
	ttl                   time.Duration
	createErr, confirmErr error
	waitConfirmation      bool
}

func (j *journalStub) CreatePendingUpload(ctx context.Context, owner, id uuid.UUID, in files.UploadIntent) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.creates++
	j.ttl = in.TTL
	j.op = files.UploadOperation{ID: id, OwnerID: owner, FileID: in.FileID, StorageKey: in.StorageKey, Name: in.Name, FolderID: in.FolderID, State: files.UploadPending}
	return j.createErr
}
func (j *journalStub) ConfirmPendingUpload(ctx context.Context, owner, id uuid.UUID) (files.PendingConfirmation, error) {
	j.mu.Lock()
	j.confirms++
	op, ttl, err, wait := j.op, j.ttl, j.confirmErr, j.waitConfirmation
	j.mu.Unlock()
	if wait {
		<-ctx.Done()
		return files.PendingConfirmation{}, ctx.Err()
	}
	if owner != op.OwnerID || id != op.ID {
		return files.PendingConfirmation{}, errors.New("identity changed during admission")
	}
	return files.PendingConfirmation{Operation: op, Remaining: ttl, AvailableBytes: 1024}, err
}

type storageRecorder struct {
	opMu     sync.Mutex
	mu       sync.Mutex
	calls    int
	data     []byte
	identity storage.UploadIdentity
	failure  error
}

func (s *storageRecorder) LockUpload(uuid.UUID, bool) (func(), error) {
	s.opMu.Lock()
	return s.opMu.Unlock, nil
}

func (s *storageRecorder) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	s.mu.Lock()
	s.calls++
	s.identity = id
	s.mu.Unlock()
	b, err := io.ReadAll(r)
	s.mu.Lock()
	s.data = b
	if err == nil {
		err = s.failure
	}
	s.mu.Unlock()
	return int64(len(b)), err
}
func (*storageRecorder) DeleteUpload(context.Context, storage.UploadIdentity) error {
	panic("receiver must not clean up")
}

type receiveResult struct {
	result StagedUpload
	err    error
}

const preamble = "--test-boundary\r\nContent-Disposition: form-data; name=\"file\"; filename=\"test.txt\"\r\nContent-Type: text/plain\r\n\r\n"
const ending = "\r\n--test-boundary--\r\n"

func receiverServer(t *testing.T, j Journal, p Policy, requestCancel chan<- context.CancelFunc) (*storageRecorder, <-chan receiveResult, string) {
	t.Helper()
	s := &storageRecorder{}
	receiver, err := NewReceiver(j, s, p)
	require.NoError(t, err)
	results := make(chan receiveResult, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestCancel != nil {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			r = r.WithContext(ctx)
			requestCancel <- cancel
		}
		result, err := receiver.StageHTTP(w, r, uuid.MustParse("11111111-1111-4111-8111-111111111111"), nil)
		results <- receiveResult{result, err}
		if err != nil {
			w.WriteHeader(500)
		} else {
			w.WriteHeader(200)
		}
	}))
	t.Cleanup(server.Close)
	return s, results, server.URL
}
func rawRequest(t *testing.T, url string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(url, "http://"), time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	_, err = fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Type: multipart/form-data; boundary=test-boundary\r\nContent-Length: 1048576\r\n\r\n")
	require.NoError(t, err)
	return conn
}
func resultWithin(t *testing.T, results <-chan receiveResult) receiveResult {
	t.Helper()
	select {
	case result := <-results:
		return result
	case <-time.After(4 * time.Second):
		t.Fatal("blocked Read/handler did not stop within its budget")
		return receiveResult{}
	}
}

func TestAdmissionConfirmationBeforeAnyStorageWrite(t *testing.T) {
	for _, mode := range []string{"success", "lost commit response", "rollback", "confirmation unavailable", "resolution timeout", "storage failure"} {
		t.Run(mode, func(t *testing.T) {
			j := &journalStub{}
			switch mode {
			case "lost commit response":
				j.createErr = io.ErrUnexpectedEOF
			case "rollback":
				j.createErr = io.ErrUnexpectedEOF
				j.confirmErr = errors.New("pending not found")
			case "confirmation unavailable":
				j.confirmErr = errors.New("database unavailable")
			case "resolution timeout":
				j.createErr = io.ErrUnexpectedEOF
				j.waitConfirmation = true
			}
			s, results, url := receiverServer(t, j, testPolicy(), nil)
			if mode == "storage failure" {
				s.mu.Lock()
				s.failure = io.ErrUnexpectedEOF
				s.mu.Unlock()
			}
			body := preamble + "payload" + ending
			resp, err := http.Post(url, "multipart/form-data; boundary=test-boundary", strings.NewReader(body))
			require.NoError(t, err)
			resp.Body.Close()
			got := resultWithin(t, results)
			if mode == "success" || mode == "lost commit response" {
				require.NoError(t, got.err)
				require.Equal(t, 1, s.calls)
				require.Equal(t, "payload", string(s.data))
				require.Equal(t, j.op.ID, s.identity.OperationID)
				require.Equal(t, j.op.StorageKey, s.identity.Key)
				sum := sha256.Sum256(s.data)
				require.Equal(t, sum[:], got.result.Content.SHA256)
			} else {
				require.Error(t, got.err)
				if mode == "storage failure" {
					require.Equal(t, 1, s.calls, "failed writes must not be replayed")
				} else {
					require.Zero(t, s.calls)
				}
			}
			require.Equal(t, 1, j.creates)
			if mode == "success" || mode == "lost commit response" || mode == "storage failure" {
				require.Equal(t, 2, j.confirms)
			} else {
				require.Equal(t, 1, j.confirms)
			}
		})
	}
}

func TestBlockedHTTPReadsRespectPhaseDeadlines(t *testing.T) {
	for _, phase := range []string{"multipart idle before T1", "multipart hard before T1", "body idle after T1", "body hard despite progress", "body cancellation"} {
		t.Run(phase, func(t *testing.T) {
			j := &journalStub{}
			cancelCh := make(chan context.CancelFunc, 1)
			s, results, url := receiverServer(t, j, testPolicy(), cancelCh)
			conn := rawRequest(t, url)
			cancel := <-cancelCh
			if strings.HasPrefix(phase, "multipart") {
				_, err := io.WriteString(conn, "--test-boundary\r\nContent-Disposition: form-data; name=\"file\"; filename=\"")
				require.NoError(t, err)
			} else {
				_, err := io.WriteString(conn, preamble)
				require.NoError(t, err)
			}
			stop, done := make(chan struct{}), make(chan struct{})
			if strings.Contains(phase, "hard") {
				go func() {
					defer close(done)
					ticker := time.NewTicker(20 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-stop:
							return
						case <-ticker.C:
							if _, err := io.WriteString(conn, "a"); err != nil {
								return
							}
						}
					}
				}()
			} else {
				close(done)
			}
			if phase == "body cancellation" {
				require.Eventually(t, func() bool { j.mu.Lock(); defer j.mu.Unlock(); return j.confirms == 2 }, time.Second, time.Millisecond)
				cancel()
			}
			got := resultWithin(t, results)
			close(stop)
			<-done
			if phase == "body cancellation" {
				require.ErrorIs(t, got.err, context.Canceled)
			} else if strings.Contains(phase, "idle") {
				require.ErrorIs(t, got.err, ErrIdleTimeout)
			} else {
				require.ErrorIs(t, got.err, context.DeadlineExceeded)
			}
			if strings.HasPrefix(phase, "multipart") {
				require.Zero(t, j.creates)
				require.Zero(t, s.calls)
			} else {
				require.Equal(t, 1, j.creates)
				require.Equal(t, 2, j.confirms)
			}
		})
	}
}

func TestSlowUploadWithinBudgetSucceeds(t *testing.T) {
	j := &journalStub{}
	s, results, url := receiverServer(t, j, testPolicy(), nil)
	const payload = "slow upload"
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, preamble)
		for _, b := range []byte(payload) {
			if err != nil {
				break
			}
			timer := time.NewTimer(20 * time.Millisecond)
			<-timer.C
			_, err = writer.Write([]byte{b})
		}
		if err == nil {
			_, err = io.WriteString(writer, ending)
		}
		writer.CloseWithError(err)
		done <- err
	}()
	resp, err := http.Post(url, "multipart/form-data; boundary=test-boundary", reader)
	require.NoError(t, err)
	resp.Body.Close()
	require.NoError(t, <-done)
	got := resultWithin(t, results)
	require.NoError(t, got.err)
	require.Equal(t, payload, string(s.data))
}

func TestDeadlineSupportIsRequiredBeforeAdmission(t *testing.T) {
	j := &journalStub{}
	s := &storageRecorder{}
	receiver, err := NewReceiver(j, s, testPolicy())
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(preamble+"payload"+ending))
	r.Header.Set("Content-Type", "multipart/form-data; boundary=test-boundary")
	_, err = receiver.StageHTTP(httptest.NewRecorder(), r, uuid.New(), nil)
	require.ErrorIs(t, err, http.ErrNotSupported)
	require.Zero(t, j.creates)
	require.Zero(t, s.calls)
}

func TestReceiverPreservesCompletionError(t *testing.T) {
	j := &journalStub{}
	s := &storageRecorder{}
	receiver, err := NewReceiver(j, s, testPolicy())
	require.NoError(t, err)
	want := errors.New("finalize failed")
	results := make(chan receiveResult, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := receiver.receiveHTTP(w, r, uuid.New(), nil, func(ctx context.Context, staged StagedUpload) error {
			if ctx.Err() != nil || staged.Content.Size != int64(len("payload")) {
				return errors.New("completion reached without a live staged upload")
			}
			return want
		})
		results <- receiveResult{result, err}
	}))
	defer server.Close()
	response, err := http.Post(server.URL, "multipart/form-data; boundary=test-boundary", strings.NewReader(preamble+"payload"+ending))
	require.NoError(t, err)
	response.Body.Close()
	got := resultWithin(t, results)
	require.ErrorIs(t, got.err, want)
	require.Equal(t, files.UploadPending, got.result.Operation.State)
	require.Equal(t, 1, s.calls)
}

// A store wrapper must expose the same operation lock as its underlying
// storage. This journal refuses admission while testing that lock is held.
type lockedAdmissionJournal struct {
	*journalStub
	store *storageRecorder
	t     *testing.T
}

func (j lockedAdmissionJournal) ConfirmPendingUpload(ctx context.Context, owner, id uuid.UUID) (files.PendingConfirmation, error) {
	if j.store.opMu.TryLock() {
		j.store.opMu.Unlock()
		j.t.Error("second admission occurred without the filesystem lock")
	}
	return j.journalStub.ConfirmPendingUpload(ctx, owner, id)
}

func TestReceiverSecondAdmissionUnderLockDeniesStorageWrite(t *testing.T) {
	owner, id := uuid.New(), uuid.New()
	identity := storage.UploadIdentity{OperationID: id, Key: storage.NewKey()}
	store := &storageRecorder{}
	journal := &journalStub{}
	require.NoError(t, journal.CreatePendingUpload(t.Context(), owner, id, files.UploadIntent{StorageKey: identity.Key, FileID: uuid.New(), TTL: time.Hour}))
	_, err := journal.ConfirmPendingUpload(t.Context(), owner, id)
	require.NoError(t, err)
	journal.confirmErr = files.ErrUploadTerminal
	receiver, err := NewReceiver(lockedAdmissionJournal{journal, store, t}, store, testPolicy())
	require.NoError(t, err)
	_, err = receiver.putUpload(t.Context(), owner, identity, strings.NewReader("late"))
	require.ErrorIs(t, err, files.ErrUploadTerminal)
	require.Equal(t, 2, journal.confirms)
	require.Zero(t, store.calls)
	require.True(t, store.opMu.TryLock())
	store.opMu.Unlock()
}
