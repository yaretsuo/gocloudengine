//go:build integration

package main

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func TestProductionServeRolloutAndWorkerLifecycle(t *testing.T) {
	image := os.Getenv("GOCLOUD_TEST_POSTGRES_IMAGE")
	if image == "" {
		image = "postgres:17-alpine"
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c, err := postgres.Run(ctx, image, postgres.WithDatabase("app_test"), postgres.WithUsername("app_test"), postgres.WithPassword("only_local_test"), postgres.BasicWaitStrategies(), postgresLoopback)
	require.NoError(t, err)
	defer c.Terminate(context.Background())
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	db, err := database.Open(ctx, dsn)
	require.NoError(t, err)
	defer db.Close()
	p, err := upload.LoadPolicyFromEnv()
	require.NoError(t, err)
	p.MaxUploadBytes = 1 << 20
	cfg := config.Config{DatabaseURL: dsn, JWTSecret: "test-jwt-secret-at-least-32-bytes-long", AccessTokenTTL: time.Minute, RefreshTokenTTL: time.Hour, MaxUploadBytes: 1 << 20, DefaultQuota: 1 << 20, TrashRetention: 24 * time.Hour, JanitorInterval: time.Hour, ShutdownTimeout: 200 * time.Millisecond, UploadEnabled: true, UploadPolicy: p, UploadJournalMaxBytes: 1 << 30, UploadMetricsInterval: time.Second,
		UploadReconcile: maintenance.UploadReconcilePolicy{Batch: 10, Concurrency: 2, RatePerSecond: 100, PassTimeout: time.Second, SQLTimeout: time.Second, IOTimeout: time.Second, Heartbeat: 20 * time.Millisecond, Interval: 20 * time.Millisecond, OverdueAfter: time.Minute}}
	cfg.StorageRoot = t.TempDir()
	require.ErrorContains(t, runApplication(ctx, cfg, nil), "schema readiness") // No migration, no worker or listener.
	require.NoError(t, database.Up(ctx, db))
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "gate_off", true: "gate_on"}[enabled], func(t *testing.T) {
			cfg := cfg
			cfg.UploadEnabled = enabled
			cfg.StorageRoot = t.TempDir()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer listener.Close()
			appCtx, stop := context.WithCancel(t.Context())
			defer stop()
			done := make(chan error, 1)
			go func() { done <- runApplication(appCtx, cfg, listener) }()
			client := http.Client{Timeout: time.Second}
			base := "http://" + listener.Addr().String()
			require.Eventually(t, func() bool {
				r, e := client.Get(base + "/readyz")
				if e != nil {
					return false
				}
				r.Body.Close()
				return r.StatusCode == 200
			}, 5*time.Second, 10*time.Millisecond)
			owner := uuid.New()
			defer func() {
				if !t.Failed() {
					return
				}
				// Counters/policy only: never log cfg (DSN/JWT) or auth responses.
				t.Logf("lifecycle recovery policy=%+v fixture_pool=%+v", cfg.UploadReconcile, db.Stats())
				diagCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				var pending, aborted, rechecks, leaders int
				err := db.QueryRowContext(diagCtx, `SELECT count(*) FILTER(WHERE state='pending'),
					count(*) FILTER(WHERE state='aborted'),COALESCE(sum(cleanup_rechecks),0)
					FROM upload_operations WHERE owner_id=$1`, owner).Scan(&pending, &aborted, &rechecks)
				t.Logf("lifecycle journal pending=%d aborted=%d rechecks=%d snapshot_error_type=%T", pending, aborted, rechecks, err)
				err = db.QueryRowContext(diagCtx, `SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND classid=0 AND objid=$1 AND objsubid=1 AND granted`, int64(0x47435550)).Scan(&leaders)
				t.Logf("lifecycle coordinator holders=%d snapshot_error_type=%T", leaders, err)
			}()
			_, err = db.Exec(`INSERT INTO users(id,email,password_hash)VALUES($1,$2,'test')`, owner, owner.String()+"@test.invalid")
			require.NoError(t, err)
			hash, err := users.HashPassword("fixture-password")
			require.NoError(t, err)
			_, err = db.Exec(`UPDATE users SET password_hash=$2 WHERE id=$1`, owner, hash)
			require.NoError(t, err)
			pair, err := auth.NewService(users.NewPostgresStore(db), auth.NewPostgresTokenStore(db), database.NewTransactor(db), auth.NewTokenIssuer(cfg.JWTSecret, time.Minute), time.Hour).Login(t.Context(), owner.String()+"@test.invalid", "fixture-password", "", "")
			require.NoError(t, err)
			token := pair.AccessToken
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			part, err := mw.CreateFormFile("file", "app.txt")
			require.NoError(t, err)
			_, err = part.Write([]byte("production lifecycle"))
			require.NoError(t, err)
			require.NoError(t, mw.Close())
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/api/v1/files", &body)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			response, err := client.Do(req)
			require.NoError(t, err)
			data, err := io.ReadAll(response.Body)
			response.Body.Close()
			require.NoError(t, err)
			if enabled {
				require.Equal(t, 201, response.StatusCode, string(data))
			} else {
				require.Equal(t, 503, response.StatusCode, string(data))
			}
			if enabled {
				// Represents an abandoned upload after process crash. Only the real
				// production-started reconciler (not a manual RunOnce) can clean it.
				journal := files.NewUploadOperations(db)
				id := uuid.New()
				key := storage.NewKey()
				require.NoError(t, journal.CreatePendingUpload(t.Context(), owner, id, files.UploadIntent{FileID: uuid.New(), StorageKey: key, Name: "crash", TTL: time.Second}))
				blobs, err := storage.NewLocal(cfg.StorageRoot)
				require.NoError(t, err)
				defer blobs.Close()
				_, err = blobs.PutUpload(t.Context(), storage.UploadIdentity{OperationID: id, Key: key}, bytes.NewReader([]byte("uncommitted")))
				require.NoError(t, err)
				require.Eventually(t, func() bool {
					var state string
					var rechecks int
					err := db.QueryRow(`SELECT state,cleanup_rechecks FROM upload_operations WHERE id=$1`, id).Scan(&state, &rechecks)
					return err == nil && state == "aborted" && rechecks > 0
				}, 5*time.Second, 10*time.Millisecond)
				_, _, err = blobs.Open(t.Context(), key)
				require.ErrorIs(t, err, storage.ErrNotFound)
			}
			stop()
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("production shutdown did not join jobs")
			}
			var locks int
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND objid=$1 AND granted`, int64(0x47435550)).Scan(&locks))
			require.Zero(t, locks)
		})
	}
}
