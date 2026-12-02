# gocloudengine — design document

Status: original MVP design, updated through B7; implementation details in A02/B1–B7 documents take precedence.
Scope: MVP self-hosted file storage (Google Drive / Nextcloud analogue), portfolio project.
Module: `github.com/yaretsuo/gocloudengine`

## 1. Goals and constraints

- Multi-user storage with JWT auth, no public registration. Users are created via CLI.
- PostgreSQL is the only metadata store; file bytes live on the local filesystem behind a
  `Storage` interface. Network storage needs explicit seek, lifetime, publication and maintenance contracts; S3 is not a drop-in adapter.
- Server-side streaming uploads and downloads with Range support. Browser-native downloads stream directly. PDF preview uses bounded Range reads and image preview uses a bounded Blob.
- Folder tree via `parent_id`, cycle-safe moves.
- Per-user quota enforced before bytes are committed, with a transactional re-check.
- Soft delete + background hard delete. Orphan reconciliation via `fsck` command.
- Clean layering: `handler -> service -> repository`, explicit interfaces, manual DI.
- Tests: unit for services/storage/auth; integration (testcontainers) for the risky paths.
- Production-shaped delivery: distroless image, compose, Makefile, CI, README + ADRs.

Original MVP non-goals included web UI, previews and rate limiting; these are now implemented. Open registration, email verification, S3, WebDAV, folder sharing, versioning, thumbnails and antivirus remain outside the implemented scope.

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

### 2.4 Upload: journaled admission, publication and finalization

The implemented protocol is [A02](A02_DESIGN.md), extended with atomic byte/count
reservations and process budgets in [B3](B3_IMPLEMENTATION.md), and local fsync
ordering/uncertain publication in [B6](B6_IMPLEMENTATION.md).

T1 takes the owner lock and commits a pending intent/reservation before storage I/O.
The body streams without SQL locks. Publication never overwrites an existing key.
T2 atomically creates file metadata and marks the journal committed, converting the
reservation without double charging. T3 resolves errors against the primary.
An unknown COMMIT is never permission to delete a blob. Cleanup requires confirmed
aborted state and no file references; expiry alone never proves a writer stopped.
Content-Length is not authoritative. The rollout gate defaults off.

### 2.5 Download and Range

`files.Service.Download` returns metadata + `io.ReadSeekCloser` + actual size. The caller owns/closes the reader after HEAD/Range/error handling; acquisition context cancellation does not invalidate it. Handler uses
`httpx.ServeDownload` / `http.ServeContent` (206/416, `Last-Modified`, `Content-Type`, `Content-Disposition`,
`X-Content-SHA256`). Size mismatch between DB and disk is logged as corruption and returns
500 — the service does not silently serve a truncated object.

No full SHA-256 verification on every download (would double I/O). Integrity is checked by
`app fsck`, which streams objects through SHA-256 and compares with `files.sha256`.

### 2.6 Auth

- Access token: JWT HS256, TTL 15m, claims `sub`, `iss`, `aud`, `iat`, `exp`, `jti`, `typ=access`.
  Verification pins the algorithm (`jwt.WithValidMethods`) and issuer/audience.
- Refresh token: 32 random bytes, base64url to the client; DB stores SHA-256 only.
  TTL 30d, capped by the absolute family lifetime (default 30d). Rotation keeps `family_id`; used/revoked evidence survives while descendants can be live.
- Reuse detection: presenting a revoked/rotated token revokes the whole family and returns
  401. Logout revokes the family (idempotent 204).
- B4 JWT security_version/MFA checks and PostgreSQL TOTP step consumption enforce factor-change revocation and replay protection across instances. Browser refresh uses Web Locks, durable intent and an epoch barrier; see [B4](B4_IMPLEMENTATION.md).
- Login uses bounded Argon2 slots/queue (dummy hash for unknown emails) and returns a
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

