package httpx

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// net.Pipe has no socket send buffer, so stopping reads reliably blocks even
// a short response. The real net/http buffering and deadline handling remain.
type downloadPipeListener struct {
	conn     net.Conn
	accepted bool
	closed   chan struct{}
	once     sync.Once
}

func (l *downloadPipeListener) Accept() (net.Conn, error) {
	if !l.accepted {
		l.accepted = true
		return l.conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *downloadPipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *downloadPipeListener) Addr() net.Addr { return l.conn.LocalAddr() }

func TestDownloadBufferedResponseStopsForSlowClient(t *testing.T) {
	const prefixSize = 32 << 10
	for _, tc := range []struct {
		name, method, rangeHeader string
		prefix                    int
	}{
		{name: "short_response", method: http.MethodGet},
		{name: "last_fragment", method: http.MethodGet, prefix: prefixSize},
		{name: "head_headers", method: http.MethodHead},
		{name: "range_error_trailer", method: http.MethodGet, rangeHeader: "bytes=999999999-", prefix: len("invalid range: failed to overlap\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := strings.Repeat("x", tc.prefix) + "tail"
			closed := make(chan struct{})
			serverConn, clientConn := net.Pipe()
			s := &httptest.Server{
				Listener: &downloadPipeListener{conn: serverConn, closed: make(chan struct{})},
				Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					serveDownloadWithBudgets(w, r, "a.txt", time.Time{}, strings.NewReader(payload), time.Second, 80*time.Millisecond)
				})},
			}
			s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateClosed {
					close(closed)
				}
			}
			s.Start()
			defer s.Close()
			defer clientConn.Close()
			if err := clientConn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(clientConn, tc.method+" / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\nRange: "+tc.rangeHeader+"\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			if tc.prefix > 0 {
				res, err := http.ReadResponse(bufio.NewReader(clientConn), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = res.Body.Close() }()
				status, length := http.StatusOK, int64(len(payload))
				if tc.rangeHeader != "" {
					status, length = http.StatusRequestedRangeNotSatisfiable, -1
				}
				if res.StatusCode != status || res.ContentLength != length {
					t.Fatalf("unexpected response: status=%d length=%d", res.StatusCode, res.ContentLength)
				}
				if _, err := io.CopyN(io.Discard, res.Body, int64(tc.prefix)); err != nil {
					t.Fatal(err)
				}
			}
			// Do not read the short response, final fragment, HEAD headers, or
			// the final chunk marker of the Range error response.
			// Waiting for StateClosed also detects a handler that returns while
			// net/http remains stuck flushing after its deadline was cleared.
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				t.Fatal("server retained a connection while flushing buffered download data")
			}
		})
	}
}

