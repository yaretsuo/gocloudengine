package httpapi

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/time/rate"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/diagnostics"
	"github.com/yaretsuo/gocloudengine/internal/downloads"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/media"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/shares"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
	"github.com/yaretsuo/gocloudengine/internal/users"
	"github.com/yaretsuo/gocloudengine/internal/web"
)

// Deps is the complete HTTP surface. It is assembled by the composition root
// and by integration tests, so the production routes are exercised verbatim.
type Deps struct {
	Log               *slog.Logger
	DB                *sql.DB
	Storage           storage.Storage
	Issuer            *auth.TokenIssuer
	AuthHandler       *auth.Handler
	Confirmations     *administration.Confirmations
	Statistics        administration.StatisticsOptions
	DefaultQuota      int64
	UserHandler       *users.Handler
	FilesHandler      *files.Handler
	SharesHandler     *shares.Handler
	WebHandler        *web.Handler
	TrustProxy        bool
	TrustedProxies    []netip.Prefix
	RequireReady      bool
	RequireTLSIngress bool
	Metrics           *diagnostics.Metrics
	UploadReady       func(context.Context) error
	UploadSessions    *upload.Sessions
	Installation      *web.Installation
	PublicHost        string
}

func NewRouter(d Deps) http.Handler {
	if d.DB != nil && d.Issuer != nil {
		d.Issuer = d.Issuer.WithSessionValidation(d.DB)
	}
	r := chi.NewRouter()
	r.Use(
		httpx.RequestID,
		httpx.RealIP(d.TrustProxy, d.TrustedProxies...),
		httpx.RequestLogger(d.Log),
		httpx.Recoverer,
		httpx.SecurityHeaders,
	)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/v1/me/api-keys") || r.URL.Path == "/api/v1/admin/runtime-sample" || r.URL.Path == "/api/v1/auth/password/change" {
				w.Header().Set("Cache-Control", "no-store")
			}
			next.ServeHTTP(w, r)
		})
	})
	if d.Metrics != nil {
		r.Use(d.Metrics.Middleware)
	}
	r.Use(httpx.GuardKeyBodies)
	if d.UploadSessions != nil {
		r.Use(d.UploadSessions.GuardBodyAdmission)
	}
	if d.RequireTLSIngress {
		r.Use(httpx.RequireTLSIngress)
	}
	if d.PublicHost != "" {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/healthz" && r.URL.Path != "/readyz" && !strings.EqualFold(r.Host, d.PublicHost) {
					http.Error(w, "Unexpected host. Open the configured GoCloudEngine URL.\n"+
						"Check GCE_PORT for the Docker host port and GCE_PUBLIC_URL for the exact browser origin (scheme, host and port).\n"+
						"After changes, run docker compose up -d.", http.StatusMisdirectedRequest)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
	}
	r.Use(httpx.PersonalKeys(r, d.DB))
	if d.RequireReady {
		r.Use(readinessGate(func(ctx context.Context) error { return checkReady(ctx, d.DB, d.Storage, d.UploadReady) }))
	}

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Get("/readyz", readyzHandler(d.DB, d.Storage, d.UploadReady))
	if d.Metrics != nil {
		r.Get("/metrics", d.Metrics.ServeHTTP)
	}

	// The public web shell loads its same-origin session and redirects to
	// /login when absent. Data routes require bearer authentication.
	// Enumerate shell routes so API and capability errors retain their contracts.
	const objectID = "{id:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}}"
	index := d.WebHandler.Index
	if d.Installation != nil {
		index = d.Installation.Entry(index)
	}
	r.Get("/", index)
	for _, path := range []string{"/files", "/folders/" + objectID, "/files/" + objectID, "/trash", "/shares", "/starred"} {
		r.Get(path, d.WebHandler.Index)
	}
	for _, path := range []string{"/admin", "/admin/users", "/admin/storage", "/admin/security", "/admin/audit"} {
		r.Get(path, d.WebHandler.Admin)
	}
	login := d.WebHandler.Login
	if d.Installation != nil {
		login = d.Installation.Entry(login)
		r.Get("/setup", d.Installation.ServeHTTP)
		r.With(httpx.RateLimit(rate.Every(12*time.Second), 5)).Post("/setup", d.Installation.ServeHTTP)
	}
	r.Get("/login", login)
	r.Get("/settings/2fa", d.WebHandler.Setup)
	r.Mount("/static", http.FileServer(http.FS(web.StaticFS)))

	// Public share links: the opaque token is the capability, no auth header.
	publicDownload := d.SharesHandler.PublicDownload(d.WebHandler.ShareUnavailable, d.WebHandler.ShareDownload)
	r.Get("/s/{token}", publicDownload)
	r.Head("/s/{token}", publicDownload)
	native := downloads.NewHandler(d.Issuer, d.FilesHandler)
	native.EnableArchives(d.DB, d.Storage)
	r.Get("/dl/archives/{ticket}", native.RedeemArchive)
	r.Head("/dl/archives/{ticket}", native.RedeemArchive)
	r.Get("/dl/{id}/{ticket}", native.Redeem)
	r.Head("/dl/{id}/{ticket}", native.Redeem)

	r.Route("/api/v1", func(r chi.Router) {
		// Brute-force protection: five requests per minute per IP. A separate
		// bucket keeps the enrollment flow from starving login attempts.
		loginLimit := httpx.RateLimit(rate.Every(12*time.Second), 5)
		otpLimit := httpx.RateLimit(rate.Every(12*time.Second), 5)
		passwordIPLimit := httpx.RateLimit(rate.Every(12*time.Second), 5)
		passwordAccountLimit := httpx.NewRateLimiter(rate.Every(12*time.Second), 5)

		r.With(loginLimit).Post("/auth/login", d.AuthHandler.Login)
		r.With(loginLimit).Post("/auth/password/complete", d.AuthHandler.CompletePasswordChange)
		r.Post("/auth/refresh", d.AuthHandler.Refresh)
		r.Post("/auth/logout", d.AuthHandler.Logout)

		var player *media.Handler
		if d.FilesHandler != nil && d.DB != nil {
			player = media.New(d.DB, d.FilesHandler.MediaSource(), d.RequireTLSIngress)
			r.Get("/media/{grant}", player.Serve)
			r.Head("/media/{grant}", player.Serve)
			r.Delete("/media/{grant}", player.Revoke)
		}
		r.Group(func(r chi.Router) {
			r.Use(httpx.RequireAuth(d.Issuer))
			if player != nil {
				r.Post("/files/{id}/media", player.Issue)
				r.Post("/files/{id}/versions/{vid}/media", player.Issue)
				r.Put("/media/{grant}", player.Renew)
			}
			r.Get("/me", d.UserHandler.Me)
			r.Get("/me/api-keys", d.AuthHandler.ListKeys)
			r.With(httpx.RateLimit(rate.Every(12*time.Second), 5), httpx.NewRateLimiter(rate.Every(12*time.Second), 5).AccountMiddleware).Post("/me/api-keys", d.AuthHandler.CreateKey)
			r.Delete("/me/api-keys/{id}", d.AuthHandler.RevokeKey)
			r.Patch("/me/preferences", d.UserHandler.UpdatePreferences)
			r.With(passwordIPLimit, passwordAccountLimit.AccountMiddleware).
				Post("/auth/password/change", d.AuthHandler.ChangePassword)
			if d.Confirmations != nil {
				r.Route("/admin", func(r chi.Router) {
					r.Use(httpx.RequireAdmin)
					r.With(otpLimit).Post("/reauth", d.Confirmations.ReauthHTTP)
					d.Confirmations.AccountRoutes(r, d.DefaultQuota)
					options := d.Statistics
					if store, ok := d.Storage.(interface {
						Capacity() (resource.Capacity, error)
					}); ok && options.Capacity == nil {
						options.Capacity = store.Capacity
					}
					d.Confirmations.ReadRoutes(r, options)
				})
			}

			// Enrollment is session-bound: requiring a valid access token is
			// what prevents a password-only attacker from replacing the second
			// factor (the original bypass).
			r.With(otpLimit).Post("/auth/otp/setup", d.AuthHandler.SetupOTP)
			r.With(otpLimit).Post("/auth/otp/confirm", d.AuthHandler.ConfirmOTP)
			r.With(otpLimit).Post("/auth/otp/disable", d.AuthHandler.DisableOTP)

			r.Post("/files", d.FilesHandler.Upload)
			r.Get("/files", d.FilesHandler.List)
			r.Get("/files/upload-limits", d.FilesHandler.UploadLimits)
			if d.UploadSessions != nil {
				r.Route("/upload-sessions", d.UploadSessions.Routes)
			} else {
				disabled := func(w http.ResponseWriter, r *http.Request) {
					httpx.WriteError(w, r, files.UploadUnavailable())
				}
				r.Get("/upload-sessions", disabled)
				r.Post("/upload-sessions", disabled)
			}
			r.Get("/search", d.FilesHandler.Search)
			r.Get("/starred", d.FilesHandler.Starred)
			r.Patch("/starred", d.FilesHandler.SetStarred)
			r.Get("/trash", d.FilesHandler.Trash)
			r.Get("/trash/purge-status", d.FilesHandler.TrashPurgeStatus)
			r.Post("/trash/purge", d.FilesHandler.PurgeTrash)
			r.Post("/trash/empty", d.FilesHandler.EmptyTrash)
			r.Post("/trash/{kind}/{id}/restore", d.FilesHandler.Restore)
			r.Get("/files/{id}", d.FilesHandler.Get)
			r.Get("/files/{id}/content", d.FilesHandler.Download)
			r.Head("/files/{id}/content", d.FilesHandler.Download)
			r.Post("/files/{id}/download-ticket", native.Issue)
			r.Get("/files/{id}/versions", d.FilesHandler.Versions)
			r.Get("/files/{id}/versions/{vid}/content", d.FilesHandler.Download)
			r.Head("/files/{id}/versions/{vid}/content", d.FilesHandler.Download)
			r.Post("/files/{id}/versions/{vid}/download-ticket", native.Issue)
			r.Post("/files/{id}/versions/{vid}/restore", d.FilesHandler.ChangeVersion)
			r.Delete("/files/{id}/versions/{vid}", d.FilesHandler.ChangeVersion)
			r.Post("/archives/download-ticket", native.IssueArchive)
			r.Patch("/files/{id}", d.FilesHandler.Update)
			r.Delete("/files/{id}", d.FilesHandler.Delete)

			r.Post("/files/{id}/copy", d.FilesHandler.Copy)
			r.Post("/files/{id}/shares", d.SharesHandler.Create)
			r.Get("/shares", d.SharesHandler.List)
			r.Delete("/shares/{id}", d.SharesHandler.Revoke)

			r.Post("/folders", d.FilesHandler.CreateFolder)
			r.Get("/folders", d.FilesHandler.ListFolders)
			r.Get("/folders/{id}", d.FilesHandler.GetFolder)
			r.Get("/folders/{id}/path", d.FilesHandler.FolderPath)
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

		if err := checkReady(ctx, db, store, uploadReady...); err != nil {
			httpx.LoggerFrom(r.Context()).Warn("readiness unavailable", "error", err)
			httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func checkReady(ctx context.Context, db *sql.DB, store storage.Storage, uploadReady ...func(context.Context) error) error {
	if err := db.PingContext(ctx); err != nil {
		return err
	}
	if len(uploadReady) > 0 && uploadReady[0] != nil {
		if err := uploadReady[0](ctx); err != nil {
			return err
		}
	}
	return store.Health(ctx)
}

func readinessGate(check func(context.Context) error) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/healthz", "/readyz", "/metrics":
				next.ServeHTTP(w, r)
				return
			}
			// A valid administrator can inspect PostgreSQL readiness and pool
			// state while applications on the readiness gate are unavailable.
			if r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/overview" {
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			err := check(ctx)
			cancel()
			if err != nil {
				w.Header().Set("Retry-After", "3")
				httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
