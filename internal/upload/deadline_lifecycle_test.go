package upload

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

type gatedAdmission struct {
	journalStub
	once    sync.Once
	phase   string
	entered chan struct{}
	release chan struct{}
}

func (j *gatedAdmission) wait(ctx context.Context) error {
	j.once.Do(func() { close(j.entered) })
	select {
	case <-j.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (j *gatedAdmission) CreatePendingUpload(ctx context.Context, owner, id uuid.UUID, in files.UploadIntent) error {
	if j.phase == "create" {
		// Model a wait for the owner lock before pending/expiry is created.
		if err := j.wait(ctx); err != nil {
			return err
		}
	}
	return j.journalStub.CreatePendingUpload(ctx, owner, id, in)
}
func (j *gatedAdmission) ConfirmPendingUpload(ctx context.Context, owner, id uuid.UUID) (files.PendingConfirmation, error) {
	if j.phase == "confirm" {
		if err := j.wait(ctx); err != nil {
			return files.PendingConfirmation{}, err
		}
	}
	return j.journalStub.ConfirmPendingUpload(ctx, owner, id)
}

func lifecyclePolicy() Policy {
	p := testPolicy()
	p.IdleTimeout = 100 * time.Millisecond
	p.AllowedPauses = 250 * time.Millisecond // parsing hard budget ~313ms
	p.AdmissionTimeout = 2 * time.Second
	return p
}

func TestHTTP2AdmissionSuspendsBodyReadDeadlines(t *testing.T) {
	for _, phase := range []string{"create", "confirm"} {
		t.Run(phase, func(t *testing.T) {
			p := lifecyclePolicy()
			if phase == "confirm" {
				p.AllowedPauses = 2 * time.Second
			} // Keep sufficient T1 lifetime after confirmation latency.
			journal := &gatedAdmission{phase: phase, entered: make(chan struct{}), release: make(chan struct{})}
			var release sync.Once
			defer release.Do(func() { close(journal.release) })
			store := &storageRecorder{}
			receiver, err := NewReceiver(journal, store, p)
			require.NoError(t, err)
			type outcome struct {
				receiveResult
				protocol int
			}
			results := make(chan outcome, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				staged, err := receiver.StageHTTP(w, r, uuid.New(), nil)
				results <- outcome{receiveResult{staged, err}, r.ProtoMajor}
				if err != nil {
					w.WriteHeader(500)
				} else {
					w.WriteHeader(200)
				}
			}))
			server.EnableHTTP2 = true
			server.StartTLS()
			t.Cleanup(server.Close)
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			type clientOutcome struct {
				protocol, status int
				err              error
			}
			clientDone := make(chan clientOutcome, 1)
			go func() {
				resp, err := server.Client().Post(server.URL, "multipart/form-data; boundary=test-boundary", reader)
				out := clientOutcome{err: err}
				if resp != nil {
					out.protocol = resp.ProtoMajor
					out.status = resp.StatusCode
					resp.Body.Close()
				}
				clientDone <- out
			}()
			_, err = io.WriteString(writer, preamble)
			require.NoError(t, err)
			select {
			case <-journal.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("admission not reached")
			}
			// Keep sending DATA while metadata is waiting; idle is a body-reading
			// policy, not a timer for an HTTP/2 pipe buffered during SQL work.
			stop := make(chan struct{})
			type writeOutcome struct {
				payload string
				err     error
			}
			writerDone := make(chan writeOutcome, 1)
			go func() {
				var data strings.Builder
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-stop:
						const tail = "after admission"
						_, err := io.WriteString(writer, tail+ending)
						data.WriteString(tail)
						writer.CloseWithError(err)
						writerDone <- writeOutcome{data.String(), err}
						return
					case <-ticker.C:
						if _, err := io.WriteString(writer, "x"); err != nil {
							writer.CloseWithError(err)
							writerDone <- writeOutcome{data.String(), err}
							return
						}
						data.WriteByte('x')
					}
				}
			}()
			// The old idle deadline passes in both cases; create also crosses
			// parsingEnd (~313ms). The unchanged request/SQL budgets remain live.
			timer := time.NewTimer(500 * time.Millisecond)
			<-timer.C
			release.Do(func() { close(journal.release) })
			close(stop)
			var got outcome
			select {
			case got = <-results:
			case <-time.After(3 * time.Second):
				t.Fatal("HTTP/2 staging did not complete")
			}
			written := <-writerDone
			require.NoError(t, written.err)
			require.NoError(t, got.err)
			require.Equal(t, 2, got.protocol)
			require.Equal(t, written.payload, string(store.data))
			client := <-clientDone
			require.NoError(t, client.err)
			require.Equal(t, 2, client.protocol)
			require.Equal(t, 200, client.status)
		})
	}
}