func TestDownloadBufferedResponseSemantics(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "http2"}[h2], func(t *testing.T) {
			var connections atomic.Int32
			modtime := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			s := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				serveDownloadWithBudgets(w, r, "a.txt", modtime, strings.NewReader("abcdefghij"), time.Second, 80*time.Millisecond)
			}))
			s.EnableHTTP2 = h2
			s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					connections.Add(1)
				}
			}
			client := s.Client()
			client.Timeout = 3 * time.Second
			url := s.URL
			wantProto := 1
			if h2 {
				url = strings.Replace(url, "http:", "https:", 1)
				wantProto = 2
			}
			for _, tc := range []struct {
				name, method, rangeHeader, modifiedSince string
				status                                   int
				body, contentRange                       string
				length                                   int64
			}{
				{name: "short_get", method: http.MethodGet, status: http.StatusOK, body: "abcdefghij", length: 10},
				{name: "range", method: http.MethodGet, rangeHeader: "bytes=2-4", status: http.StatusPartialContent, body: "cde", contentRange: "bytes 2-4/10", length: 3},
				{name: "head", method: http.MethodHead, status: http.StatusOK, length: 10},
				{name: "head_range", method: http.MethodHead, rangeHeader: "bytes=2-4", status: http.StatusPartialContent, contentRange: "bytes 2-4/10", length: 3},
				{name: "not_modified", method: http.MethodGet, modifiedSince: modtime.Format(http.TimeFormat), status: http.StatusNotModified, length: -1},
			} {
				t.Run(tc.name, func(t *testing.T) {
					req, err := http.NewRequest(tc.method, url, nil)
					if err != nil {
						t.Fatal(err)
					}
					req.Header.Set("Range", tc.rangeHeader)
					req.Header.Set("If-Modified-Since", tc.modifiedSince)
					res, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					defer res.Body.Close()
					body, err := io.ReadAll(res.Body)
					if err != nil {
						t.Fatal(err)
					}
					if res.StatusCode != tc.status || res.ProtoMajor != wantProto || string(body) != tc.body || (tc.length >= 0 && res.ContentLength != tc.length) || res.Header.Get("Content-Range") != tc.contentRange {
						t.Fatalf("unexpected response: status=%d protocol=%s body=%q length=%d range=%q", res.StatusCode, res.Proto, body, res.ContentLength, res.Header.Get("Content-Range"))
					}
					if tc.name == "short_get" {
						// net/http must retire the completed response's deadline so
						// that later requests can still use this connection.
						time.Sleep(120 * time.Millisecond)
					}
				})
			}
			if got := connections.Load(); got != 1 {
				t.Fatalf("completed download did not preserve connection reuse: %d connections", got)
			}
		})
	}
}

type downloadPacedReader struct {
	*bytes.Reader
}

func (r downloadPacedReader) Read(p []byte) (int, error) {
	time.Sleep(50 * time.Millisecond)
	return r.Reader.Read(p)
}

func TestDownloadProgressRenewsWriteDeadline(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "http2"}[h2], func(t *testing.T) {
			const idle = 200 * time.Millisecond
			payload := bytes.Repeat([]byte("x"), 8*32<<10)
			s := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				serveDownloadWithBudgets(w, r, "large.bin", time.Time{}, downloadPacedReader{bytes.NewReader(payload)}, 3*time.Second, idle)
			}))
			s.EnableHTTP2 = h2
			client := s.Client()
			url := s.URL
			if h2 {
				url = strings.Replace(url, "http:", "https:", 1)
			}
			client.Timeout = 5 * time.Second
			start := time.Now()
			res, err := client.Get(url)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			got, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			wantProto := 1
			if h2 {
				wantProto = 2
			}
			if res.StatusCode != http.StatusOK || res.ProtoMajor != wantProto || !bytes.Equal(payload, got) {
				t.Fatalf("incorrect download: status=%d protocol=%s bytes=%d", res.StatusCode, res.Proto, len(got))
			}
			if elapsed := time.Since(start); elapsed <= idle {
				t.Fatalf("download duration %v did not exceed the idle budget %v", elapsed, idle)
			}
		})
	}
}

func TestArchiveStreamDeadlines(t *testing.T) {
	for _, mode := range []string{"idle", "hard"} {
		t.Run(mode, func(t *testing.T) {
			serverConn, client := net.Pipe()
			defer func() { _ = client.Close() }()
			result := make(chan error, 1)
			hard, idle := time.Second, 80*time.Millisecond
			if mode == "hard" {
				hard, idle = idle, hard
			}
			s := &httptest.Server{Listener: &downloadPipeListener{conn: serverConn, closed: make(chan struct{})},
				Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					result <- streamWithBudgets(w, r, func(_ context.Context, dst io.Writer) error {
						_, err := dst.Write(make([]byte, 1<<16))
						return err
					}, hard, idle)
				})}}
			s.Start()
			defer s.Close()
			if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-result:
				if err == nil {
					t.Fatal("blocked write succeeded")
				}
			case <-time.After(700 * time.Millisecond):
				_ = client.Close()
				t.Fatal("stream deadline ignored")
			}
		})
	}
}