- File deletion sets `deleted_at` and records its original path. Folder deletion marks the active subtree with its deleted root ID. The quota retains all file rows until physical cleanup finishes.
- Restore acquires the owner row lock at READ COMMITTED and validates retention, purge state and destination. The same transaction restores the selected records and revokes their public links.
- Janitor scans bounded keyset batches and rechecks victims under the owner lock. For files it commits a purge marker for the standalone file or the entire deletion batch before attempting durable unlink. It rechecks the marker and victim before unlinking, then removes the file row. An unlink or SQL failure leaves the marker in force.
- Empty folders are removed bottom-up, atomically marking their batch root if one remains. Separate bounded cleanup handles expired refresh-token families and public links. See [Beta 5](BETA5_IMPLEMENTATION.md) for retention and upgrade behavior.
- `app fsck` reports:
  - untracked objects with fresh file/journal reference checks (report only; `--delete-orphans` is rejected),
  - DB rows whose object is missing (`missing`),
  - size/hash mismatches (`corrupt`).
  Metadata is read in keyset batches and examples are capped. It never deletes metadata or blobs. Missing objects make downloads return 500 and are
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
  Uploads have idle/hard/rate budgets; downloads have renewable write-idle deadlines,
  a 12h hard limit, and final buffered output is flushed under deadline.
- Shutdown stops admission, cancels and joins handlers/maintenance before closing DB/storage; production stop_grace_period covers the configured shutdown budget.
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
│       ├── migrate.go       # embedded PostgreSQL migration runner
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

