package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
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
	"github.com/yaretsuo/gocloudengine/internal/upload"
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runApplication(ctx, cfg, nil)
}

// A supplied listener lets integration tests exercise the production composition
// without a port-reservation race. Production passes nil and binds cfg.Addr.
func runApplication(ctx context.Context, cfg config.Config, listener net.Listener) error {
	log := newLogger(cfg)
	slog.SetDefault(log)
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

	var pipeline *upload.Pipeline
	var reconciler *maintenance.UploadReconciler
	if cfg.UploadEnabled {
		checkCtx, stopCheck := context.WithTimeout(ctx, cfg.UploadReconcile.SQLTimeout)
		err = upload.CheckReady(checkCtx, db)
		stopCheck()
		if err != nil {
			return err
		}
		journal, e := files.NewCapacityBoundUploadOperations(db, cfg.UploadJournalMaxBytes)
		if e != nil {
			return e
		}
		if len(cfg.UploadRechecks) > 0 {
			journal, e = journal.WithRecheckSchedule(cfg.UploadRechecks)
			if e != nil {
				return e
			}
		}
		pipeline, err = upload.NewPipeline(journal, journal, store, cfg.UploadPolicy)
		if err != nil {
			return err
		}
		reconciler, err = maintenance.NewUploadReconciler(db, journal, store, cfg.UploadReconcile, log)
		if err != nil {
			return err
		}
	}

	tx := database.NewTransactor(db)
	userStore := users.NewPostgresStore(db)
	tokenStore := auth.NewPostgresTokenStore(db)
	issuer := auth.NewTokenIssuer(cfg.JWTSecret, cfg.AccessTokenTTL)

	userSvc := users.NewService(userStore, cfg.DefaultQuota)
	authSvc := auth.NewService(userStore, tokenStore, tx, issuer, cfg.RefreshTokenTTL)
	fileSvc := files.NewService(files.NewPostgresRepository(db), tx, store, cfg.MaxUploadBytes, log)
	if pipeline != nil {
		fileSvc, err = fileSvc.WithUploader(pipeline)
		if err != nil {
			return err
		}
	}
	shareSvc := shares.NewService(shares.NewPostgresRepository(db), fileSvc, cfg.PublicURL)
	maintenanceSvc := maintenance.New(maintenance.NewPostgresStore(db), tx, store, tokenStore, cfg.TrashRetention, log)

	var uploadReady func(context.Context) error
	if cfg.UploadEnabled {
		uploadReady = func(ctx context.Context) error { return upload.CheckReady(ctx, db) }
	}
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
		UploadReady:   uploadReady,
	})

	if listener == nil {
		listener, err = net.Listen("tcp", cfg.Addr)
	}
	if err != nil {
		return fmt.Errorf("http listen: %w", err)
	}
	defer listener.Close()
	jobs := []func(context.Context){func(ctx context.Context) { maintenanceSvc.Run(ctx, cfg.JanitorInterval) }}
	if reconciler != nil {
		jobs = append(jobs, reconciler.Run)
	}
	jobs = append(jobs, func(ctx context.Context) {
		ticker := time.NewTicker(cfg.UploadMetricsInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if pipeline != nil {
					log.Info("upload metrics", "uploads", pipeline.Metrics(), "reconciler", reconciler.Metrics(), "journal_budget_bytes", cfg.UploadJournalMaxBytes)
				} else {
					log.Info("upload rollout gate", "enabled", false)
				}
			}
		}
	})
	stopAdmission := func() {
		if pipeline != nil {
			pipeline.StopAdmission()
		}
	}
	log.Info("server listening", "addr", listener.Addr().String(), "upload_protocol_enabled", cfg.UploadEnabled)
	return serveManaged(ctx, listener, router, jobs, stopAdmission, cfg.ShutdownTimeout, log)
}

func newLogger(cfg config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}
