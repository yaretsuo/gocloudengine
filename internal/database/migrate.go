package database

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-migrate/migrate/v4"
	migratedb "github.com/golang-migrate/migrate/v4/database"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

const (
	migrationLockWait   = 15 * time.Second
	migrationSQLTimeout = 30 * time.Second
)

type boundedLockDriver struct {
	migratedb.Driver
	ctx context.Context
}

func (d *boundedLockDriver) Lock() error {
	if err := d.ctx.Err(); err != nil {
		return err
	}
	wait := migrationLockWait
	if deadline, ok := d.ctx.Deadline(); ok && time.Until(deadline) < wait {
		wait = time.Until(deadline)
	}
	if wait <= 0 {
		return context.DeadlineExceeded
	}
	ms := max(int64(1), wait.Milliseconds())
	// PostgreSQL statement_timeout interrupts pg_advisory_lock itself.
	if err := d.Driver.Run(strings.NewReader(fmt.Sprintf("SET statement_timeout = '%dms'", ms))); err != nil {
		return err
	}
	if err := d.Driver.Lock(); err != nil {
		return err
	}
	// Run and Lock use the same pinned sql.Conn. DEFAULT would restore the
	// startup lock budget from RuntimeParams, so install the SQL budget here.
	setErr := d.Driver.Run(strings.NewReader(fmt.Sprintf("SET statement_timeout = '%dms'", migrationSQLTimeout.Milliseconds())))
	if setErr != nil || d.ctx.Err() != nil {
		// Migrate.lock will not call Unlock when Lock returns an error.
		unlockErr := d.Driver.Unlock()
		return errors.Join(setErr, d.ctx.Err(), unlockErr)
	}
	return nil
}

// cloneMigrationDB gives migrate an owned pool with the caller's pgx config,
// including search_path. Migrate.Close must never receive the caller's pool.
type ownedMigrationPool struct {
	db    *sql.DB
	mu    sync.Mutex
	conns []*pgx.Conn
}

func (p *ownedMigrationPool) forceClose() {
	p.mu.Lock()
	conns := append([]*pgx.Conn(nil), p.conns...)
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, conn := range conns {
		_ = conn.Close(ctx)
	}
	_ = p.db.Close()
}

func cloneMigrationDB(ctx context.Context, db *sql.DB) (*ownedMigrationPool, error) {
	borrowed, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var cfg *pgx.ConnConfig
	err = borrowed.Raw(func(raw any) error {
		conn, ok := raw.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("migration requires pgx stdlib connection")
		}
		cfg = conn.Conn().Config()
		return nil
	})
	closeErr := borrowed.Close()
	if err := errors.Join(err, closeErr); err != nil {
		return nil, err
	}
	wait := migrationLockWait
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
		wait = time.Until(deadline)
	}
	if wait <= 0 {
		return nil, context.DeadlineExceeded
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	// WithInstance itself takes the migration advisory lock before it returns.
	// Every private session must therefore start with a server-side statement
	// timeout; setting it only in our Driver.Lock wrapper would be too late.
	cfg.RuntimeParams["statement_timeout"] = strconv.FormatInt(max(int64(1), wait.Milliseconds()), 10)
	pool := &ownedMigrationPool{}
	pool.db = sql.OpenDB(stdlib.GetConnector(*cfg, stdlib.OptionAfterConnect(func(_ context.Context, conn *pgx.Conn) error {
		pool.mu.Lock()
		pool.conns = append(pool.conns, conn)
		pool.mu.Unlock()
		return nil
	})))
	pool.db.SetMaxOpenConns(2)
	return pool, nil
}

func newMigrator(ctx context.Context, borrowed *sql.DB) (*migrate.Migrate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pool, err := cloneMigrationDB(ctx, borrowed)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			pool.forceClose()
		}
	}()
	if err := pool.db.PingContext(ctx); err != nil {
		return nil, err
	}
	driver, err := migratepgx.WithInstance(pool.db, &migratepgx.Config{
		MigrationsTable: "schema_migrations", StatementTimeout: migrationSQLTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("create migration driver: %w", err)
	}
	if err := ctx.Err(); err != nil {
		_ = driver.Close()
		return nil, err
	}
	src, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		_ = driver.Close()
		return nil, fmt.Errorf("create migration source: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", src, "pgx5", &boundedLockDriver{Driver: driver, ctx: ctx})
	if err != nil {
		_ = src.Close()
		_ = driver.Close()
		return nil, fmt.Errorf("create migrator: %w", err)
	}
	// v4.20.1 Migrate.lock has a timer that does not join Driver.Lock. Let
	// PostgreSQL end the statement first; then Close ends this private session.
	m.LockTimeout = time.Duration(math.MaxInt64)
	keep = true
	return m, nil
}

func closeMigrator(m *migrate.Migrate) error {
	sourceErr, dbErr := m.Close()
	return errors.Join(sourceErr, dbErr)
}

func stopMigratorOnCancel(ctx context.Context, m *migrate.Migrate) func() bool {
	return context.AfterFunc(ctx, func() {
		select {
		case m.GracefulStop <- true:
		default:
		}
	})
}

func runMigration(ctx context.Context, db *sql.DB, action string, fn func(*migrate.Migrate) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	m, err := newMigrator(ctx, db)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeMigrator(m)) }()
	defer stopMigratorOnCancel(ctx, m)()
	err = fn(m)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, migrate.ErrNoChange) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrate %s: %w", action, err)
	}
	return nil
}

// Up applies all pending migrations.
func Up(ctx context.Context, db *sql.DB) error {
	return runMigration(ctx, db, "up", func(m *migrate.Migrate) error { return m.Up() })
}

// Down rolls back exactly one migration.
func Down(ctx context.Context, db *sql.DB) error {
	return runMigration(ctx, db, "down", func(m *migrate.Migrate) error { return m.Steps(-1) })
}

// Reset rolls back all migrations. Intended for local development only.
func Reset(ctx context.Context, db *sql.DB) error {
	return runMigration(ctx, db, "reset", func(m *migrate.Migrate) error { return m.Down() })
}

// Version reports the current migration version. version is 0 when none has
// been applied yet.
func Version(ctx context.Context, db *sql.DB) (version uint, dirty bool, err error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	m, err := newMigrator(ctx, db)
	if err != nil {
		return 0, false, err
	}
	defer func() { err = errors.Join(err, closeMigrator(m)) }()
	version, dirty, err = m.Version()
	if ctx.Err() != nil {
		return 0, false, ctx.Err()
	}
	if errors.Is(err, migrate.ErrNilVersion) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("migration version: %w", err)
	}
	return version, dirty, nil
}