Migrations are embedded with `//go:embed` and applied by `app migrate` using the
PostgreSQL runner in `internal/database`. It owns a dedicated pgx session, preserves
the historical advisory-lock key and `schema_migrations(version, dirty)` table,
and commits dirty state before executing each whole SQL file. The caller's
`database/sql` pool remains open. Current schema is 12 (24 unchanged SQL files).
Clean schemas 1–11 upgrade normally; clean 12 is a no-op. Dirty targets, including
`(-1,true)` after failed Down 1, are preserved and block further mutations.
Unknown COMMIT never authorizes automatic replay or clearing dirty: inspect the
primary state and schema or use paired recovery. Each file has separate committed
dirty, SQL transaction and clean-state boundaries; cancellation is not rollback proof.
The CLI has no Force operation. Application rollback on a compatible clean schema
uses the prior image without Down/Reset. See [B7.9 acceptance and recovery](B7_IMPLEMENTATION.md#b79--final-acceptance-audit);
B7.6 below it records the implementation and historical validation results.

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
POST   /api/v1/auth/login           {email,password,totp_code?} -> tokens
POST   /api/v1/auth/refresh         {refresh_token} -> rotated tokens
POST   /api/v1/auth/logout          {refresh_token} -> 204 (idempotent)

GET    /api/v1/me                   {id,email,quota_bytes,used_bytes}

POST   /api/v1/folders              {name,parent_id?}
GET    /api/v1/folders?parent_id=&limit=&cursor=   keyset pagination
PATCH  /api/v1/folders/{id}         {name?,parent_id?} (move + cycle check)
DELETE /api/v1/folders/{id}         recursive soft delete

POST   /api/v1/files?folder_id=     multipart/form-data, part "file" (streamed)
GET    /api/v1/files?folder_id=&limit=&cursor=   keyset pagination
GET    /api/v1/files/{id}           metadata
GET    /api/v1/files/{id}/content   Range-capable stream
PATCH  /api/v1/files/{id}           {name?,folder_id?}
DELETE /api/v1/files/{id}           soft delete

GET    /api/v1/search?q=&limit=&cursor=  active file/folder name search
GET    /api/v1/trash?limit=&cursor=      retained file/folder metadata
POST   /api/v1/trash/{kind}/{id}/restore  {destination_id?} -> 204

GET    /api/v1/shares?cursor=       active link metadata
POST   /api/v1/files/{id}/shares    {expires_in_seconds?} -> {id,file_id,token,url,expires_at}
DELETE /api/v1/shares/{id}          revoke

GET    /s/{token}                   public download (Range, expiry checked, no auth)
```

Status codes: 200/201/204; 400 validation; 401 auth; 403 (not used for ownership — 404);
404 not found or foreign; 409 cycle/duplicate name; 413 quota/payload; 500 internal.

Search, Trash and Public links return `{items,next_cursor?}`. Pass the returned opaque cursor to request the next page. Search and Trash default to 50 items, with a maximum of 100. Public links return up to 50 items. Pages use live keyset reads.

- Search accepts a case-insensitive literal substring of 1–255 characters and returns `id`, `kind` (`file` or `folder`), `name`, `path` and ordered `ancestors` (`id`, `name`). Paths with unusually deep ancestry use a `/…` prefix.
- Trash returns `id`, `kind`, `name`, `original_path`, `deleted_at`, `expires_at` and `restorable`. Expiry is derived from the configured retention period. Tombstones may remain visible until cleanup.
- Restore accepts an empty body or object for the original parent, `{"destination_id":null}` for root, or an active owned folder ID. It returns 409 `restore_destination_required` when the original parent is unavailable and 409 `conflict` for a duplicate folder name. Same-name files remain separate. Expired, purge-claimed or unrecoverable content returns 410. Unknown, active or foreign IDs and unavailable explicit destinations return 404.
- Public links return `id`, `file_id`, `file_name`, `created_at` and `expires_at`. Only link creation returns the token and URL.

## 6. Security checklist

- Storage keys are server-generated UUID paths (`ab/cd/uuid`), never user names.
  `Storage` accepts only `^[0-9a-f]{2}/[0-9a-f]{2}/[0-9a-f-]{36}$`; `Local` additionally uses
  `os.Root` and a `filepath.Rel` containment check as defense in depth.
- Filenames: trim, reject empty / >255 Unicode runes / invalid UTF-8 / NUL / control / bidi override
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
| `REFRESH_TOKEN_TTL` | `720h` | bounded by REFRESH_FAMILY_MAX_AGE |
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

Integration (`make test-integration POSTGRES=16` or `17`; pinned Testcontainers images):

- shared container in `TestMain`, migrations from the embedded FS, truncate between tests.
- upload success: 201, DB row, object exists under `storage_key`, SHA-256 matches, original
  filename not on disk.
- quota exceeded: 413, no DB row, no object; exact boundary accepted.
- PostgreSQL rollback, dropped COMMIT acknowledgements, crash/restart and primary outage:
  journal resolution preserves committed/unknown blobs; confirmed aborted cleanup retries.
- IDOR matrix: user B gets 404 on GET/PATCH/DELETE/content/share of A's file; list is empty;
  A's file and object untouched; B cannot move a file into A's folder.
- Range: `bytes=0-9` -> 206 + `Content-Range` + exact bytes; invalid range -> 416.
- folders: create nested, move, cycle -> 409, recursive soft delete hides subtree.
- auth: login, refresh rotation (old token rejected), reuse revokes family, logout.

CI executes Go unit/race/vet/mod/format checks, explicit lint baseline, bounded fuzzing,
PG16/17 full suites and repeated SQL barriers, Chromium fixtures plus real backend E2E,
assets/container/production/restore/dev smoke. Scheduled/release scans retain raw findings.
See [B7](B7_IMPLEMENTATION.md) for historical release validation and
[Go 1.27.4 security update](GO_1_27_4_SECURITY.md) for the current pin and blockers.

## 9. Operations

- Docker builder uses exact Go 1.27.4; builder/runtime digests are locked in
  `scripts/ci/images.lock.json`. Runtime is distroless UID/GID 65532 with embedded
  templates, static assets and migrations; no browser dependencies download at startup.
- `app healthcheck` probes liveness; `app healthcheck --ready` probes readiness.
- Development Compose uses PostgreSQL 16 and loopback DB exposure. Production uses
  separate TLS ingress, internal networks, DML runtime/DDL migration roles and hardening;
  see [B2](B2_IMPLEMENTATION.md). Test PG17 does not upgrade production PGDATA.
- Objects/staging live below `$STORAGE_ROOT/objects`, including `.tmp/uploads` journal
  identities. Do not clean these paths by mtime.
- Backup/restore is a paired offline PostgreSQL + storage + upload-journal operation;
  stop all writers/maintenance, verify SHA-256, rehearse on fresh volumes. See B2/B6.
- `make release VERSION=vX.Y.Z` builds a clean fixed source revision, repeats the binary
  build, emits archive/build metadata/SBOM/checksums. No publication is automated.

## 10. README / ADR plan

README: badges, features, architecture diagram, quickstart (compose), local dev, CLI user
creation, full API reference with `curl` examples, configuration table, testing, limitations
("What's NOT in MVP"), roadmap ("What I'd do next").

ADRs:
1. pgx stdlib + database/sql, no ORM — explicit SQL, predictable performance, easy tracing.
2. Local FS behind `Storage` — simple self-hosting; network adapters need separately designed capabilities/contracts.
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
