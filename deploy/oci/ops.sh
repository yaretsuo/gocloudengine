#!/bin/sh
set -eu
umask 077

case "${1:-}" in
    backup|restore) ;;
    *) echo "usage: backup or restore" >&2; exit 1 ;;
esac

die() { echo "$*" >&2; exit 1; }
sql() { psql -X -qAt --no-password --set=ON_ERROR_STOP=1 -c "$1"; }

dsn=$(cat "$DATABASE_URL_FILE")
password=${dsn#postgresql://gce_migration:}
PGPASSWORD=${password%%@*}
export PGPASSWORD
test -n "$PGPASSWORD"

exec 9>/data/.gce-deploy.lock
flock -xn 9 || die "Deployment storage is busy. Stop app and other operators first."
test ! -e /data/.gce-restore-incomplete || die "Use a fresh project after an incomplete restore."

test "$(sql "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type='client backend'")" = 0 ||
    die "Stop other database clients first."
test "$(sql "SELECT count(*) FROM pg_prepared_xacts WHERE database=current_database()")" = 0 ||
    die "Resolve prepared database transactions first."

work=$(mktemp -d /work/backup.XXXXXXXX)
trap 'rm -rf -- "$work"' EXIT
trap 'exit 1' HUP INT TERM
cd "$work"

check_state() {
    test "$(sql "SELECT version::text||':'||dirty::text FROM public.schema_migrations")" = 23:false ||
        die "Backup and restore require clean schema 23."
}

if test "$1" = backup; then
    check_state
    /app fsck --grace 0s >&2
    pg_dump --no-password --format=custom --no-owner --no-acl --file=database.dump
    tar -C /data -cf storage.tar objects
    sha256sum database.dump storage.tar > SHA256SUMS
    tar -cf - database.dump storage.tar SHA256SUMS
    exit
fi

/app deployment-unpack bundle "$work"
sha256sum database.dump storage.tar | cmp -s SHA256SUMS - || die "Backup checksum mismatch."
pg_restore --list database.dump >/dev/null
test "$(sql "SELECT to_regnamespace('gce_deploy') IS NULL AND NOT EXISTS (
    SELECT FROM pg_class WHERE relnamespace='public'::regnamespace
    UNION ALL SELECT FROM pg_proc WHERE pronamespace='public'::regnamespace)")" = t ||
    die "Restore requires a fresh database. Start only db-bootstrap before restoring."
test -z "$(find /data -mindepth 1 ! -name .keep ! -name .gce-deploy.lock -print -quit)" ||
    die "Restore requires an empty storage volume."

touch /data/.gce-restore-incomplete
sync -f /data
/app deployment-unpack storage /data < storage.tar
pg_restore --no-password --single-transaction --exit-on-error --no-owner --no-acl \
    --dbname="$PGDATABASE" database.dump
check_state
# The target has its own signing key and uses new login sessions.
sql "UPDATE public.personal_api_keys SET revoked_at=clock_timestamp(),revocation_reason='restore' WHERE revoked_at IS NULL; DELETE FROM public.personal_api_keys; TRUNCATE public.refresh_tokens"
/app fsck --grace 0s
sync -f /data
rm /data/.gce-restore-incomplete
sync -f /data
