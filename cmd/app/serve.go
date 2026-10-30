package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/shares"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/users"
	"github.com/yaretsuo/gocloudengine/internal/web"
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

	router := httpapi.NewRouter(httpapi.Deps{
		Log:           log,
		DB:            db,
		Storage:       store,
		Issuer:        issuer,
		AuthHandler:   auth.NewHandler(authSvc),
		UserHandler:   users.NewHandler(userSvc),
		FilesHandler:  files.NewHandler(fileSvc, cfg.MaxUploadBytes),
		SharesHandler: shares.NewHandler(shareSvc),
		WebHandler:    web.NewHandler(authSvc),
		TrustProxy:    cfg.TrustProxy,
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
