package database

import (
	"context"
	"database/sql"
	"fmt"
)

// CheckRuntimeRole is a production startup guard, in addition to provisioning
// grants. Ownership and role membership can confer DDL without an explicit GRANT.
func CheckRuntimeRole(ctx context.Context, db *sql.DB) error {
	var unsafe bool
	err := db.QueryRowContext(ctx, `SELECT rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls
	 OR has_database_privilege(current_user,current_database(),'CREATE')
	 OR has_database_privilege(current_user,current_database(),'TEMP')
	 OR has_schema_privilege(current_user,'public','CREATE')
         OR EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
                    WHERE n.nspname='public' AND c.relname='users' AND has_table_privilege(current_user,c.oid,'DELETE,TRUNCATE'))
	 OR EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
	            WHERE n.nspname='public' AND pg_has_role(current_user,c.relowner,'MEMBER'))
	 FROM pg_roles WHERE rolname=current_user`).Scan(&unsafe)
	if err != nil {
		return fmt.Errorf("check runtime database privileges: %w", err)
	}
	if unsafe {
		return fmt.Errorf("production runtime database role has ownership, DDL, physical user deletion or administrative privileges")
	}
	return nil
}
