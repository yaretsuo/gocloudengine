package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const jsonReadTimeout = 15 * time.Second

// JSON writes a JSON response. The payload is marshaled before the header is
// sent, so a marshal failure cannot produce a truncated successful response.
func JSON(w http.ResponseWriter, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		LoggerFrom(context.Background()).Error("marshal response", "error", err)
		http.Error(w, `{"error":{"code":"internal_error","message":"internal error"}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

func NoContent(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

// WriteError maps an application error to its HTTP representation. Unknown
// errors become a generic 500 and are logged; internal details never leak.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apperr.Error
	status, code, message := http.StatusInternalServerError, "internal_error", "internal error"
	if errors.As(err, &ae) {
		status, code, message = ae.Status, ae.Code, ae.Message
	} else if errors.Is(err, context.DeadlineExceeded) {
		status, code, message = http.StatusGatewayTimeout, "deadline_exceeded", "request deadline exceeded"
	} else if errors.Is(err, context.Canceled) {
		status, code, message = http.StatusRequestTimeout, "request_cancelled", "request cancelled"
	}
	if status >= http.StatusInternalServerError && status != http.StatusGatewayTimeout {
		attrs := append(requestLogAttrs(r), "error", err)
		LoggerFrom(r.Context()).Error("request failed", attrs...)
	}
	JSON(w, status, errorEnvelope{Error: errorBody{Code: code, Message: message}})
}

// DecodeJSON decodes exactly one JSON object with a hard body limit.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	return decodeJSONWithTimeout(w, r, dst, limit, jsonReadTimeout)
}

func decodeJSONWithTimeout(w http.ResponseWriter, r *http.Request, dst any, limit int64, timeout time.Duration) (decodeErr error) {
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(timeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	defer func() {
		// net/http may still drain unread HTTP/1 request bytes while writing
		// an error response. Keep the deadline until that drain finishes.
		if decodeErr == nil {
			_ = controller.SetReadDeadline(time.Time{})
		}
	}()
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return apperr.PayloadTooLarge("request body too large")
		}
		if readTimedOut(err) {
			return apperr.New(http.StatusRequestTimeout, "request_timeout", "request body timed out")
		}
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		if errors.Is(err, io.EOF) {
			return apperr.Validation("request body is required")
		}
		return apperr.Validation("invalid JSON body")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if readTimedOut(err) {
			return apperr.New(http.StatusRequestTimeout, "request_timeout", "request body timed out")
		}
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		return apperr.Validation("request body must contain a single JSON object")
	}
	return nil
}

func readTimedOut(err error) bool {
	var netErr net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}