func TestHTTP2AdmissionStillHasBoundedSQLTimeout(t *testing.T) {
	p := lifecyclePolicy()
	p.AdmissionTimeout = 200 * time.Millisecond
	p.IdleTimeout = 50 * time.Millisecond
	journal := &gatedAdmission{phase: "confirm", entered: make(chan struct{}), release: make(chan struct{})}
	store := &storageRecorder{}
	receiver, err := NewReceiver(journal, store, p)
	require.NoError(t, err)
	results := make(chan receiveResult, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		staged, err := receiver.StageHTTP(w, r, uuid.New(), nil)
		results <- receiveResult{staged, err}
		w.WriteHeader(500)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	done := make(chan error, 1)
	go func() {
		resp, err := server.Client().Post(server.URL, "multipart/form-data; boundary=test-boundary", reader)
		if resp != nil {
			resp.Body.Close()
		}
		done <- err
	}()
	_, err = io.WriteString(writer, preamble)
	require.NoError(t, err)
	got := resultWithin(t, results)
	require.ErrorIs(t, got.err, context.DeadlineExceeded)
	require.Zero(t, store.calls)
	writer.Close()
	<-done
}

func TestHTTP1SuccessfulRawEOFPreservesCallerContext(t *testing.T) {
	p := lifecyclePolicy()
	store := &storageRecorder{}
	receiver, err := NewReceiver(&journalStub{}, store, p)
	require.NoError(t, err)
	type outcome struct {
		receiveResult
		ctx      context.Context
		protocol int
	}
	results := make(chan outcome, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		staged, err := receiver.StageHTTP(w, r, uuid.New(), nil)
		results <- outcome{receiveResult{staged, err}, r.Context(), r.ProtoMajor}
		<-release // Keep handler/client connected while observing the ORIGINAL ctx.
		w.WriteHeader(200)
	}))
	t.Cleanup(server.Close)
	clientDone := make(chan error, 1)
	go func() {
		resp, err := server.Client().Post(server.URL, "multipart/form-data; boundary=test-boundary", strings.NewReader(preamble+"payload"+ending))
		if resp != nil {
			resp.Body.Close()
		}
		clientDone <- err
	}()
	var got outcome
	select {
	case got = <-results:
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP/1 staging did not complete")
	}
	require.NoError(t, got.err)
	require.Equal(t, 1, got.protocol)
	require.Equal(t, "payload", string(store.data))
	select {
	case <-got.ctx.Done():
		t.Fatalf("successful staging canceled caller context: %v", got.ctx.Err())
	case <-time.After(2 * p.IdleTimeout):
	}
	require.NoError(t, got.ctx.Err(), "previous idle timer must also be disarmed at EOF")
	releaseOnce.Do(func() { close(release) })
	require.NoError(t, <-clientDone)
}

func TestHTTP2BlockedBodyReadsStillTimeOut(t *testing.T) {
	for _, progress := range []bool{false, true} {
		t.Run(map[bool]string{false: "idle", true: "hard despite progress"}[progress], func(t *testing.T) {
			store := &storageRecorder{}
			receiver, err := NewReceiver(&journalStub{}, store, lifecyclePolicy())
			require.NoError(t, err)
			results := make(chan receiveResult, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				staged, err := receiver.StageHTTP(w, r, uuid.New(), nil)
				results <- receiveResult{staged, err}
				w.WriteHeader(500)
			}))
			server.EnableHTTP2 = true
			server.StartTLS()
			t.Cleanup(server.Close)
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			clientDone := make(chan struct{})
			go func() {
				defer close(clientDone)
				resp, _ := server.Client().Post(server.URL, "multipart/form-data; boundary=test-boundary", reader)
				if resp != nil {
					resp.Body.Close()
				}
			}()
			_, err = io.WriteString(writer, preamble)
			require.NoError(t, err)
			stop, done := make(chan struct{}), make(chan struct{})
			if progress {
				go func() {
					defer close(done)
					ticker := time.NewTicker(10 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-stop:
							return
						case <-ticker.C:
							if _, err := io.WriteString(writer, "x"); err != nil {
								return
							}
						}
					}
				}()
			} else {
				close(done)
			}
			got := resultWithin(t, results)
			close(stop)
			writer.Close()
			<-done
			<-clientDone
			if progress {
				require.ErrorIs(t, got.err, context.DeadlineExceeded)
			} else {
				require.ErrorIs(t, got.err, ErrIdleTimeout)
			}
			require.Equal(t, 1, store.calls)
		})
	}
}
