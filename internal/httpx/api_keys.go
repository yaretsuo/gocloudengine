package httpx

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

// Exact method and chi pattern only. Unlisted routes, including future ones,
// never accept a personal credential, regardless of the account's role.
var keyRoutes = map[string]apikey.Mask{
	"GET /files":                               apikey.Read,
	"GET /files/{id}":                          apikey.Read,
	"GET /folders":                             apikey.Read,
	"GET /folders/{id}":                        apikey.Read,
	"GET /folders/{id}/path":                   apikey.Read,
	"GET /search":                              apikey.Read,
	"GET /starred":                             apikey.Read,
	"GET /trash":                               apikey.Read,
	"GET /trash/purge-status":                  apikey.Read,
	"GET /files/{id}/versions":                 apikey.Read,
	"GET /files/{id}/content":                  apikey.Read,
	"HEAD /files/{id}/content":                 apikey.Read,
	"GET /files/{id}/versions/{vid}/content":   apikey.Read,
	"HEAD /files/{id}/versions/{vid}/content":  apikey.Read,
	"POST /folders":                            apikey.Write,
	"PATCH /files/{id}":                        apikey.Write,
	"PATCH /folders/{id}":                      apikey.Write,
	"PATCH /starred":                           apikey.Write,
	"DELETE /files/{id}":                       apikey.Delete,
	"DELETE /folders/{id}":                     apikey.Delete,
	"DELETE /files/{id}/versions/{vid}":        apikey.Delete,
	"POST /trash/purge":                        apikey.Delete,
	"POST /files/{id}/copy":                    apikey.Read | apikey.Write,
	"POST /files/{id}/versions/{vid}/restore":  apikey.Read | apikey.Write,
	"POST /trash/{kind}/{id}/restore":          apikey.Read | apikey.Write,
	"GET /files/upload-limits":                 apikey.Upload,
	"POST /files":                              apikey.Upload,
	"POST /upload-sessions/":                   apikey.Upload,
	"GET /upload-sessions/":                    apikey.Upload,
	"GET /upload-sessions":                     apikey.Upload,
	"POST /upload-sessions":                    apikey.Upload,
	"GET /upload-sessions/requests/{id}":       apikey.Upload,
	"GET /upload-sessions/{id}":                apikey.Upload,
	"DELETE /upload-sessions/{id}":             apikey.Upload,
	"PUT /upload-sessions/{id}/parts/{offset}": apikey.Upload,
	"POST /upload-sessions/{id}/finalize":      apikey.Upload,
}

// GuardKeyBodies bounds the HTTP/1 drain even when authentication or rate
// limiting rejects a request before any handler reads its body. Install it
// before the more specific resumable, multipart and JSON deadlines.
func GuardKeyBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 1 && r.ContentLength != 0 &&
			(strings.HasPrefix(r.URL.Path, "/api/v1/me/api-keys") ||
				len(r.Header.Values("Authorization")) > 1 || strings.HasPrefix(bearerToken(r), "gce_pat_")) {
			err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(jsonReadTimeout))
			if err != nil && !errors.Is(err, http.ErrNotSupported) {
				r.Close = true
				w.Header().Set("Connection", "close")
				WriteError(w, r, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// PersonalKeys authenticates personal credentials and enforces the route allowlist.
func PersonalKeys(router chi.Router, db *sql.DB) func(http.Handler) http.Handler {
	ip, key, owner := NewRateLimiter(40, 80), NewRateLimiter(10, 20), NewRateLimiter(20, 40)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(r.Header.Values("Authorization")) > 1 {
				WriteError(w, r, apperr.Unauthorized("ambiguous authorization"))
				return
			}
			raw := bearerToken(r)
			if !strings.HasPrefix(raw, "gce_pat_") {
				next.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			limited := func() {
				w.Header().Set("Retry-After", "1")
				WriteError(w, r, apperr.New(429, "rate_limited", "too many requests"))
			}
			if !ip.Allow(clientKey(r)) {
				limited()
				return
			}
			path := r.URL.RawPath
			if path == "" {
				path = r.URL.Path
			}
			pattern, api := strings.CutPrefix(router.Find(chi.NewRouteContext(), r.Method, path), "/api/v1")
			required := keyRoutes[r.Method+" "+pattern]
			if !api || required == 0 {
				WriteError(w, r, apikey.Denied())
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			p, err := apikey.Verify(ctx, db, raw)
			cancel()
			if err != nil {
				w.Header().Set("WWW-Authenticate", "Bearer")
				WriteError(w, r, err)
				return
			}
			if identity, ok := r.Context().Value(accessIdentityKey).(*accessIdentity); ok {
				identity.userID = p.Owner
				identity.keyID = p.ID
			}
			if !key.Allow(p.ID.String()) || !owner.Allow(p.Owner.String()) {
				limited()
				return
			}
			if !p.Permissions.Allows(required) {
				WriteError(w, r, apikey.Denied())
				return
			}
			r.Header.Del("Authorization")
			next.ServeHTTP(w, r.WithContext(apikey.With(r.Context(), p)))
		})
	}
}
