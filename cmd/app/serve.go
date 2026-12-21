package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/deployment"
	"github.com/yaretsuo/gocloudengine/internal/diagnostics"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/resource"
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
// without a port-reservation race. Production passes nil and binds the configured listener.
func runApplication(ctx context.Context, cfg config.Config, listener net.Listener) (resultErr error) {
	startedAt := time.Now()
	log := newLogger(cfg)
	slog.SetDefault(log)
	openCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	db, err := database.Open(openCtx, cfg.DatabaseURL)
	cancel()
	if err != nil {
		return err
	}
	defer db.Close()
	if cfg.DBMaxOpen > 0 {
		db.SetMaxOpenConns(cfg.DBMaxOpen)
		db.SetMaxIdleConns(cfg.DBMaxIdle)
	}
	if cfg.Production || cfg.OCI {
		checkCtx, stopCheck := context.WithTimeout(ctx, 5*time.Second)
		err = database.CheckRuntimeRole(checkCtx, db)
		stopCheck()
		if err != nil {
			return err
		}
	}
	schemaCtx, stopSchema := context.WithTimeout(ctx, 5*time.Second)
	err = upload.CheckReady(schemaCtx, db)
	stopSchema()
	if err != nil {
		return err
	}

	var installation *web.Installation
	var publicHost string
	if cfg.OCI {
		lock, err := deployment.LockWriters(cfg.StorageRoot)
		if err != nil {
			return err
		}
		defer func() {
			if err := lock.Close(); err != nil {
				log.Warn("close deployment storage lock", "error", err)
			}
		}()
		check, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err = administration.InstallationPending(check, db)
		cancel()
		if err != nil {
			return fmt.Errorf("check installation state: %w", err)
		}
		base, err := url.Parse(cfg.PublicURL)
		if err != nil {
			return err
		}
		publicHost = base.Host
	}

	store, err := storage.NewLocal(cfg.StorageRoot)
	if err != nil {
		return err
	}
	defer store.Close()
	limits := cfg.Resources
	// Programmatic integration fixtures predate resource configuration. Load()
	// always validates explicit limits for deployed processes.
	if limits.Uploads == 0 {
		limits = resource.Defaults()
	}
	budget, err := resource.NewUploadBudget(limits, 0, store.Capacity)
	if err != nil {
		return err
	}
	passwordPool, err := resource.NewPool(limits.ArgonSlots, limits.ArgonQueue)
	if err != nil {
		return err
	}

	journal := files.NewUploadOperations(db)
	var pipeline *upload.Pipeline
	var sessions *upload.Sessions
	var reconciler *maintenance.UploadReconciler
	if cfg.UploadEnabled {
		if err := store.CheckUploadFilesystem(); err != nil {
			return fmt.Errorf("upload storage readiness: %w", err)
		}
		var e error
		journal, e = files.NewCapacityBoundUploadOperations(db, cfg.UploadJournalMaxBytes)
		if e != nil {
			return e
		}
		journal = journal.WithFileLimit(limits.Files).WithDiskLimits(limits, store.Capacity)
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
		pipeline = pipeline.WithResources(budget)
		sessionPolicy := cfg.UploadSessions
		if sessionPolicy.ChunkBytes == 0 {
			sessionPolicy = upload.DefaultSessionPolicy()
		}
		sessions, err = upload.NewSessions(journal, store, budget, cfg.UploadPolicy, sessionPolicy, cfg.MaxUploadBytes, log)
		if err != nil {
			return err
		}
		defer sessions.Close()
		reconciler, err = maintenance.NewUploadReconciler(db, journal, store, cfg.UploadReconcile, log)
		if err != nil {
			return err
		}
	}

	tx := database.NewTransactor(db)
	admin := administration.New(db)
	if cfg.OCI {
		installation = &web.Installation{DB: db, Admin: admin, Passwords: passwordPool, TokenHash: cfg.SetupTokenHash}
		if cfg.Bootstrap.Local && cfg.PublicURL == "http://"+publicHost {
			installation.LocalOrigin = cfg.PublicURL
			installation.Gateway = "http://" + cfg.Bootstrap.Address
		}
	}
	userStore := users.NewPostgresStore(db)
	tokenStore := auth.NewPostgresTokenStore(db)
	issuer := auth.NewTokenIssuer(cfg.JWTSecret, cfg.AccessTokenTTL)

	userSvc := users.NewService(userStore, cfg.DefaultQuota)
	authSvc := auth.NewService(userStore, tokenStore, tx, issuer, cfg.RefreshTokenTTL).WithPasswordPool(passwordPool)
	if cfg.ArgonHeapReclaim {
		authSvc = authSvc.WithPasswordHeapReclaim()
	}
	if cfg.RefreshFamilyMaxAge > 0 {
		authSvc = authSvc.WithFamilyLifetime(cfg.RefreshFamilyMaxAge)
	}
	confirmations, err := administration.NewConfirmations(admin, authSvc, cfg.JWTSecret)
	if err != nil {
		return err
	}
	maintenanceSvc := maintenance.New(maintenance.NewPostgresStore(db), tx, store, tokenStore, cfg.TrashRetention, log).
		WithAdminCleanup(confirmations, cfg.AuditRetention).
		WithAccountDeletion(db, journal, store)
	multipartLimit := cfg.UploadPolicy.MaxUploadBytes
	fileSvc := files.NewService(files.NewPostgresRepository(db).WithFolderLimit(limits.Folders), tx, store, multipartLimit, log).
		WithTrashRetention(cfg.TrashRetention).WithTrashPurgeWake(maintenanceSvc.Wake)
	if pipeline != nil {
		fileSvc, err = fileSvc.WithUploader(pipeline)
		if err != nil {
			return err
		}
	}
	shareSvc := shares.NewService(shares.NewPostgresRepository(db).WithCountLimit(limits.Shares), fileSvc, cfg.PublicURL)
	var metrics *diagnostics.Metrics
	if cfg.MetricsEnabled {
		metrics = diagnostics.New(db, cfg.StorageRoot)
		metrics.Extra = func() map[string]float64 {
			attempt, success, failures := maintenanceSvc.Diagnostics()
			values := map[string]float64{"janitor_last_attempt_timestamp_seconds": float64(attempt), "janitor_last_success_timestamp_seconds": float64(success), "janitor_errors_total": float64(failures)}
			for name, value := range maintenanceSvc.Metrics() {
				values[name] = value
			}
			for name, n := range resource.Metrics() {
				values[name] = n
			}
			active, _ := budget.Snapshot()
			values["resource_uploads_active"] = float64(active)
			a, q := passwordPool.Snapshot()
			values["resource_argon_active"] = float64(a)
			values["resource_argon_waiting"] = float64(q)
			if pipeline != nil {
				p, r := pipeline.Metrics(), reconciler.Metrics()
				values["upload_active"] = float64(p.Active)
				values["upload_unknown_total"] = float64(p.Unknown)
				values["upload_errors_total"] = float64(p.Errors)
				values["upload_committed_total"] = float64(p.Committed)
				values["upload_journal_bytes"] = float64(r.Journal.Bytes)
				values["upload_journal_budget_bytes"] = float64(cfg.UploadJournalMaxBytes)
				values["upload_journal_pending"] = float64(r.Journal.Pending)
				values["resource_quota_reserved_bytes"] = float64(r.Journal.ReservedBytes)
				values["resource_staging_reserved_bytes"] = float64(r.Journal.DiskReservedBytes)
				values["upload_cleanup_due"] = float64(r.Journal.CleanupDue)
				values["upload_cleanup_lag_seconds"] = r.Journal.CleanupLag.Seconds()
				values["upload_pending_lag_seconds"] = r.Journal.PendingLag.Seconds()
				values["upload_reconciler_errors_total"] = float64(r.PassErrors)
				if !r.SampledAt.IsZero() {
					values["upload_sample_timestamp_seconds"] = float64(r.SampledAt.Unix())
				}
			}
			return values
		}
	}

	var uploadReady func(context.Context) error
	if cfg.UploadEnabled || cfg.Production {
		uploadReady = func(ctx context.Context) error { return upload.CheckReady(ctx, db) }
	}
	router := httpapi.NewRouter(httpapi.Deps{
		Log:               log,
		DB:                db,
		Storage:           store,
		Issuer:            issuer,
		AuthHandler:       auth.NewHandler(authSvc),
		Confirmations:     confirmations,
		Statistics:        administration.StatisticsOptions{Version: Version, StartedAt: startedAt, Reconciler: reconciler},
		DefaultQuota:      cfg.DefaultQuota,
		UserHandler:       users.NewHandler(userSvc),
		FilesHandler:      files.NewHandler(fileSvc, multipartLimit),
		SharesHandler:     shares.NewHandler(shareSvc),
		WebHandler:        web.NewHandler(),
		TrustProxy:        cfg.TrustProxy,
		TrustedProxies:    cfg.TrustedProxies,
		RequireReady:      cfg.Production || cfg.OCI,
		RequireTLSIngress: cfg.Production,
		Metrics:           metrics,
		UploadReady:       uploadReady,
		UploadSessions:    sessions,
		Installation:      installation,
		PublicHost:        publicHost,
	})

	var connContext func(context.Context, net.Conn) context.Context
	if listener == nil && cfg.UnixSocket != "" {
		unixListener, dir, e := listenUnixIngress(cfg.UnixSocket)
		if e != nil {
			return fmt.Errorf("unix ingress: %w", e)
		}
		defer func() { _ = dir.Close() }()
		listener = unixListener
		connContext = unixProxyContext(cfg.ProxyUID)
	} else if listener == nil {
		listener, err = net.Listen("tcp", cfg.Addr)
	}
	if err != nil {
		return fmt.Errorf("http listen: %w", err)
	}
	defer listener.Close()
	jobs := []func(context.Context){func(ctx context.Context) { maintenanceSvc.Run(ctx, cfg.JanitorInterval) }}
	if cfg.Bootstrap.Local {
		bootstrap, lock, err := listenBootstrapUnix(config.BootstrapSocket)
		if err != nil {
			return fmt.Errorf("bootstrap ingress: %w", err)
		}
		defer func() {
			resultErr = errors.Join(resultErr, lock.Close())
		}()
		defer func() {
			if err := bootstrap.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				resultErr = errors.Join(resultErr, err)
			}
		}()
		bootstrapRouter := installation.BootstrapHandler(cfg.Bootstrap.Address, cfg.PublicURL)
		jobs = append(jobs, func(ctx context.Context) {
			if err := serveManaged(ctx, bootstrap, bootstrapRouter, unixProxyContext(0), nil, func() {}, cfg.ShutdownTimeout, log); err != nil {
				log.Error("bootstrap ingress stopped", "error", err)
			}
		})
	}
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
			sessions.StopAdmission()
		}
	}
	log.Info("server listening", "addr", listener.Addr().String(), "upload_protocol_enabled", cfg.UploadEnabled)
	return serveManaged(ctx, listener, router, connContext, jobs, stopAdmission, cfg.ShutdownTimeout, log)
}

func newLogger(cfg config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}
