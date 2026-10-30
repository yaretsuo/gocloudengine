# gocloudengine — design document

Status: draft for approval
Scope: MVP self-hosted file storage (Google Drive / Nextcloud analogue), portfolio project.
Module: `github.com/yaretsuo/gocloudengine`

## 1. Goals and constraints

- Multi-user storage with JWT auth, no public registration. Users are created via CLI.
- PostgreSQL is the only metadata store; file bytes live on the local filesystem behind a
  `Storage` interface (S3 can be added later without touching domain code).
- Streaming uploads/downloads, no whole-file buffering. Range downloads.
- Folder tree via `parent_id`, cycle-safe moves.
- Per-user quota enforced before bytes are committed, with a transactional re-check.
- Soft delete + background hard delete. Orphan reconciliation via `fsck` command.
- Clean layering: `handler -> service -> repository`, explicit interfaces, manual DI.
- Tests: unit for services/storage/auth; integration (testcontainers) for the risky paths.
- Production-shaped delivery: distroless image, compose, Makefile, CI, README + ADRs.

Non-goals (explicit): open registration, email verification, S3 backend, web UI, WebDAV,
folder sharing, versioning, previews/thumbnails, antivirus, rate limiting.

## 2. Architecture

### 2.1 Layers and dependency rule

```
cmd/app                     composition root (wiring, CLI, HTTP server, janitor)
  |
  v
internal/<domain>           handler -> service -> repository interface
  |  auth, users, files, shares
  v
internal/database           *sql.DB, transactions, migrations (pgx stdlib driver)
internal/storage            Storage interface + local FS implementation
internal/httpx              middleware, JSON/error helpers, JWT auth middleware
internal/config             env parsing + validation
internal/maintenance        janitor + fsck (depends on domain repos/storage)
```

Dependencies point inward/domain-ward. Domain services never import `net/http` except the
handler file in the same package, and never import `chi` at all. Repositories know SQL,
services know business rules, handlers know HTTP.

Interfaces are declared where they are consumed (Go idiom), e.g. `files.Service` declares
`Repository`, `shares.Service` declares `FileReader`; the concrete adapters live in the
same package (`*PostgresRepository`, `storage.Local`).

Manual DI in `cmd/app`: config -> db -> repos -> services -> handlers -> router. No wire/fx.

### 2.2 Domain packages

- `internal/users` — `User`, argon2id PHC hashing, user repository, `user create` CLI logic,
  quota reads. No HTTP handlers (no registration/login endpoints here).
- `internal/auth` — login, access JWT (HS256), opaque refresh tokens with rotation,
  reuse detection, logout, HTTP handlers. Depends on a narrow `UserStore` interface.
- `internal/files` — files + folders (one bounded context: folder_id is a file invariant),
  upload/download/metadata/list/move/rename/soft-delete, quota, pagination, handlers.
- `internal/shares` — public links, token generation/hashing, expiry, public HTTP handler.
  Depends on `files.FileReader` (metadata + `storage` open) rather than on files' internals.
- `internal/storage` — `Storage` port + `Local` adapter, storage key generation/validation.
- `internal/httpx` — router-independent middleware (`RequestID`, access log, recover,
  security headers), typed context user, JSON error mapping.
- `internal/maintenance` — retention janitor and `fsck` (orphans, missing objects, hash check).

### 2.3 Transactions (unit of work)

`internal/database` exposes:

```go
type Querier interface {
    ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
    QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
    QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

type Transactor interface {
    WithTx(ctx context.Context, fn func(ctx context.Context, q Querier) error) error
}
```

Repositories are constructed with a `Querier` and expose `WithTx(q Querier) Repository`;
`WithTx` returns a shallow copy bound to the transaction. Services own transaction
boundaries and business invariants — repositories only execute SQL.

### 2.4 Upload: two-phase write + quota

