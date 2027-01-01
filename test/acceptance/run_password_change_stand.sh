#!/usr/bin/env bash
# Start a disposable, loopback-only account settings fixture. Ctrl-C cleans it up.
set -euo pipefail

repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
stand=$(mktemp -d /tmp/gce-rc461-browser.XXXXXX)
app_pid=
cleanup() {
  if [[ -n $app_pid ]]; then
    kill "$app_pid" 2>/dev/null || true
    wait "$app_pid" 2>/dev/null || true
  fi
  pg_ctl -D "$stand/pg" -m fast -w stop >/dev/null 2>&1 || true
  rm -rf -- "$stand"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
umask 077

if [[ -n ${GCE_PASSWORD_STAND_BINARY:-} ]]; then
  cp -- "$GCE_PASSWORD_STAND_BINARY" "$stand/app"
else
  (cd "$repo" && GOCACHE=${GOCACHE:-/tmp/gce-rc461-cache} GOMAXPROCS=1 go build -mod=readonly -o "$stand/app" ./cmd/app)
fi

cd "$stand"
initdb -D pg -A trust -U fixture --no-locale -E UTF8 >/dev/null
pg_ctl -D pg -l postgres.log -o "-k $stand -c listen_addresses='' -c shared_buffers=64MB -c max_connections=12" -w start >/dev/null ||
  { cat postgres.log >&2; exit 1; }

owner_db="postgres://fixture@/postgres?host=$stand&sslmode=disable"
runtime_db="postgres://gce_runtime@/postgres?host=$stand&sslmode=disable"
addr="127.0.0.1:${GCE_PASSWORD_STAND_PORT:-18050}"
url="http://$addr"
token=$(openssl rand -hex 32)
hash=$(printf '%s' "$token" | sha256sum | cut -d ' ' -f1)
jwt_secret=$(openssl rand -hex 32)
mkdir storage
app_env=(env -i "PATH=$PATH" "DATABASE_URL=$runtime_db" "JWT_SECRET=$jwt_secret"
  "STORAGE_ROOT=$stand/storage" APP_ENV=oci "SETUP_TOKEN_HASH=$hash" "APP_ADDR=$addr" "PUBLIC_BASE_URL=$url"
  GOMAXPROCS=1 GOMEMLIMIT=304MiB DB_MAX_OPEN_CONNS=6 DB_MAX_IDLE_CONNS=2 ARGON2_MAX_CONCURRENT=1
  ARGON2_RECLAIM_HEAP=true UPLOAD_ROLLOUT_ENABLED=true UPLOAD_JOURNAL_MAX_BYTES=1073741824)

env -i "PATH=$PATH" "DATABASE_URL=$owner_db" "JWT_SECRET=$jwt_secret" "STORAGE_ROOT=$stand/storage" ./app migrate up
GCE_RUNTIME_PASSWORD="$(openssl rand -hex 24)" GCE_MIGRATION_PASSWORD="$(openssl rand -hex 24)" \
  psql "$owner_db" -Xq -v ON_ERROR_STOP=1 -f "$repo/deploy/postgres/roles.sql" -f "$repo/deploy/oci/installation.sql" >/dev/null

"${app_env[@]}" ./app serve > app.log 2>&1 &
app_pid=$!
for ((i=0; i<100; i++)); do
  if ! kill -0 "$app_pid" 2>/dev/null; then cat app.log >&2; exit 1; fi
  if curl -fsS "$url/readyz" >/dev/null 2>&1; then break; fi
  sleep .1
done
curl -fsS "$url/readyz" >/dev/null || { cat app.log >&2; exit 1; }
setup_status=$(curl -sS -o /dev/null -w '%{http_code}' --data-urlencode "token=$token" \
  --data-urlencode email=admin-password@example.invalid --data-urlencode 'password=RC46d1-Admin-Only!' --data-urlencode 'confirm_password=RC46d1-Admin-Only!' "$url/setup")
[[ $setup_status == 303 ]] || { printf 'Setup returned HTTP %s\n' "$setup_status" >&2; exit 1; }

for email in password@example.invalid password-2fa@example.invalid password-temporary@example.invalid; do
  printf '%s\n' 'RC46d1-Fixture!' |
    "${app_env[@]}" ./app user create --email "$email" --password-stdin >/dev/null
done
# Prepare the disposable accounts without spending the live login rate budget.
psql "$owner_db" -Xq -v ON_ERROR_STOP=1 <<'SQL'
UPDATE users SET password_change_required=false WHERE email IN ('password@example.invalid', 'password-2fa@example.invalid');
UPDATE users SET otp_secret='JBSWY3DPEHPK3PXP' WHERE email='password-2fa@example.invalid';
SQL

printf '%s\n' "$url/settings/2fa#password-settings" \
  'password@example.invalid / RC46d1-Fixture!' \
  'password-2fa@example.invalid / RC46d1-Fixture! / TOTP JBSWY3DPEHPK3PXP (SHA-1, 6 digits, 30 seconds)' \
  'password-temporary@example.invalid / RC46d1-Fixture! (temporary)'
wait "$app_pid"
