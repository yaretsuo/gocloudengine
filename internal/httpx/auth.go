package httpx

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

type AccessVerifier interface {
	VerifyAccess(ctx context.Context, raw string) (uuid.UUID, error)
}

// RequireAuth validates the Bearer access token and stores the user id in the
// request context. All owner-scoped handlers rely on it.
func RequireAuth(verifier AccessVerifier) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw := bearerToken(r)
			if raw == "" {
				w.Header().Set("WWW-Authenticate", "Bearer")
				WriteError(w, r, apperr.Unauthorized("missing bearer token"))
				return
			}
			userID, err := verifier.VerifyAccess(r.Context(), raw)
			if err != nil {
				w.Header().Set("WWW-Authenticate", "Bearer")
				WriteError(w, r, apperr.Unauthorized("invalid or expired access token"))
				return
			}
			if identity, ok := r.Context().Value(accessIdentityKey).(*accessIdentity); ok {
				identity.userID = userID
			}
			next.ServeHTTP(w, r.WithContext(WithUserID(r.Context(), userID)))
		})
	}
}

func bearerToken(r *http.Request) string {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return parts[1]
}