```
handler: MaxBytesReader -> MultipartReader -> part "file" (stream)
service:
  1. validate filename, resolve folder (owner-scoped)
  2. pre-check quota (quota_bytes - used_bytes), fast fail with 413
  3. key := storage.NewKey()                     // "ab/cd/<uuid>", never the filename
  4. sniff 512 bytes (bufio.Peek) -> MIME
  5. io.LimitReader(part, remaining+1) + sha256 hasher while streaming
     storage.Put(key, reader) -> tmp file -> fsync -> atomic rename
  6. if written > remaining: delete object, 413
  7. tx:
       SELECT quota_bytes FROM users WHERE id=$1 FOR UPDATE   -- serialize per user
       SELECT COALESCE(SUM(size),0) FROM files WHERE owner_id=$1 AND deleted_at IS NULL
       if size > quota-used: rollback -> delete object -> 413
       INSERT INTO files (...)
     commit
  8. any error after Put: best-effort storage.Delete(key) with a short timeout, log it
```

Trade-off: the user row lock serializes uploads of one user. That is acceptable for MVP and
makes quota exact under concurrency; per-user parallelism is not a requirement.

The pre-check is advisory (fast fail before network/disk cost); the in-tx check is
authoritative. `Content-Length` is not trusted for the decision.

### 2.5 Download and Range

`files.Service.Open` returns metadata + `io.ReadSeekCloser` + actual size. Handler uses
`http.ServeContent` (206/416, `Last-Modified`, `Content-Type`, `Content-Disposition`,
`X-Content-SHA256`). Size mismatch between DB and disk is logged as corruption and returns
500 — the service does not silently serve a truncated object.

No full SHA-256 verification on every download (would double I/O). Integrity is checked by
`app fsck`, which streams objects through SHA-256 and compares with `files.sha256`.

### 2.6 Auth

- Access token: JWT HS256, TTL 15m, claims `sub`, `iss`, `aud`, `iat`, `exp`, `jti`, `typ=access`.
  Verification pins the algorithm (`jwt.WithValidMethods`) and issuer/audience.
- Refresh token: 32 random bytes, base64url to the client; DB stores SHA-256 only.
  TTL 30d, sliding. Rotation on every refresh, same `family_id`.
- Reuse detection: presenting a revoked/rotated token revokes the whole family and returns
  401. Logout revokes the presented token (idempotent 204).
- Login always runs argon2id verification (dummy hash for unknown emails) and returns a
  generic `invalid_credentials`.
- Password hashing: argon2id, PHC string (`$argon2id$v=19$m=65536,t=2,p=4$...`), 16-byte salt,
  32-byte key, constant-time compare.

### 2.7 Authorization / IDOR

Every file/folder/share query is owner-scoped in SQL:
`WHERE id=$1 AND owner_id=$2` (and `deleted_at IS NULL`). There is no "fetch then check"
pattern. Parent folder on create/move is resolved with the same owner scope.
Foreign and non-existent resources both return **404** to avoid existence leaks.
Dedicated integration tests cover cross-user read/patch/delete/share and moving into a
foreign folder.

### 2.8 Folders: tree and cycle safety

- Move validates: target parent is owned by the caller, not deleted, and is not the folder
  itself or a descendant. Descendant check via recursive CTE over `parent_id`.
- Folder mutations lock the owner's `users` row inside the transaction; this serializes
  concurrent moves for one user and closes the check-then-update race that could create a
  cycle. Trade-off accepted for MVP.
- Delete is recursive: soft-delete the folder subtree, then all non-deleted files in it.
- Unique name per `(owner_id, parent_id, lower(name))` among non-deleted folders. Files may
  share names (Drive-like), folders may not.

### 2.9 Soft delete, janitor, orphans

- `DELETE /files/{id}` sets `deleted_at`; bytes stay on disk for `TRASH_RETENTION` (7d).
- Janitor ticker (`JANITOR_INTERVAL`, 15m): hard-deletes expired soft-deleted files in
  batches (`FOR UPDATE SKIP LOCKED`), deleting the object first and the row second; a failed
  object delete leaves the row for the next run. Then removes empty soft-deleted folders
  bottom-up, expired refresh-token families, expired share rows, and stale `.tmp/` upload
  files (older than 24h).
- `app fsck` reports:
  - objects on disk with no DB row (orphans; `--delete-orphans --grace=1h` removes old ones),
  - DB rows whose object is missing (`missing`),
  - size/hash mismatches (`corrupt`).
  It never deletes metadata automatically. Missing objects make downloads return 500 and are
  visible in logs/metrics-friendly output.

### 2.10 Public shares

- `POST /files/{id}/shares` verifies file ownership first; a foreign or deleted file yields 404
  and no row. TTL defaults to 7 days, is capped at 90 days, and is requested with
  `expires_in_seconds`.
