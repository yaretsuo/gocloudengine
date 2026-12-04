package httpx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestEarlyInvalidJSONDoesNotStallHTTP1Connection(t *testing.T) {
	closed := make(chan struct{}, 1)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Name string `json:"name"`
		}
		if err := decodeJSONWithTimeout(w, r, &payload, 1024, 80*time.Millisecond); err != nil {
			WriteError(w, r, err)
			return
		}
		NoContent(w)
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	s.Start()
	defer s.Close()

	conn, err := net.Dial("tcp", s.Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(time.Second)))
	_, err = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 1024\r\n\r\n{\"name\":!")
	require.NoError(t, err)
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err, "response stalled while net/http drained the unread body")
	defer res.Body.Close()
	require.Equal(t, 1, res.ProtoMajor)
	require.Equal(t, http.StatusBadRequest, res.StatusCode)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("server retained the HTTP/1 connection after its read deadline")
	}
}

func TestValidJSONKeepsHTTP1Connection(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Name string `json:"name"`
		}
		if err := decodeJSONWithTimeout(w, r, &payload, 1024, 80*time.Millisecond); err != nil {
			WriteError(w, r, err)
			return
		}
		NoContent(w)
	}))
	defer s.Close()
	conn, err := net.Dial("tcp", s.Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(2*time.Second)))
	reader := bufio.NewReader(conn)
	for i := range 2 {
		if i == 1 {
			time.Sleep(120 * time.Millisecond) // Beyond the JSON read budget.
		}
		body := `{"name":"x"}`
		_, err = io.WriteString(conn, fmt.Sprintf("POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: %d\r\n\r\n%s", len(body), body))
		require.NoError(t, err)
		res, err := http.ReadResponse(reader, nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusNoContent, res.StatusCode)
		require.NoError(t, res.Body.Close())
	}
}

func TestSlowValidAndCancelledJSONOnRealHTTP(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "http2"}[h2], func(t *testing.T) {
			started := make(chan struct{}, 1)
			done := make(chan struct{}, 1)
			cancelledDecodeDone := make(chan struct{})
			cancelledClientDone := make(chan struct{})
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				started <- struct{}{}
				defer func() { done <- struct{}{} }()
				var payload struct {
					Name string `json:"name"`
				}
				err := decodeJSONWithTimeout(w, r, &payload, 1024, 300*time.Millisecond)
				if r.URL.Path == "/cancel" {
					close(cancelledDecodeDone)
					// net/http can prefer a response already available when cancellation is observed.
					<-cancelledClientDone
				}
				if err != nil {
					WriteError(w, r, err)
					return
				}
				NoContent(w)
			}))
			s.EnableHTTP2 = h2
			if h2 {
				s.StartTLS()
			} else {
				s.Start()
			}
			defer s.Close()
			client := s.Client()
			client.Timeout = 2 * time.Second

			pr, pw := io.Pipe()
			req, err := http.NewRequest(http.MethodPost, s.URL, pr)
			require.NoError(t, err)
			go func() {
				_, _ = pw.Write([]byte(`{"name":`))
				time.Sleep(60 * time.Millisecond)
				_, _ = pw.Write([]byte(`"x"}`))
				_ = pw.Close()
			}()
			res, err := client.Do(req)
			require.NoError(t, err)
			require.Equal(t, http.StatusNoContent, res.StatusCode)
			require.NoError(t, res.Body.Close())
			<-done
			<-started

			cancelReader, cancelWriter := io.Pipe()
			defer func() { _ = cancelWriter.Close() }()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req, err = http.NewRequestWithContext(ctx, http.MethodPost, s.URL+"/cancel", cancelReader)
			require.NoError(t, err)
			result := make(chan error, 1)
			go func() {
				response, requestErr := client.Do(req)
				close(cancelledClientDone)
				if response != nil {
					_ = response.Body.Close()
				}
				result <- requestErr
			}()
			go func() { _, _ = cancelWriter.Write([]byte(`{"name":`)) }()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("cancelled request did not reach the handler")
			}
			cancel()
			// Keep the request incomplete until the decoder has stopped reading.
			select {
			case <-cancelledDecodeDone:
			case <-time.After(time.Second):
				t.Fatal("cancelled JSON decoder did not finish")
			}
			require.NoError(t, cancelWriter.Close())
			select {
			case err := <-result:
				require.ErrorIs(t, err, context.Canceled)
			case <-time.After(time.Second):
				t.Fatal("cancelled client request did not finish")
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("cancelled handler did not finish")
			}
		})
	}
}

