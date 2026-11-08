package database

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"os"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// DirtyMigrationError describes a persisted, unresolved migration attempt.
// Version is the signed TARGET version, including -1 for a failed Down of 1.
type DirtyMigrationError struct{ Version int64 }

func (e DirtyMigrationError) Error() string {
	return fmt.Sprintf("dirty database version %d; inspect the migration outcome before repairing state", e.Version)
}

type migrationState struct {
	version int64
	dirty   bool
	present bool
}

type migrationStep struct {
	version, target int64
	name, body      string
}

func planMigrations(catalog []sqlMigration, state migrationState, action string) ([]migrationStep, error) {
	if state.dirty {
		return nil, DirtyMigrationError{Version: state.version}
	}
	index := -1
	if state.present {
		for i, file := range catalog {
			if file.version == state.version {
				index = i
				break
			}
		}
		if index == -1 {
			return nil, fmt.Errorf("migration version %d is absent from the embedded catalog", state.version)
		}
	}
	var steps []migrationStep
	if action == "up" {
		for _, file := range catalog[index+1:] {
			steps = append(steps, migrationStep{file.version, file.version, file.upName, file.up})
		}
		return steps, nil
	}
	if action != "down" && action != "reset" {
		return nil, fmt.Errorf("unknown migration action %q", action)
	}
	if index == -1 && action == "down" {
		return nil, fmt.Errorf("no migration to roll back: %w", os.ErrNotExist)
	}
	for i := index; i >= 0; i-- {
		target := int64(-1)
		if i > 0 {
			target = catalog[i-1].version
		}
		file := catalog[i]
		steps = append(steps, migrationStep{file.version, target, file.downName, file.down})
		if action == "down" {
			break
		}
	}
	return steps, nil
}

func runMigration(ctx context.Context, db *sql.DB, action string) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	catalog, err := migrationCatalog(migrationsFS)
	if err != nil {
		return err
	}
	session, err := openMigrationSession(ctx, db)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, session.close()) }()
	steps, err := planMigrations(catalog, session.state, action)
	if err != nil {
		return err
	}
	for _, step := range steps {
		// Graceful cancellation stops dispatch between files. A started file and
		// its bookkeeping finish boundedly, like the previous GracefulStop contract.
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := session.apply(step); err != nil {
			return errors.Join(fmt.Errorf("migrate %s version %d (%s): %w", action, step.version, step.name, err), ctx.Err())
		}
	}
	return ctx.Err()
}

// Up applies all remaining embedded migrations, stopping at unresolved dirty state.
func Up(ctx context.Context, db *sql.DB) error { return runMigration(ctx, db, "up") }

// Down rolls back exactly one migration. The CLI additionally guards the journal.
func Down(ctx context.Context, db *sql.DB) error { return runMigration(ctx, db, "down") }

// Reset rolls back all migrations. Intended for empty, disposable development DBs.
func Reset(ctx context.Context, db *sql.DB) error { return runMigration(ctx, db, "reset") }

func publicMigrationVersion(state migrationState) (uint, bool, error) {
	if !state.present {
		return 0, false, nil
	}
	if state.version == -1 {
		return 0, true, DirtyMigrationError{Version: -1}
	}
	v := state.version
	if v <= 0 {
		return 0, state.dirty, fmt.Errorf("invalid migration version")
	}
	if uint64(v) > uint64(^uint(0)) {
		return 0, state.dirty, fmt.Errorf("migration version exceeds platform uint")
	}
	return uint(v), state.dirty, nil
}

// Version reports persisted state without clearing dirty. A failed Down of the
// first migration returns a DirtyMigrationError instead of hiding its -1 sentinel.
func Version(ctx context.Context, db *sql.DB) (version uint, dirty bool, err error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	session, err := openMigrationSession(ctx, db)
	if err != nil {
		return 0, false, err
	}
	defer func() { err = errors.Join(err, session.close()) }()
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	return publicMigrationVersion(session.state)
}
