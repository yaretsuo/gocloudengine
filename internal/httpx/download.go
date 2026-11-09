package httpx

import (
	"errors"
	"io"
	"net/http"
	"time"
)

// Download has a generous total budget and a separate per-write idle budget.
// A blocked network Write is interrupted by ResponseController on HTTP/1 and HTTP/2.
const (
	downloadHardTimeout      = 12 * time.Hour
	downloadWriteIdleTimeout = 30 * time.Second
)

type deadlineWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
	hard       time.Time
	idle       time.Duration
}

func (w *deadlineWriter) Write(p []byte) (int, error) {
	deadline := time.Now().Add(w.idle)
	if deadline.After(w.hard) {
		deadline = w.hard
	}
	if !time.Now().Before(deadline) {
		return 0, http.ErrHandlerTimeout
	}
	if err := w.controller.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	return w.ResponseWriter.Write(p)
}

func (w *deadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ServeDownload keeps ServeContent's Range, HEAD and conditional semantics.
// The caller owns body and closes it only after ServeDownload returns.
// HEAD and Range may seek. Network deadlines bound blocked writes; request
// cancellation cannot interrupt an in-progress local filesystem Read.
// The acquisition context may expire without invalidating the reader.
func ServeDownload(w http.ResponseWriter, r *http.Request, name string, modtime time.Time, body io.ReadSeeker) {
	serveDownloadWithBudgets(w, r, name, modtime, body, downloadHardTimeout, downloadWriteIdleTimeout)
}

func serveDownloadWithBudgets(w http.ResponseWriter, r *http.Request, name string, modtime time.Time, body io.ReadSeeker, hard, idle time.Duration) {
	end := time.Now().Add(hard)
	writer := &deadlineWriter{ResponseWriter: w, controller: http.NewResponseController(w), hard: end, idle: idle}
	http.ServeContent(writer, r, name, modtime, body)

	// ServeContent can leave a short response or the final fragment buffered in
	// net/http. Flush it under a deadline. HEAD and conditional
	// responses also need a deadline for sending their headers, without a body.
	deadline := time.Now().Add(idle)
	if deadline.After(end) {
		deadline = end
	}
	if err := writer.controller.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	_ = writer.controller.Flush()
	// net/http still sends final framing after the handler returns (for
	// example, the last chunk of a Range error). Let it clear the deadline
	// after finalizing the response instead of clearing it here.
}
