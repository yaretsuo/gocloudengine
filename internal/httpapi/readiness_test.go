package httpapi

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/web"
)

type readinessConnector struct{ up *atomic.Bool }

func (c readinessConnector) Connect(context.Context) (driver.Conn, error) {
	return readinessConn{c.up}, nil
}
func (c readinessConnector) Driver() driver.Driver { return readinessDriver{} }

type readinessDriver struct{}

func (readinessDriver) Open(string) (driver.Conn, error) { return nil, errors.New("use connector") }

type readinessConn struct{ up *atomic.Bool }

func (readinessConn) Prepare(string) (driver.Stmt, error) { return nil, errors.ErrUnsupported }
func (readinessConn) Begin() (driver.Tx, error)           { return nil, errors.ErrUnsupported }
func (readinessConn) Close() error                        { return nil }
func (c readinessConn) Ping(ctx context.Context) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded probe")
	}
	if !c.up.Load() {
		return errors.New("private database failure")
	}
	return nil
}

type readinessStorage struct {
	storage.Storage
	up *atomic.Bool
}

func (s readinessStorage) Health(context.Context) error {
	if !s.up.Load() {
		return errors.New("private storage failure")
	}
	return nil
}

func TestReadinessFailureGatesTrafficButNotLiveness(t *testing.T) {
	var databaseUp, storageUp atomic.Bool
	databaseUp.Store(true)
	storageUp.Store(true)
	db := sql.OpenDB(readinessConnector{&databaseUp})
	defer db.Close()
	router := NewRouter(Deps{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), DB: db, Storage: readinessStorage{up: &storageUp}, WebHandler: web.NewHandler(nil), RequireReady: true})
	check := func(path string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Fatalf("%s status=%d want=%d", path, rec.Code, want)
		}
		if strings.Contains(rec.Body.String(), "private") {
			t.Fatal("readiness leaked internal error")
		}
	}
	check("/healthz", 200)
	check("/readyz", 200)
	check("/", 200)
	databaseUp.Store(false)
	check("/healthz", 200)
	check("/readyz", 503)
	check("/", 503)
	databaseUp.Store(true)
	storageUp.Store(false)
	check("/readyz", 503)
	check("/", 503)
	storageUp.Store(true)
	check("/readyz", 200)
	check("/", 200)
}