- Token: 32 bytes from `crypto/rand`, base64url. The database stores only `sha256(token)`;
  the raw token and full URL are returned exactly once.
- Public `GET /s/{token}` resolves the token with `expires_at > now` and joins `files` with
  `deleted_at IS NULL`, then opens the object through the files service. Unknown, expired,
  revoked and deleted-file links are all 404 and support Range via `http.ServeContent`.
- Revoke is a row delete scoped through `shares.file_id -> files.owner_id`; a foreign share
  id is 404. Expired share rows are removed by the janitor.

### 2.11 Timeouts, shutdown, logging

- `http.Server`: `ReadHeaderTimeout=10s`, `IdleTimeout=60s`, no `WriteTimeout` (would kill
  large downloads). DB-only handlers wrap `r.Context()` with a short timeout (5–10s).
  Streaming handlers rely on client cancellation and request body limits.
- `signal.NotifyContext(SIGINT, SIGTERM)` -> `Server.Shutdown` (15s), stop janitor, close DB.
- `slog` JSON (prod) / text (dev); request logs include request_id, method, route pattern,
  status, duration, user_id. Secrets, tokens, passwords and file content are never logged.

## 3. Project tree

```
gocloudengine/
├── cmd/app/
│   ├── main.go              # CLI: serve | migrate up/down | user create | fsck | healthcheck
│   ├── serve.go             # composition root, HTTP server, janitor lifecycle
│   ├── user.go              # CLI user creation (email, password, quota)
│   └── migrate.go           # migrate up/down/version
├── internal/
│   ├── auth/
│   │   ├── service.go       # login/refresh/logout, rotation, reuse detection
│   │   ├── tokens.go        # JWT issue/verify, opaque refresh token helpers
│   │   ├── repository.go    # refresh_tokens SQL
│   │   ├── handlers.go      # /auth/login|refresh|logout
│   │   └── service_test.go
│   ├── users/
│   │   ├── user.go
│   │   ├── repository.go
│   │   ├── password.go      # argon2id PHC
│   │   ├── service.go       # Create (CLI), quota info
│   │   └── password_test.go
│   ├── files/
│   │   ├── file.go          # File, Folder, domain errors
│   │   ├── repository.go    # files/folders SQL, cursor pagination
│   │   ├── service.go       # upload/download/quota/tree/soft delete
│   │   ├── handlers.go
│   │   ├── pagination.go    # opaque keyset cursor
│   │   ├── service_test.go  # fakes: storage + repo
│   │   └── pagination_test.go
│   ├── shares/
│   │   ├── share.go
│   │   ├── token.go         # 32-byte tokens, SHA-256 at rest
│   │   ├── repository.go
│   │   ├── service.go
│   │   ├── handlers.go      # owner API + public /s/{token}
│   │   └── service_test.go
│   ├── storage/
│   │   ├── storage.go       # Storage port, Object, key gen/validation
│   │   ├── local.go         # atomic Put, os.Root, fsync, Walk, temp cleanup
│   │   └── local_test.go
│   ├── maintenance/
│   │   ├── janitor.go
│   │   ├── janitor_test.go
│   │   ├── fsck.go
│   │   └── fsck_test.go
│   ├── httpx/
│   │   ├── middleware.go    # request id, slog access log, recover, security headers
│   │   ├── auth.go          # Bearer JWT middleware, context user ID
│   │   ├── respond.go       # JSON, domain error -> HTTP mapping
│   │   └── respond_test.go
│   ├── apperr/              # status/code error vocabulary shared by all layers
│   ├── config/config.go
│   └── database/
│       ├── db.go            # sql.Open("pgx"), pool tuning, Ping
│       ├── tx.go            # Querier/Transactor
│       ├── migrate.go       # go:embed + golang-migrate
│       └── migrations/
│           ├── 000001_users.up.sql / .down.sql
│           ├── 000002_refresh_tokens.up.sql / .down.sql
│           ├── 000003_folders_files.up.sql / .down.sql
│           └── 000004_shares.up.sql / .down.sql
├── test/integration/
│   ├── main_test.go         # testcontainers postgres, migrate, app harness, truncate helper
│   ├── auth_test.go         # login/refresh rotation/reuse/logout
│   ├── upload_test.go       # success, quota, DB-failure rollback
│   ├── idor_test.go         # cross-user access matrix
│   ├── range_test.go        # 206/416
│   └── folders_test.go      # tree, cycle rejection, recursive soft delete
├── docs/
│   ├── DESIGN.md
│   └── adr/0001..0005-*.md
├── .github/workflows/ci.yml
├── .env.example
├── .golangci.yml
├── Dockerfile
├── docker-compose.yml
├── Makefile
├── go.mod / go.sum
└── README.md
```

