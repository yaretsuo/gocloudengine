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
	var deletionSchema bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='users' AND column_name='deletion_started_at')`).Scan(&deletionSchema); err != nil {
		return err
	}
	if deletionSchema {
		var started bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE deletion_started_at IS NOT NULL)`).Scan(&started); err != nil {
			return err
		}
		if started {
			return fmt.Errorf("migration rollback refused: irreversible account deletion was admitted; restore a paired backup for rollback")
		}
	}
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
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE quota_bytes<0)`).Scan(&used); err != nil {
		return err
	}
	if used {
		return fmt.Errorf("migration rollback refused: unlimited quotas require schema 15; restore a paired backup for rollback")
	}
	return nil
}
