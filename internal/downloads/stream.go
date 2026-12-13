package downloads

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

var errContent = errors.New("archive content verification failed")

// The central directory is the success marker. Never Close the ZIP on a
// failed entry, even if some data has already reached the client.
func (m *manifest) write(ctx context.Context, dst io.Writer) error {
	zw := zip.NewWriter(dst)
	buf := make([]byte, 64<<10)
	for _, e := range m.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		header := &zip.FileHeader{Name: e.Path, Method: zip.Store, Modified: time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)}
		out, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}
		if e.Kind == "folder" {
			continue
		}
		err = writeEntry(ctx, out, e, buf)
		closeErr := e.reader.Close()
		e.reader = nil
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return zw.Close()
}

func writeEntry(ctx context.Context, out io.Writer, e *entry, buf []byte) error {
	hash := sha256.New()
	left := e.Size
	if left < 0 {
		return errContent
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Probe at most one byte past the expected end. Add only when it fits.
		limit := len(buf)
		if left < int64(limit) {
			limit = int(left) + 1
		}
		n, readErr := e.reader.Read(buf[:limit])
		if err := ctx.Err(); err != nil {
			return err
		}
		if int64(n) > left {
			return errContent
		}
		if n > 0 {
			left -= int64(n)
			hash.Write(buf[:n])
			if written, err := out.Write(buf[:n]); err != nil {
				return err
			} else if written != n {
				return io.ErrShortWrite
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
		if n == 0 {
			return io.ErrNoProgress
		}
	}
	if left != 0 || !bytes.Equal(hash.Sum(nil), e.Digest) {
		return errContent
	}
	return nil
}

type archiveWriter struct {
	ctx     context.Context
	dst     io.Writer
	started bool
}

func (w *archiveWriter) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	w.started = true
	return w.dst.Write(b)
}

func serveArchive(w http.ResponseWriter, r *http.Request, m *manifest) {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+archiveName+`"`)
	body := &archiveWriter{}
	err := httpx.StreamDownload(w, r, func(ctx context.Context, out io.Writer) error {
		body.ctx, body.dst = ctx, out
		return m.write(ctx, body)
	})
	if err == nil {
		return
	}
	if !body.started {
		w.Header().Del("Content-Disposition")
		w.Header().Del("Content-Type")
		if r.Context().Err() != nil {
			err = r.Context().Err()
		} else if !errors.Is(err, context.DeadlineExceeded) {
			err = integrityError()
		}
		archiveError(w, r, err)
		return
	}
	category := "io"
	switch {
	case errors.Is(err, errContent):
		category = "integrity"
	case errors.Is(err, context.Canceled):
		category = "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, http.ErrHandlerTimeout):
		category = "deadline"
	}
	httpx.LoggerFrom(r.Context()).Warn("archive stream aborted", "category", category)
	panic(http.ErrAbortHandler)
}
