package httpx

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

type AccessVerifier interface {
	VerifyAccess(ctx context.Context, raw string) (SessionIdentity, error)
}

// SessionIdentity is the identity established by access verification.
type SessionIdentity struct {
	UserID          uuid.UUID
	Role            string
	FamilyID        uuid.UUID
	SecurityVersion int64
	MFA             bool
	ValidUntil      time.Time
}

// SessionFrom returns the access identity established by RequireAuth.
func SessionFrom(ctx context.Context) (SessionIdentity, bool) {
	session, ok := ctx.Value(sessionIdentityKey).(SessionIdentity)
	return session, ok
}

// RequireAuth validates the Bearer session and stores its identity in context.
func RequireAuth(verifier AccessVerifier) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := apikey.From(r.Context()); ok {
				next.ServeHTTP(w, r)
				return
			}
			raw := bearerToken(r)
			if raw == "" {
				w.Header().Set("WWW-Authenticate", "Bearer")
				WriteError(w, r, apperr.Unauthorized("missing bearer token"))
				return
			}
			session, err := verifier.VerifyAccess(r.Context(), raw)
			if err != nil {
				w.Header().Set("WWW-Authenticate", "Bearer")
				WriteError(w, r, apperr.Unauthorized("invalid or expired access token"))
				return
			}
			if identity, ok := r.Context().Value(accessIdentityKey).(*accessIdentity); ok {
				identity.userID = session.UserID
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionIdentityKey, session)))
		})
	}
}

// RequireAdmin authorizes an administrative route after RequireAuth.
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		role := UserRole(r.Context())
		if role == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			WriteError(w, r, apperr.Unauthorized("authentication required"))
			return
		}
		if role != "admin" {
			WriteError(w, r, apperr.New(http.StatusForbidden, "forbidden", "administrator role required"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// UserRole returns the role from the verified session snapshot.
func UserRole(ctx context.Context) string {
	session, _ := SessionFrom(ctx)
	return session.Role
}

func bearerToken(r *http.Request) string {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return parts[1]
}

// MediaCookieName identifies the browser binding for native playback.
const MediaCookieName = "gce_media"

// SetMediaBinding limits the browser credential to native playback requests.
// A new sign-in removes any previous account's binding, even if logout failed.
func SetMediaBinding(w http.ResponseWriter, r *http.Request, value string, seconds int, secure bool) {
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Secure follows TLS ingress and request scheme to support local HTTP.
		Name: MediaCookieName, Value: value, HttpOnly: true,
		Secure: secure || r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		Path:   "/api/v1/media/", SameSite: http.SameSiteStrictMode, MaxAge: seconds,
	})
}
