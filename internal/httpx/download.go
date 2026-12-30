package httpx

import (
	"context"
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

func (w *deadlineWriter) WriteHeader(status int) {
	if status >= 400 {
		// ServeContent clears Cache-Control on range errors. Keep the error
		// private and preserve Content-Range, but omit attachment metadata.
		h := w.Header()
		h.Set("Cache-Control", "private, no-store")
		h.Del("Content-Disposition")
		h.Del("X-Content-SHA256")
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *deadlineWriter) Write(p []byte) (int, error) {
	if err := w.arm(); err != nil {
		return 0, err
	}
	return w.ResponseWriter.Write(p)
}

func (w *deadlineWriter) arm() error {
	deadline := time.Now().Add(w.idle)
	if deadline.After(w.hard) {
		deadline = w.hard
	}
	if !time.Now().Before(deadline) {
		return http.ErrHandlerTimeout
	}
	if err := w.controller.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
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

// StreamDownload applies the native download deadlines to a non-seekable
// response. Flush the last buffered bytes before the caller releases capacity.
func StreamDownload(w http.ResponseWriter, r *http.Request, send func(context.Context, io.Writer) error) error {
	return streamWithBudgets(w, r, send, downloadHardTimeout, downloadWriteIdleTimeout)
}

func streamWithBudgets(w http.ResponseWriter, r *http.Request, send func(context.Context, io.Writer) error, hard, idle time.Duration) error {
	ctx, cancel := context.WithTimeout(r.Context(), hard)
	defer cancel()
	end, _ := ctx.Deadline()
	writer := &deadlineWriter{ResponseWriter: w, controller: http.NewResponseController(w), hard: end, idle: idle}
	if err := send(ctx, writer); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := writer.arm(); err != nil {
		return err
	}
	return writer.controller.Flush()
}