## 4. Database schema

Migrations are embedded with `//go:embed` and applied by `app migrate` (golang-migrate,
`database/postgres` driver on top of `database/sql` + pgx stdlib).

### 000001_users

```sql
CREATE TABLE users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email         text NOT NULL,
    password_hash text NOT NULL,
    quota_bytes   bigint NOT NULL DEFAULT 5368709120 CHECK (quota_bytes >= 0),
    created_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT users_email_normalized CHECK (email = lower(email)),
    CONSTRAINT users_email_nonempty  CHECK (email <> '')
);

CREATE UNIQUE INDEX users_email_key ON users (email);
```

### 000002_refresh_tokens

```sql
CREATE TABLE refresh_tokens (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    family_id  uuid NOT NULL,
    token_hash bytea NOT NULL CHECK (octet_length(token_hash) = 32),
    user_agent text NOT NULL DEFAULT '',
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX refresh_tokens_hash_key ON refresh_tokens (token_hash);
CREATE INDEX refresh_tokens_user_idx ON refresh_tokens (user_id);
CREATE INDEX refresh_tokens_family_idx ON refresh_tokens (family_id);
CREATE INDEX refresh_tokens_expires_idx ON refresh_tokens (expires_at)
    WHERE revoked_at IS NULL;
```

### 000003_folders_files

```sql
CREATE TABLE folders (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id   uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    parent_id  uuid REFERENCES folders(id) ON DELETE CASCADE,
    name       text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 255),
    created_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz,
    CONSTRAINT folders_no_self_parent CHECK (id <> parent_id)
);

CREATE INDEX folders_owner_parent_idx ON folders (owner_id, parent_id)
    WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX folders_unique_name_idx
    ON folders (owner_id, COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid), lower(name))
    WHERE deleted_at IS NULL;

CREATE TABLE files (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    folder_id   uuid REFERENCES folders(id) ON DELETE SET NULL,
    name        text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 255),
    size        bigint NOT NULL CHECK (size >= 0),
    mime        text NOT NULL,
    sha256      bytea NOT NULL CHECK (octet_length(sha256) = 32),
    storage_key text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    deleted_at  timestamptz
);

CREATE UNIQUE INDEX files_storage_key_key ON files (storage_key);
CREATE INDEX files_owner_created_idx ON files (owner_id, created_at DESC, id DESC)
    WHERE deleted_at IS NULL;
CREATE INDEX files_folder_created_idx ON files (folder_id, created_at DESC, id DESC)
    WHERE deleted_at IS NULL;
CREATE INDEX files_owner_quota_idx ON files (owner_id) INCLUDE (size)
    WHERE deleted_at IS NULL;
CREATE INDEX files_deleted_idx ON files (deleted_at)
    WHERE deleted_at IS NOT NULL;
```

### 000004_shares

```sql
CREATE TABLE shares (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    file_id    uuid NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    token_hash bytea NOT NULL CHECK (octet_length(token_hash) = 32),
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX shares_token_hash_key ON shares (token_hash);
CREATE INDEX shares_file_idx ON shares (file_id);
CREATE INDEX shares_expires_idx ON shares (expires_at);
```

Notes / deliberate deviations from the brief:

- `folders.deleted_at` added: soft delete must cover folders, otherwise deleting a folder
  leaves live children pointing at a dead parent.
- `shares.token` is stored as `token_hash` (SHA-256 of the URL token). A DB dump cannot be
  used to open public links; lookup still uses a unique index. The raw token is returned once.
- `files.sha256` is `bytea(32)`, not hex text; the API exposes hex.
- Refresh tokens need more than `(id, user_id, token)`: family and revocation columns make
  rotation/reuse detection possible.
- Down migrations drop tables in reverse dependency order (`shares`, `files`, `folders`,
  `refresh_tokens`, `users`).

