package upload

import (
	"context"
	"database/sql"
	"fmt"
)

// CheckReady is read-only: serve never applies migrations. Explicit deployment
// must install schema 11 before enabling either writer or reconciler.
func CheckReady(ctx context.Context, db *sql.DB) error {
	var version int
	var dirty, primary bool
	if err := db.QueryRowContext(ctx, `SELECT version,dirty,NOT pg_is_in_recovery() FROM schema_migrations`).Scan(&version, &dirty, &primary); err != nil {
		return fmt.Errorf("upload schema readiness: %w", err)
	}
	if version != 11 || dirty || !primary {
		return fmt.Errorf("upload activation requires clean schema 11 on primary")
	}
	return nil
}
