package database

import (
	"context"
	"database/sql"
	"fmt"
)

// GuardUploadRollback protects the production CLI. The low-level migration
// helpers remain available for empty, disposable test databases. Stop writers
// before checking: a concurrent legacy binary cannot be fenced by this check.
func GuardUploadRollback(ctx context.Context, db *sql.DB) error {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('upload_operations') IS NOT NULL`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	var used bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM upload_operations)`).Scan(&used); err != nil {
		return err
	}
	if used {
		return fmt.Errorf("migration rollback refused: upload journal must be preserved after activation; stop writers/workers and follow A02_STAGE7 rollback")
	}
	return nil
}