## 5. HTTP API

All owner endpoints require `Authorization: Bearer <access_token>` and return JSON.
Errors: `{"error":{"code":"not_found","message":"file not found"}}`.

```
GET    /healthz                     liveness (no DB)
GET    /readyz                      DB ping + storage root writable
POST   /api/v1/auth/login           {email,password} -> tokens
POST   /api/v1/auth/refresh         {refresh_token} -> rotated tokens
POST   /api/v1/auth/logout          {refresh_token} -> 204 (idempotent)

GET    /api/v1/me                   {id,email,quota_bytes,used_bytes}

POST   /api/v1/folders              {name,parent_id?}
GET    /api/v1/folders?parent_id=   list (array, cap 1000 -> 409 beyond)
PATCH  /api/v1/folders/{id}         {name?,parent_id?} (move + cycle check)
DELETE /api/v1/folders/{id}         recursive soft delete

POST   /api/v1/files?folder_id=     multipart/form-data, part "file" (streamed)
GET    /api/v1/files?folder_id=&limit=&cursor=   keyset pagination
GET    /api/v1/files/{id}           metadata
GET    /api/v1/files/{id}/content   Range-capable stream
PATCH  /api/v1/files/{id}           {name?,folder_id?}
DELETE /api/v1/files/{id}           soft delete

POST   /api/v1/files/{id}/shares    {expires_in_seconds?} -> {id,file_id,token,url,expires_at}
DELETE /api/v1/shares/{id}          revoke

GET    /s/{token}                   public download (Range, expiry checked, no auth)
```

Status codes: 200/201/204; 400 validation; 401 auth; 403 (not used for ownership — 404);
404 not found or foreign; 409 cycle/duplicate name; 413 quota/payload; 500 internal.

Keyset pagination: `ORDER BY created_at DESC, id DESC`, cursor is base64url of
`<unix_micro>:<uuid>`, fetch `limit+1` to compute `next_cursor`. No offset scans.

## 6. Security checklist

- Storage keys are server-generated UUID paths (`ab/cd/uuid`), never user names.
  `Storage` accepts only `^[0-9a-f]{2}/[0-9a-f]{2}/[0-9a-f-]{36}$`; `Local` additionally uses
  `os.Root` and a `filepath.Rel` containment check as defense in depth.
- Filenames: trim, reject empty / >255 bytes / invalid UTF-8 / NUL / control / bidi override
  characters / `/` / `\` / `.` / `..`; Unicode NFC normalization; basename of client path.
  Names are display metadata only — never a filesystem path.
- JWT secret must be >=32 bytes, validated at startup. Only HS256 accepted.
- Share/refresh tokens: 32 bytes from `crypto/rand`; only hashes at rest; expiry checked in SQL.
- `http.MaxBytesReader` on uploads; `MaxUploadBytes` per request; quota enforced again in tx.
- No secrets/tokens/passwords in logs; generic login errors; argon2 dummy verify.
- `Content-Disposition: attachment; filename*=UTF-8''...` for downloads to avoid HTML sniffing;
  `X-Content-Type-Options: nosniff`.
- All SQL is parameterized; no string concatenation of user input.

## 7. Configuration

| env | default | notes |
|---|---|---|
| `APP_ADDR` | `:8080` | listen address |
| `DATABASE_URL` | — | required, `postgres://...` |
| `JWT_SECRET` | — | required, >=32 bytes |
| `STORAGE_ROOT` | `./data` | created at startup, 0750 |
| `ACCESS_TOKEN_TTL` | `15m` | |
| `REFRESH_TOKEN_TTL` | `720h` | sliding |
| `MAX_UPLOAD_BYTES` | `1GiB` | per file |
| `DEFAULT_QUOTA_BYTES` | `5GiB` | for CLI-created users |
| `TRASH_RETENTION` | `168h` | before hard delete |
| `JANITOR_INTERVAL` | `15m` | |
| `SHUTDOWN_TIMEOUT` | `15s` | |
| `LOG_LEVEL` | `info` | `debug/info/warn/error` |

`godotenv` is loaded only when `.env` exists (dev convenience); real env always wins.
`.env.example` documents every variable.

## 8. Testing strategy

Unit (`go test ./...`, no Docker):

