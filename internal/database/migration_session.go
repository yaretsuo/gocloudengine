package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/crc32"
	"net"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const (
	migrationLockWait   = 15 * time.Second
	migrationSQLTimeout = 30 * time.Second
)

type migrationSession struct {
	conn   *pgx.Conn
	table  string
	key    int64
	locked bool
	state  migrationState
}

func migrationLockKey(database, schema string) int64 {
	// Frozen golang-migrate lock namespace: additional names precede database.
	return int64(crc32.ChecksumIEEE([]byte(schema+"\x00schema_migrations\x00"+database)) * uint32(1486364155))
}

func migrationConfig(ctx context.Context, db *sql.DB) (*pgx.ConnConfig, error) {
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
	return cfg, errors.Join(err, borrowed.Close())
}

func openMigrationSession(ctx context.Context, db *sql.DB) (_ *migrationSession, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Bound setup/metadata reads on the client too, including a caller that
	// supplied Background. Server statement_timeout alone cannot bound network IO.
	ctx, stopSetup := context.WithTimeout(ctx, migrationSQLTimeout)
	defer stopSetup()
	cfg, err := migrationConfig(ctx, db)
	if err != nil {
		return nil, err
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["statement_timeout"] = "15000"
	connectCtx, cancel := context.WithTimeout(ctx, migrationLockWait)
	conn, err := pgx.ConnectConfig(connectCtx, cfg)
	cancel()
	if err != nil {
		return nil, err
	}
	s := &migrationSession{conn: conn}
	keep := false
	defer func() {
		if !keep {
			err = errors.Join(err, s.close())
		}
	}()
	var database, schema string
	if err := conn.QueryRow(ctx, `SELECT current_database(),current_schema()`).Scan(&database, &schema); err != nil {
		return nil, err
	}
	s.key, s.table = migrationLockKey(database, schema), pgx.Identifier{schema, "schema_migrations"}.Sanitize()
	wait := migrationLockWait
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline))
	}
	if wait <= 0 {
		return nil, context.DeadlineExceeded
	}
	if _, err := conn.Exec(ctx, `SET statement_timeout = '`+strconv.FormatInt(max(int64(1), wait.Milliseconds()), 10)+`ms'`); err != nil {
		return nil, err
	}
	// The server ends the query before return; no acquire goroutine survives.
	// Like the previous driver, cancel-without-deadline is bounded by 15 seconds.
	lockCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), wait+time.Second)
	_, lockErr := conn.Exec(lockCtx, `SELECT pg_advisory_lock($1)`, s.key)
	stop()
	if lockErr != nil {
		return nil, errors.Join(lockErr, ctx.Err())
	}
	s.locked = true
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, `SET statement_timeout = '30000ms'`); err != nil {
		return nil, err
	}
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=$1 AND table_name='schema_migrations')`, schema).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		if _, err := conn.Exec(ctx, `CREATE TABLE `+s.table+` (version bigint NOT NULL PRIMARY KEY, dirty boolean NOT NULL)`); err != nil {
			return nil, err
		}
	}
	if err := s.readState(ctx); err != nil {
		return nil, err
	}
	keep = true
	return s, nil
}

func (s *migrationSession) readState(ctx context.Context) error {
	rows, err := s.conn.Query(ctx, `SELECT version,dirty FROM `+s.table+` LIMIT 2`)
	if err != nil {
		return err
	}
	defer rows.Close()
	s.state = migrationState{version: -1}
	for rows.Next() {
		if s.state.present {
			return fmt.Errorf("schema_migrations contains multiple rows")
		}
		if err := rows.Scan(&s.state.version, &s.state.dirty); err != nil {
			return err
		}
		s.state.present = true
		if s.state.version < -1 || s.state.version == 0 || (s.state.version == -1 && !s.state.dirty) {
			return fmt.Errorf("invalid schema_migrations state")
		}
	}
	return rows.Err()
}

// Closing an owned session is the final fence even if explicit unlock fails.
func (s *migrationSession) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var unlockErr error
	if s.locked && !s.conn.IsClosed() {
		var unlocked bool
		unlockErr = s.conn.QueryRow(ctx, `SELECT pg_advisory_unlock($1)`, s.key).Scan(&unlocked)
		if unlockErr == nil && !unlocked {
			unlockErr = fmt.Errorf("migration advisory lock lost")
		}
	}
	closeErr := s.conn.Close(ctx)
	// pgx can mark a connection closed BEFORE its asynchronous cleanup closes
	// the socket. Fence this owned socket too; never leave a migration lock on
	// a detached session just because IsClosed() already returned true.
	select {
	case <-s.conn.PgConn().CleanupDone():
		return errors.Join(unlockErr, closeErr)
	default:
	}
	forceErr := s.conn.PgConn().Conn().Close()
	if errors.Is(forceErr, net.ErrClosed) {
		forceErr = nil
	}
	select {
	case <-s.conn.PgConn().CleanupDone():
		return errors.Join(unlockErr, closeErr, forceErr)
	case <-ctx.Done():
		return errors.Join(unlockErr, closeErr, forceErr, fmt.Errorf("migration connection cleanup: %w", ctx.Err()))
	}
}

func (s *migrationSession) writeState(version int64, dirty bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), migrationSQLTimeout)
	defer cancel()
	tx, err := s.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var affected int64
	if version == -1 && !dirty {
		tag, err := tx.Exec(ctx, `DELETE FROM `+s.table+` WHERE version=$1 AND dirty=$2`, s.state.version, s.state.dirty)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
	} else if s.state.present {
		tag, err := tx.Exec(ctx, `UPDATE `+s.table+` SET version=$1,dirty=$2 WHERE version=$3 AND dirty=$4`, version, dirty, s.state.version, s.state.dirty)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
	} else {
		tag, err := tx.Exec(ctx, `INSERT INTO `+s.table+`(version,dirty) VALUES($1,$2)`, version, dirty)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
	}
	if affected != 1 {
		return fmt.Errorf("migration state changed outside advisory lock")
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("migration state commit outcome unresolved: %w", err)
	}
	s.state = migrationState{version: version, dirty: dirty, present: version != -1 || dirty}
	return nil
}

func (s *migrationSession) apply(step migrationStep) error {
	if err := s.writeState(step.target, true); err != nil {
		return err
	}
	// Whole-file execution preserves PL/pgSQL and multi-statement atomicity.
	// Dirty is committed outside this transaction, on the same locked session.
	ctx, cancel := context.WithTimeout(context.Background(), migrationSQLTimeout)
	defer cancel()
	tx, err := s.conn.Begin(ctx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, step.body); err != nil {
		return errors.Join(err, tx.Rollback(ctx))
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("migration SQL commit outcome unresolved: %w", err)
	}
	return s.writeState(step.target, false)
}
