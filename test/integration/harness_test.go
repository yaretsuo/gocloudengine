//go:build integration

package integration

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/shares"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
	"github.com/yaretsuo/gocloudengine/internal/users"
	"github.com/yaretsuo/gocloudengine/internal/web"
)

const (
	testPassword   = "correct horse battery staple"
	testJWTSecret  = "integration-only-secret-0123456789abcdef"
	testMaxUpload  = 4 << 20
	testTokenTTL   = 15 * time.Minute
	testRefreshTTL = 24 * time.Hour
)

var testContainer *postgres.PostgresContainer
var testDB *sql.DB
var testDSN string // Used only to create isolated schema-migration fixtures.

func TestMain(m *testing.M) {
	// The recovery crash child uses its parent's isolated schema/container.
	// It runs only TestUploadReconcileCrashHelper and must not start another DB.
	if os.Getenv("GOCLOUD_RECOVERY_CHILD") == "1" {
		os.Exit(m.Run())
	}
	os.Exit(runIntegrationTests(m))
}

func runIntegrationTests(m *testing.M) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// Native, disposable PostgreSQL can run targeted tests without Docker.
	if dsn := os.Getenv("GOCLOUD_TEST_DATABASE_URL"); dsn != "" {
		return runWithDatabase(ctx, m, dsn, true)
	}

	image := os.Getenv("GOCLOUD_TEST_POSTGRES_IMAGE")
	if image == "" {
		image = "postgres:17-alpine"
	}
	pg, err := postgres.Run(ctx, image,
		postgres.WithDatabase("gocloud_integration"),
		postgres.WithUsername("gocloud"),
		postgres.WithPassword("gocloud"),
		postgres.BasicWaitStrategies(),
		testcontainers.WithHostConfigModifier(func(cfg *container.HostConfig) {
			cfg.PortBindings = network.PortMap{
				network.MustParsePort("5432/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: "0"}},
			}
		}),
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "integration tests need a working Docker daemon: %v\n", err)
		return 1
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer stopCancel()
		if err := pg.Terminate(stopCtx); err != nil {
			fmt.Fprintf(os.Stderr, "terminate postgres container: %v\n", err)
		}
	}()

	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		fmt.Fprintf(os.Stderr, "postgres connection string: %v\n", err)
		return 1
	}
	testContainer = pg
	return runWithDatabase(ctx, m, dsn, false)
}

func runWithDatabase(ctx context.Context, m *testing.M, dsn string, requireEmpty bool) int {
	testDSN = dsn
	var err error
	testDB, err = database.Open(ctx, dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open integration database: %v\n", err)
		return 1
	}
	defer testDB.Close()
	if requireEmpty {
		var empty bool
		err := testDB.QueryRowContext(ctx, `SELECT NOT EXISTS (
			SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
			WHERE n.nspname='public')`).Scan(&empty)
		if err != nil || !empty {
			fmt.Fprintln(os.Stderr, "GOCLOUD_TEST_DATABASE_URL requires a fresh disposable database")
			return 1
		}
	}

	if err := database.Up(ctx, testDB); err != nil {
		fmt.Fprintf(os.Stderr, "apply migrations: %v\n", err)
		return 1
	}

	return m.Run()
}

type harness struct {
	t      testing.TB
	db     *sql.DB
	store  *storage.Local
	server *httptest.Server
	users  *users.Service
	log    *slog.Logger
}

type uploadBuilder func(*files.UploadOperations, *storage.Local, upload.Policy) (files.UploadWriter, error)

func integrationUploadPolicy() upload.Policy {
	p, err := upload.LoadPolicyFromEnv()
	if err != nil {
		panic(err)
	}
	p.MaxUploadBytes = testMaxUpload
	return p
}
func newHarness(t *testing.T) *harness { return newUploadHarness(t, nil, false) }
func newUploadHarness(t *testing.T, build uploadBuilder, http2 bool) *harness {
	return newDBHarness(t, testDB, nil, build, http2)
}
func newDBHarness(t testing.TB, db *sql.DB, blobs *storage.Local, build uploadBuilder, http2 bool, sessions ...*upload.Sessions) *harness {
	return newConfiguredDBHarness(t, db, blobs, build, http2, nil, sessions...)
}

