package httpx

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// requestLogAttrs identifies a request without logging client-controlled URL
// paths, query strings or headers. Only the registered route template is safe:
// path parameters may contain credentials (for example /s/{token}). Before
// route matching, on a 404, or outside chi, use a fixed fallback instead.
func requestLogAttrs(r *http.Request) []any {
	return []any{
		"request_id", RequestIDFrom(r.Context()),
		"method", r.Method,
		"route", logRoute(r),
	}
}

func logRoute(r *http.Request) string {
	if ctx := chi.RouteContext(r.Context()); ctx != nil {
		if pattern := ctx.RoutePattern(); pattern != "" {
			return pattern
		}
	}
	return "<unmatched>"
}
