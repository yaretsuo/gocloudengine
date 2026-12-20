package upload

import (
	"context"
	"database/sql"
	"fmt"
)

// CheckReady is read-only: serve never applies migrations. Explicit deployment
// must install the current schema before starting writers or maintenance.
func CheckReady(ctx context.Context, db *sql.DB) error {
	var version int
	var dirty, primary bool
	if err := db.QueryRowContext(ctx, `SELECT version,dirty,NOT pg_is_in_recovery() FROM schema_migrations`).Scan(&version, &dirty, &primary); err != nil {
		return fmt.Errorf("upload schema readiness: %w", err)
	}
	if version != 19 || dirty || !primary {
		return fmt.Errorf("upload activation requires clean schema 19 on primary")
	}
	return nil
}