func newConfiguredDBHarness(t testing.TB, db *sql.DB, blobs *storage.Local, build uploadBuilder, http2 bool, configure func(*httpapi.Deps, *auth.Service), sessions ...*upload.Sessions) *harness {
	t.Helper()

	var err error
	if blobs == nil {
		blobs, err = storage.NewLocal(t.TempDir())
		require.NoError(t, err)
		t.Cleanup(func() { _ = blobs.Close() })
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tx := database.NewTransactor(db)
	userStore := users.NewPostgresStore(db)
	tokenStore := auth.NewPostgresTokenStore(db)
	issuer := auth.NewTokenIssuer(testJWTSecret, testTokenTTL)

	userSvc := users.NewService(userStore, 1<<30)
	authSvc := auth.NewService(userStore, tokenStore, tx, issuer, testRefreshTTL)
	journal, err := files.NewCapacityBoundUploadOperations(db, 1<<30)
	require.NoError(t, err)
	if build == nil {
		build = func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
			return upload.NewPipeline(j, j, s, p)
		}
	}
	writer, err := build(journal, blobs, integrationUploadPolicy())
	require.NoError(t, err)
	fileSvc, err := files.NewService(files.NewPostgresRepository(db), tx, blobs, writer.MaxUploadBytes(), log).WithUploader(writer)
	require.NoError(t, err)
	shareSvc := shares.NewService(shares.NewPostgresRepository(db), fileSvc, "http://integration.test")

	deps := httpapi.Deps{
		Log:           log,
		DB:            db,
		Storage:       blobs,
		Issuer:        issuer,
		AuthHandler:   auth.NewHandler(authSvc),
		UserHandler:   users.NewHandler(userSvc),
		FilesHandler:  files.NewHandler(fileSvc, writer.MaxUploadBytes()),
		SharesHandler: shares.NewHandler(shareSvc),
		WebHandler:    web.NewHandler(),
	}
	if len(sessions) != 0 {
		deps.UploadSessions = sessions[0]
	}
	if configure != nil {
		configure(&deps, authSvc)
	}
	router := httpapi.NewRouter(deps)

	server := httptest.NewUnstartedServer(router)
	if http2 {
		server.EnableHTTP2 = true
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)

	return &harness{
		t:      t,
		db:     db,
		store:  blobs,
		server: server,
		users:  userSvc,
		log:    log,
	}
}

func (h *harness) createUser(t *testing.T, quota int64) users.User {
	t.Helper()
	email := "user-" + uuid.NewString() + "@example.com"
	u, err := h.users.Create(context.Background(), email, testPassword, quota)
	require.NoError(t, err)
	return u
}

func (h *harness) login(t *testing.T, email string) auth.TokenPair {
	t.Helper()
	status, body := h.json(t, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"email": email, "password": testPassword,
	})
	require.Equal(t, http.StatusOK, status, string(body))
	var pair auth.TokenPair
	require.NoError(t, json.Unmarshal(body, &pair))
	require.NotEmpty(t, pair.AccessToken)
	require.NotEmpty(t, pair.RefreshToken)
	return pair
}

func (h *harness) userToken(t *testing.T, quota int64) (users.User, string) {
	t.Helper()
	u := h.createUser(t, quota)
	return u, h.login(t, u.Email).AccessToken
}

type callResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

func (h *harness) call(t *testing.T, method, path, token string, body io.Reader, contentType string) callResponse {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, h.server.URL+path, body)
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := h.server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return callResponse{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: b}
}

func (h *harness) json(t *testing.T, method, path, token string, payload any) (int, []byte) {
	t.Helper()
	var (
		body io.Reader = http.NoBody
		ct   string
	)
	if payload != nil {
		b, err := json.Marshal(payload)
		require.NoError(t, err)
		body = bytes.NewReader(b)
		ct = "application/json"
	}
	resp := h.call(t, method, path, token, body, ct)
	return resp.Status, resp.Body
}

func (h *harness) upload(t *testing.T, token, filename string, content []byte, folderID string) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filename)
	require.NoError(t, err)
	_, err = part.Write(content)
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	path := "/api/v1/files"
	if folderID != "" {
		path += "?folder_id=" + folderID
	}
	resp := h.call(t, http.MethodPost, path, token, &buf, mw.FormDataContentType())
	return resp.Status, resp.Body
}

type fileJSON struct {
	ID        uuid.UUID  `json:"id"`
	FolderID  *uuid.UUID `json:"folder_id"`
	Name      string     `json:"name"`
	Size      int64      `json:"size"`
	MIME      string     `json:"mime"`
	SHA256    string     `json:"sha256"`
	CreatedAt time.Time  `json:"created_at"`
}

type folderJSON struct {
	ID       uuid.UUID  `json:"id"`
	ParentID *uuid.UUID `json:"parent_id"`
	Name     string     `json:"name"`
}

type apiError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var e apiError
	require.NoError(t, json.Unmarshal(body, &e), string(body))
	return e.Error.Code
}

func decodeJSON[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(body, &v), string(body))
	return v
}

func (h *harness) createFolder(t *testing.T, token, name string, parentID string) folderJSON {
	t.Helper()
	payload := map[string]any{"name": name}
	if parentID != "" {
		payload["parent_id"] = parentID
	}
	status, body := h.json(t, http.MethodPost, "/api/v1/folders", token, payload)
	require.Equal(t, http.StatusCreated, status, string(body))
	return decodeJSON[folderJSON](t, body)
}

func (h *harness) fileCount(t *testing.T, ownerID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, h.db.QueryRow(
		`SELECT count(*) FROM files WHERE owner_id = $1`, ownerID).Scan(&n))
	return n
}

// Synthetic fixtures still authenticate through the real session service.
func fixtureAccessToken(t testing.TB, db *sql.DB, owner uuid.UUID) string {
	t.Helper()
	hash, err := users.HashPassword(testPassword)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE users SET password_hash=$2 WHERE id=$1`, owner, hash)
	require.NoError(t, err)
	user, err := users.NewPostgresStore(db).ByID(t.Context(), owner)
	require.NoError(t, err)
	pair, err := auth.NewService(users.NewPostgresStore(db), auth.NewPostgresTokenStore(db), database.NewTransactor(db), auth.NewTokenIssuer(testJWTSecret, testTokenTTL), testRefreshTTL).Login(t.Context(), user.Email, testPassword, "", "")
	require.NoError(t, err)
	return pair.AccessToken
}
