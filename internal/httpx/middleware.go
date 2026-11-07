package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"runtime/debug"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

type ctxKey int

const (
	userIDKey ctxKey = iota
	requestIDKey
	loggerKey
	accessIdentityKey
)

type accessIdentity struct{ userID uuid.UUID }

func WithUserID(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, userIDKey, id)
}

// RequestID returns the request id assigned by the RequestID middleware.
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

// UserID returns the authenticated user id, if the request passed RequireAuth.
func UserID(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(userIDKey).(uuid.UUID)
	return id, ok
}

func LoggerFrom(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(loggerKey).(*slog.Logger); ok {
		return l
	}
	return slog.Default()
}

var (
	requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	xffSplitPattern  = regexp.MustCompile(`\s*,\s*`)
)

// RequestID attaches a request id to the context, response header and logs.
// A well-formed inbound X-Request-ID is reused; anything else is replaced.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !requestIDPattern.MatchString(id) {
			id = newRequestID()
		}
		w.Header().Set("X-Request-ID", id)
		ctx := context.WithValue(r.Context(), requestIDKey, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return hex.EncodeToString([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
	}
	return hex.EncodeToString(b[:])
}

// RealIP rewrites RemoteAddr from proxy headers. It must only be enabled when
// the app is actually behind a trusted proxy.
func RealIP(trustProxy bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if !trustProxy {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ip := forwardedIP(r); ip != "" {
				r.RemoteAddr = ip
			}
			next.ServeHTTP(w, r)
		})
	}
}

func forwardedIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		for _, part := range xffSplitPattern.Split(xff, -1) {
			if net.ParseIP(part) != nil {
				return part
			}
		}
	}
	if ip := r.Header.Get("X-Real-IP"); net.ParseIP(ip) != nil {
		return ip
	}
	return ""
}

// RequestLogger writes one structured log line per request.
func RequestLogger(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			identity := &accessIdentity{}
			ctx := context.WithValue(context.WithValue(r.Context(), loggerKey, log), accessIdentityKey, identity)
			rec := &recorder{ResponseWriter: w}
			next.ServeHTTP(rec, r.WithContext(ctx))

			attrs := append(requestLogAttrs(r),
				"status", rec.statusCode(),
				"bytes", rec.bytes,
				"duration_ms", time.Since(start).Milliseconds(),
				"remote", r.RemoteAddr,
			)
			if identity.userID != uuid.Nil {
				attrs = append(attrs, "user_id", identity.userID.String())
			}

			switch {
			case logRoute(r) == "/healthz" || logRoute(r) == "/readyz":
				log.Debug("request", attrs...)
			case rec.statusCode() >= 500 && rec.statusCode() != http.StatusGatewayTimeout:
				log.Error("request", attrs...)
			default:
				log.Info("request", attrs...)
			}
		})
	}
}

// Recoverer turns a panic into a structured 500 unless the response has already
// started, in which case it only logs.
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if p == http.ErrAbortHandler {
				panic(p)
			}
			attrs := append(requestLogAttrs(r),
				"panic", p,
				"stack", string(debug.Stack()),
			)
			LoggerFrom(r.Context()).Error("panic recovered", attrs...)
			if rec, ok := w.(*recorder); ok && rec.wroteHeader {
				return
			}
			WriteError(w, r, apperr.Internal(fmt.Errorf("panic: %v", p)))
		}()
		next.ServeHTTP(w, r)
	})
}

// SecurityHeaders applies conservative defaults for a JSON/download API and
// the embedded web UI. The CSP forbids inline scripts, which is why the theme
// bootstrap lives in /static/js/theme-init.js.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy",
			"default-src 'self'; base-uri 'none'; object-src 'none'; "+
				"frame-ancestors 'none'; script-src 'self'; style-src 'self'; "+
				"img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; "+
				"frame-src 'self' blob:; form-action 'self'; worker-src 'self' blob:")
		next.ServeHTTP(w, r)
	})
}

type recorder struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

func (r *recorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recorder) statusCode() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}
