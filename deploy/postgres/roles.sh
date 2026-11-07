#!/bin/sh
set -eu
export PGPASSWORD="$(cat /run/secrets/db_admin_password)"
export GCE_RUNTIME_PASSWORD="$(cat /run/secrets/runtime_password)"
export GCE_MIGRATION_PASSWORD="$(cat /run/secrets/migration_password)"
test -n "$PGPASSWORD" && test -n "$GCE_RUNTIME_PASSWORD" && test -n "$GCE_MIGRATION_PASSWORD"
exec psql -X --no-password --set=ON_ERROR_STOP=1 --file=/opt/gce/roles.sql
