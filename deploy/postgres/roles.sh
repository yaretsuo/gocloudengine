#!/bin/sh
set -eu
PGPASSWORD="$(cat "${GCE_DB_ADMIN_FILE:-/run/secrets/db_admin_password}")"
GCE_RUNTIME_PASSWORD="$(cat "${GCE_RUNTIME_PASSWORD_FILE:-/run/secrets/runtime_password}")"
GCE_MIGRATION_PASSWORD="$(cat "${GCE_MIGRATION_PASSWORD_FILE:-/run/secrets/migration_password}")"
test -n "$PGPASSWORD"
test -n "$GCE_RUNTIME_PASSWORD"
test -n "$GCE_MIGRATION_PASSWORD"
export PGPASSWORD GCE_RUNTIME_PASSWORD GCE_MIGRATION_PASSWORD
exec psql -X --no-password --set=ON_ERROR_STOP=1 --file=/opt/gce/roles.sql "$@"