- `users/password` — argon2id roundtrip, wrong password, malformed PHC.
- `auth` — token issue/verify, expired token, wrong algorithm, refresh rotation + reuse
  detection with a fake token repo, logout idempotency.
- `files` — upload success (key != filename, hash/size), quota pre-check, quota re-check in
  tx, cleanup on repo failure, folder cycle check, IDOR at service boundary, pagination cursor.
- `shares` — expiry, token hashing, foreign file rejection.
- `storage` — Put/Open/Delete/Walk, atomicity, key validation (traversal, NUL, absolute,
  backslash), filename sanitization.
- `httpx` — error mapping, JWT middleware (missing/bad/expired).

Integration (`go test -tags=integration ./test/integration`, testcontainers + postgres:17):

- shared container in `TestMain`, migrations from the embedded FS, truncate between tests.
- upload success: 201, DB row, object exists under `storage_key`, SHA-256 matches, original
  filename not on disk.
- quota exceeded: 413, no DB row, no object; exact boundary accepted.
- DB failure during insert (repo decorator returning an error): 500, object removed
  (two-phase rollback), no row.
- IDOR matrix: user B gets 404 on GET/PATCH/DELETE/content/share of A's file; list is empty;
  A's file and object untouched; B cannot move a file into A's folder.
- Range: `bytes=0-9` -> 206 + `Content-Range` + exact bytes; invalid range -> 416.
- folders: create nested, move, cycle -> 409, recursive soft delete hides subtree.
- auth: login, refresh rotation (old token rejected), reuse revokes family, logout.

CI: `go vet`, `golangci-lint`, `go test -race ./...`, integration job (Ubuntu runner has
Docker), `docker build`.

## 9. Operations

- Multi-stage Dockerfile: `golang:1.27-alpine` builder (`CGO_ENABLED=0`, `-trimpath`,
  `-ldflags="-s -w"`) -> `gcr.io/distroless/static-debian12:nonroot`; data volume `/data`.
- `app healthcheck` subcommand performs `GET /healthz` (distroless has no curl/wget).
- compose: `postgres:17-alpine` (healthcheck) + one-shot `migrate` service + `app`
  (`depends_on: migrate: service_completed_successfully`), named volumes `pgdata`, `files`.
- Metadata/temp filesystem and uploads share the data volume; `Storage` root is
  `$STORAGE_ROOT/objects`, temp is `$STORAGE_ROOT/tmp`.
- Makefile: `run`, `build`, `test`, `test-integration`, `migrate-up`, `migrate-down`, `lint`,
  `docker-build`, `cover`.

## 10. README / ADR plan

README: badges, features, architecture diagram, quickstart (compose), local dev, CLI user
creation, full API reference with `curl` examples, configuration table, testing, limitations
("What's NOT in MVP"), roadmap ("What I'd do next").

ADRs:
1. pgx stdlib + database/sql, no ORM — explicit SQL, predictable performance, easy tracing.
2. Local FS behind `Storage` — zero external deps for self-hosting; S3 is an adapter later.
3. chi instead of Gin/Echo/Fiber — stdlib-compatible `net/http`, tiny surface, no magic.
4. CLI-only users — closed multi-tenant storage, no registration surface to secure.
5. Two-phase write + soft delete + janitor/fsck — consistency without distributed
   transactions; explicit reconciliation for the unavoidable crash window.

## 11. Open points to confirm

1. Deliberate schema deviations: `folders.deleted_at`, hashed share token, extended
   `refresh_tokens`. Recommended (see notes in §4).
2. Keyset pagination (recommended) vs simple `offset/limit`.
3. Go 1.27 in `go.mod`/Dockerfile (matches the local toolchain) vs pinning an older stable.
4. Foreign resources return 404 (recommended) rather than 403.
5. Delivery order after approval: auth -> users/CLI -> files -> folders -> shares ->
   integration tests -> ops/README.

## 12. Delivery plan

1. Scaffold: go.mod, config, database/migrations, storage, httpx skeleton, healthz, Makefile.
2. Auth + users CLI, unit tests.
3. Files upload/download/list/rename/move/delete, quota, unit tests.
4. Folders tree + cycle protection.
5. Shares + public links.
6. Integration tests (testcontainers), janitor/fsck tests.
7. Dockerfile, compose, CI, README, ADRs; `golangci-lint` clean.