func TestSlowJSONBodyOnRealHTTP(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "http2"}[h2], func(t *testing.T) {
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload struct {
					Name string `json:"name"`
				}
				if err := decodeJSONWithTimeout(w, r, &payload, 1024, 80*time.Millisecond); err != nil {
					WriteError(w, r, err)
					return
				}
				NoContent(w)
			}))
			s.EnableHTTP2 = h2
			if h2 {
				s.StartTLS()
			} else {
				s.Start()
			}
			defer s.Close()
			pr, pw := io.Pipe()
			defer pw.Close()
			req, err := http.NewRequest(http.MethodPost, s.URL, pr)
			require.NoError(t, err)
			client := s.Client()
			client.Timeout = 3 * time.Second
			go func() { _, _ = pw.Write([]byte(`{"name":`)) }()
			res, err := client.Do(req)
			require.NoError(t, err)
			defer res.Body.Close()
			require.Equal(t, http.StatusRequestTimeout, res.StatusCode)
			if h2 {
				require.Equal(t, 2, res.ProtoMajor)
			}
		})
	}
}

func TestDownloadRangeAndHeadOnRealHTTP(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "http2"}[h2], func(t *testing.T) {
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ServeDownload(w, r, "a.txt", time.Time{}, strings.NewReader("abcdefghij"))
			}))
			s.EnableHTTP2 = h2
			if h2 {
				s.StartTLS()
			} else {
				s.Start()
			}
			defer s.Close()
			for _, tc := range []struct {
				method, rangeHeader string
				status              int
				body                string
			}{
				{http.MethodGet, "bytes=2-4", http.StatusPartialContent, "cde"},
				{http.MethodHead, "", http.StatusOK, ""},
			} {
				req, err := http.NewRequest(tc.method, s.URL, nil)
				require.NoError(t, err)
				if tc.rangeHeader != "" {
					req.Header.Set("Range", tc.rangeHeader)
				}
				res, err := s.Client().Do(req)
				require.NoError(t, err)
				body, err := io.ReadAll(res.Body)
				require.NoError(t, err)
				require.NoError(t, res.Body.Close())
				require.Equal(t, tc.status, res.StatusCode)
				require.Equal(t, tc.body, string(body))
			}
		})
	}
}

func TestSlowDownloadStopsOnRealHTTP(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "http2"}[h2], func(t *testing.T) {
			done := make(chan struct{})
			payload := bytes.Repeat([]byte("x"), 32<<20)
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				serveDownloadWithBudgets(w, r, "large.bin", time.Time{}, bytes.NewReader(payload), 2*time.Second, 80*time.Millisecond)
			}))
			s.EnableHTTP2 = h2
			if h2 {
				s.StartTLS()
			} else {
				s.Start()
			}
			defer s.Close()
			client := s.Client()
			client.Timeout = 3 * time.Second
			res, err := client.Get(s.URL)
			require.NoError(t, err)
			defer res.Body.Close()
			select {
			case <-done:
			case <-time.After(2500 * time.Millisecond):
				t.Fatal("download handler retained by stalled reader")
			}
		})
	}
}

func TestContextErrorsAreNotInternalErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{{context.Canceled, 408}, {context.DeadlineExceeded, 504}} {
		var logs bytes.Buffer
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		ctx := context.WithValue(req.Context(), loggerKey, slog.New(slog.NewJSONHandler(&logs, nil)))
		WriteError(rec, req.WithContext(ctx), errors.Join(errors.New("secret"), tc.err))
		require.Equal(t, tc.status, rec.Code)
		require.NotContains(t, rec.Body.String(), "secret")
		require.Empty(t, logs.String())
	}
}

type testVerifier struct{ id uuid.UUID }

func (v testVerifier) VerifyAccess(context.Context, string) (SessionIdentity, error) {
	return SessionIdentity{UserID: v.id, Role: "user"}, nil
}

func TestAccessLogGetsVerifiedIdentity(t *testing.T) {
	var logs bytes.Buffer
	id := uuid.New()
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	h := RequestLogger(log)(RequireAuth(testVerifier{id})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { NoContent(w) })))
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer private-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var entry map[string]any
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &entry))
	require.Equal(t, id.String(), entry["user_id"])
	require.NotContains(t, logs.String(), "private-token")
}
