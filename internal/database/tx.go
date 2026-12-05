package database

import (
	"context"
	"database/sql"
	"fmt"
)

// Querier is the subset of *sql.DB and *sql.Tx used by repositories. Binding a
// repository to a Querier lets services own transaction boundaries without
// leaking *sql.Tx types into the domain.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Transactor runs a callback inside one transaction. The callback must not
// retain q, spawn work using it after return, or commit external side effects
// on the assumption that a nil callback means COMMIT succeeded.
type Transactor interface {
	WithTx(ctx context.Context, fn func(ctx context.Context, q Querier) error) error
}

type SQLTransactor struct {
	db *sql.DB
}

func NewTransactor(db *sql.DB) *SQLTransactor {
	return &SQLTransactor{db: db}
}

// WithTx commits when fn returns nil and rolls back otherwise. A panic triggers
// a rollback and is re-raised. A COMMIT error can mean an unknown outcome;
// rollback does not prove that PostgreSQL rolled it back. Resolve against the
// primary using durable domain identity (A02), never delete blobs on this error.
func (t *SQLTransactor) WithTx(ctx context.Context, fn func(ctx context.Context, q Querier) error) error {
	return t.WithTxOptions(ctx, nil, fn)
}

// WithTxOptions applies explicit transaction options to the same commit and rollback protocol.
func (t *SQLTransactor) WithTxOptions(ctx context.Context, options *sql.TxOptions, fn func(context.Context, Querier) error) (err error) {
	tx, err := t.db.BeginTx(ctx, options)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if err = fn(ctx, tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}
