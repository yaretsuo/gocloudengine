package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/shares"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func runServe(args []string) error {
	fs := newFlagSet("serve")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("serve: unexpected arguments: %v", fs.Args())
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if len(cfg.JWTSecret) < 32 {
		return errors.New("JWT_SECRET must be at least 32 bytes")
	}

	log := newLogger(cfg)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	openCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	db, err := database.Open(openCtx, cfg.DatabaseURL)
	cancel()
	if err != nil {
		return err
	}
	defer db.Close()

	store, err := storage.NewLocal(cfg.StorageRoot)
	if err != nil {
		return err
	}
	defer store.Close()

	tx := database.NewTransactor(db)
	userStore := users.NewPostgresStore(db)
	tokenStore := auth.NewPostgresTokenStore(db)
	issuer := auth.NewTokenIssuer(cfg.JWTSecret, cfg.AccessTokenTTL)

	userSvc := users.NewService(userStore, cfg.DefaultQuota)
	authSvc := auth.NewService(userStore, tokenStore, tx, issuer, cfg.RefreshTokenTTL)
	fileSvc := files.NewService(files.NewPostgresRepository(db), tx, store, cfg.MaxUploadBytes, log)
	shareSvc := shares.NewService(shares.NewPostgresRepository(db), fileSvc, cfg.PublicURL)
	maintenanceSvc := maintenance.New(maintenance.NewPostgresStore(db), tx, store, tokenStore, cfg.TrashRetention, log)
	go maintenanceSvc.Run(ctx, cfg.JanitorInterval)

	router := newRouter(routerDeps{
		log:           log,
		db:            db,
		storage:       store,
		issuer:        issuer,
		authHandler:   auth.NewHandler(authSvc),
		userHandler:   users.NewHandler(userSvc),
		filesHandler:  files.NewHandler(fileSvc, cfg.MaxUploadBytes),
		sharesHandler: shares.NewHandler(shareSvc),
		trustProxy:    cfg.TrustProxy,
	})

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		// No WriteTimeout: it would abort large downloads. Uploads are bounded
		// by MaxBytesReader and client/context cancellation.
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("server listening", "addr", cfg.Addr)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}

	log.Info("shutting down", "timeout", cfg.ShutdownTimeout)
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	log.Info("stopped")
	return nil
}

func newLogger(cfg config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}

type routerDeps struct {
	log           *slog.Logger
	db            *sql.DB
	storage       storage.Storage
	issuer        *auth.TokenIssuer
	authHandler   *auth.Handler
	userHandler   *users.Handler
	filesHandler  *files.Handler
	sharesHandler *shares.Handler
	trustProxy    bool
}

func newRouter(d routerDeps) http.Handler {
	r := chi.NewRouter()
	r.Use(
		httpx.RequestID,
		httpx.RealIP(d.trustProxy),
		httpx.RequestLogger(d.log),
		httpx.Recoverer,
		httpx.SecurityHeaders,
	)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Get("/readyz", readyzHandler(d.db, d.storage))

	// Public share links: the opaque token is the capability, no auth header.
	r.Get("/s/{token}", d.sharesHandler.PublicDownload)
	r.Head("/s/{token}", d.sharesHandler.PublicDownload)

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/login", d.authHandler.Login)
		r.Post("/auth/refresh", d.authHandler.Refresh)
		r.Post("/auth/logout", d.authHandler.Logout)

		r.Group(func(r chi.Router) {
			r.Use(httpx.RequireAuth(d.issuer))
			r.Get("/me", d.userHandler.Me)

			r.Post("/files", d.filesHandler.Upload)
			r.Get("/files", d.filesHandler.List)
			r.Get("/files/{id}", d.filesHandler.Get)
			r.Get("/files/{id}/content", d.filesHandler.Download)
			r.Patch("/files/{id}", d.filesHandler.Update)
			r.Delete("/files/{id}", d.filesHandler.Delete)

			r.Post("/files/{id}/shares", d.sharesHandler.Create)
			r.Delete("/shares/{id}", d.sharesHandler.Revoke)

			r.Post("/folders", d.filesHandler.CreateFolder)
			r.Get("/folders", d.filesHandler.ListFolders)
			r.Get("/folders/{id}", d.filesHandler.GetFolder)
			r.Patch("/folders/{id}", d.filesHandler.UpdateFolder)
			r.Delete("/folders/{id}", d.filesHandler.DeleteFolder)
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

func readyzHandler(db *sql.DB, store storage.Storage) http.HandlerFunc {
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
