package httpapi

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/time/rate"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/shares"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/users"
	"github.com/yaretsuo/gocloudengine/internal/web"
)

// Deps is the complete HTTP surface. It is assembled by the composition root
// and by integration tests, so the production routes are exercised verbatim.
type Deps struct {
	Log           *slog.Logger
	DB            *sql.DB
	Storage       storage.Storage
	Issuer        *auth.TokenIssuer
	AuthHandler   *auth.Handler
	UserHandler   *users.Handler
	FilesHandler  *files.Handler
	SharesHandler *shares.Handler
	WebHandler    *web.Handler
	TrustProxy    bool
	UploadReady   func(context.Context) error
}

func NewRouter(d Deps) http.Handler {
	r := chi.NewRouter()
	r.Use(
		httpx.RequestID,
		httpx.RealIP(d.TrustProxy),
		httpx.RequestLogger(d.Log),
		httpx.Recoverer,
		httpx.SecurityHeaders,
	)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Get("/readyz", readyzHandler(d.DB, d.Storage, d.UploadReady))

	// Server-rendered web UI. The main page itself is public; the client checks
	// the token in localStorage and redirects to /login when absent. All data
	// API calls under /api/v1 remain behind RequireAuth.
	r.Get("/", d.WebHandler.Index)
	r.Get("/login", d.WebHandler.Login)
	r.Get("/settings/2fa", d.WebHandler.Setup)
	r.Mount("/static", http.FileServer(http.FS(web.StaticFS)))

	// Public share links: the opaque token is the capability, no auth header.
	r.Get("/s/{token}", d.SharesHandler.PublicDownload)
	r.Head("/s/{token}", d.SharesHandler.PublicDownload)

	r.Route("/api/v1", func(r chi.Router) {
		// Brute-force protection: five requests per minute per IP. A separate
		// bucket keeps the enrollment flow from starving login attempts.
		loginLimit := httpx.RateLimit(rate.Every(12*time.Second), 5)
		otpLimit := httpx.RateLimit(rate.Every(12*time.Second), 5)

		r.With(loginLimit).Post("/auth/login", d.AuthHandler.Login)
		r.Post("/auth/refresh", d.AuthHandler.Refresh)
		r.Post("/auth/logout", d.AuthHandler.Logout)

		r.Group(func(r chi.Router) {
			r.Use(httpx.RequireAuth(d.Issuer))
			r.Get("/me", d.UserHandler.Me)

			// Enrollment is session-bound: requiring a valid access token is
			// what prevents a password-only attacker from replacing the second
			// factor (the original bypass).
			r.With(otpLimit).Post("/auth/otp/setup", d.AuthHandler.SetupOTP)
			r.With(otpLimit).Post("/auth/otp/confirm", d.AuthHandler.ConfirmOTP)

			r.Post("/files", d.FilesHandler.Upload)
			r.Get("/files", d.FilesHandler.List)
			r.Get("/files/{id}", d.FilesHandler.Get)
			r.Get("/files/{id}/content", d.FilesHandler.Download)
			r.Patch("/files/{id}", d.FilesHandler.Update)
			r.Delete("/files/{id}", d.FilesHandler.Delete)

			r.Post("/files/{id}/shares", d.SharesHandler.Create)
			r.Delete("/shares/{id}", d.SharesHandler.Revoke)

			r.Post("/folders", d.FilesHandler.CreateFolder)
			r.Get("/folders", d.FilesHandler.ListFolders)
			r.Get("/folders/{id}", d.FilesHandler.GetFolder)
			r.Patch("/folders/{id}", d.FilesHandler.UpdateFolder)
			r.Delete("/folders/{id}", d.FilesHandler.DeleteFolder)
		})
	})

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, apperr.NotFound("resource not found"))
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, apperr.New(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"))
	})

	return r
}

func readyzHandler(db *sql.DB, store storage.Storage, uploadReady ...func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()

		if err := db.PingContext(ctx); err != nil {
			httpx.LoggerFrom(r.Context()).Warn("readiness: database unavailable", "error", err)
			httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "unavailable", "reason": "database",
			})
			return
		}
		if len(uploadReady) > 0 && uploadReady[0] != nil {
			if err := uploadReady[0](ctx); err != nil {
				httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "reason": "upload_primary"})
				return
			}
		}
		if err := store.Health(ctx); err != nil {
			httpx.LoggerFrom(r.Context()).Warn("readiness: storage unavailable", "error", err)
			httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "unavailable", "reason": "storage",
			})
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}
