#!/usr/bin/env bash
# Disposable RC4.7 fixtures. Ctrl-C stops the app and removes this stand.
set -euo pipefail

repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
stand=$(mktemp -d /tmp/gce-rc47.XXXXXX)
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

(cd "$repo" && GOCACHE=${GOCACHE:-/tmp/gce-rc47-cache} go build -mod=readonly -o "$stand/app" ./cmd/app)
cd "$stand"
initdb -D pg -A trust -U fixture --no-locale -E UTF8 >/dev/null
pg_ctl -D pg -l postgres.log -o "-k $stand -c listen_addresses='' -c shared_buffers=64MB -c max_connections=12" -w start >/dev/null ||
  { cat postgres.log >&2; exit 1; }

url=http://127.0.0.1:18053
owner_db="postgres://fixture@/postgres?host=$stand&sslmode=disable"
runtime_db="postgres://gce_runtime@/postgres?host=$stand&sslmode=disable"
token=$(openssl rand -hex 32)
hash=$(printf '%s' "$token" | sha256sum | cut -d ' ' -f1)
jwt_secret=$(openssl rand -hex 32)
user=motion-user@example.invalid
admin=motion-admin@example.invalid
user_password='RC47-User-Fixture!'
admin_password='RC47-Admin-Fixture!'
admin_totp=JBSWY3DPEHPK3PXP
mkdir storage
app_env=(env -i "PATH=$PATH" "DATABASE_URL=$runtime_db" "JWT_SECRET=$jwt_secret"
  "STORAGE_ROOT=$stand/storage" APP_ENV=oci "SETUP_TOKEN_HASH=$hash" APP_ADDR=127.0.0.1:18053 "PUBLIC_BASE_URL=$url"
  GOMAXPROCS=1 GOMEMLIMIT=304MiB DB_MAX_OPEN_CONNS=6 DB_MAX_IDLE_CONNS=2 ARGON2_MAX_CONCURRENT=1
  ARGON2_RECLAIM_HEAP=true UPLOAD_ROLLOUT_ENABLED=true UPLOAD_JOURNAL_MAX_BYTES=1073741824)

env -i "PATH=$PATH" "DATABASE_URL=$owner_db" "JWT_SECRET=$jwt_secret" "STORAGE_ROOT=$stand/storage" ./app migrate up
GCE_RUNTIME_PASSWORD="$(openssl rand -hex 24)" GCE_MIGRATION_PASSWORD="$(openssl rand -hex 24)" \
  psql "$owner_db" -Xq -v ON_ERROR_STOP=1 -f "$repo/deploy/postgres/roles.sql" -f "$repo/deploy/oci/installation.sql" >/dev/null

"${app_env[@]}" ./app serve > app.log 2>&1 &
app_pid=$!
for ((i=0; i<100; i++)); do
  if ! kill -0 "$app_pid" 2>/dev/null; then cat app.log >&2; exit 1; fi
  # Only probe HTTP once this process has bound the port.
  if grep -q 'server listening' app.log && curl -fsS "$url/readyz" >/dev/null 2>&1; then break; fi
  sleep .1
done
if ! grep -q 'server listening' app.log || ! curl -fsS "$url/readyz" >/dev/null; then
  cat app.log >&2
  exit 1
fi
setup_status=$(curl -sS -o /dev/null -w '%{http_code}' --data-urlencode "token=$token" \
  --data-urlencode "email=$admin" --data-urlencode "password=$admin_password" --data-urlencode "confirm_password=$admin_password" "$url/setup")
[[ $setup_status == 303 ]] || { printf 'Setup returned HTTP %s\n' "$setup_status" >&2; exit 1; }
printf '%s\n' "$user_password" | "${app_env[@]}" ./app user create --email "$user" --password-stdin >/dev/null

psql "$owner_db" -Xq -v ON_ERROR_STOP=1 -v "user_email=$user" -v "admin_email=$admin" -v "admin_totp=$admin_totp" <<'SQL'
UPDATE users SET password_change_required=false WHERE email=:'user_email';
UPDATE users SET otp_secret=:'admin_totp' WHERE email=:'admin_email';
INSERT INTO folders(owner_id, name) SELECT id, 'Fixture folder ' || i
  FROM users CROSS JOIN generate_series(1, 105) i WHERE email=:'user_email';
INSERT INTO folders(owner_id, name) SELECT id, repeat('Long folder name ', 10) FROM users WHERE email=:'user_email';
INSERT INTO folders(owner_id, parent_id, name)
  SELECT f.owner_id, f.id, 'Nested fixture folder' FROM folders f JOIN users u ON u.id=f.owner_id
  WHERE u.email=:'user_email' AND f.name='Fixture folder 1';
INSERT INTO folders(owner_id, name, deleted_at) SELECT id, 'Restore or delete fixture', now() FROM users WHERE email=:'user_email';
INSERT INTO users(email, password_hash, quota_bytes)
  VALUES (repeat('long.', 12) || 'account@example.invalid', 'unused', 9223372036854775807);
SQL

access=$(curl -fsS -H 'Content-Type: application/json' \
  --data "{\"email\":\"$user\",\"password\":\"$user_password\"}" "$url/api/v1/auth/login" |
  python3 -c 'import json, sys; print(json.load(sys.stdin)["access_token"])')
for fixture in "Preview.jpg=$repo/docs/design/rc4/prototype/dashboard-reference.jpg" "Preview.pdf=$repo/test/acceptance/fixtures/preview.pdf"; do
  curl -fsS -H "Authorization: Bearer $access" -F "file=@${fixture#*=};filename=${fixture%%=*}" "$url/api/v1/files" >/dev/null
done
printf '%01537d\n' 0 > long.txt
name="$(printf 'Long-file-name-%.0s' {1..9}).txt"
file_id=$(curl -fsS -H "Authorization: Bearer $access" -F "file=@long.txt;filename=$name" "$url/api/v1/files" |
  python3 -c 'import json, sys; print(json.load(sys.stdin)["id"])')
curl -fsS -H "Authorization: Bearer $access" -H 'Content-Type: application/json' --data '{}' \
  "$url/api/v1/files/$file_id/shares" >/dev/null

printf '%s\n' "$url/login" "$user / $user_password" "$admin / $admin_password / TOTP $admin_totp (SHA-1, 6 digits, 30 seconds)"
wait "$app_pid"
