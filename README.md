<div align="center">

# ☁️ GoCloudEngine

**Lightweight. Smooth. Private.**

A self-hosted file cloud written in Go.

Upload, find, organize, restore and share files on your own infrastructure — with a polished web UI,
TOTP two-factor authentication, streaming transfers and public share links.

[![Go](https://img.shields.io/github/go-mod/go-version/yaretsuo/gocloudengine?logo=go&logoColor=white&label=Go&color=00ADD8)](https://go.dev)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-16.16-4169E1?logo=postgresql&logoColor=white)](https://www.postgresql.org/)
[![Docker Compose](https://img.shields.io/badge/Docker-Compose-2496ED?logo=docker&logoColor=white)](https://docs.docker.com/compose/)
[![CI](https://github.com/yaretsuo/gocloudengine/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/yaretsuo/gocloudengine/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

</div>

---

## 📸 Design and screenshots

See the [RC5 Graphite Glass reference](docs/design/rc5/design.png). The screenshots below show Beta 7.

| Light theme | Dark theme |
|:---:|:---:|
| ![My files — light theme](docs/screenshots/beta7/files-desktop-light.png) | ![My files — dark theme](docs/screenshots/beta7/files-desktop-dark.png) |
| **List and selection** | **Resumable transfers** |
| ![List view with selected files](docs/screenshots/beta7/list-selection.png) | ![Paused upload with confirmed bytes and Unlimited quota](docs/screenshots/beta7-final/transfers-paused-desktop-light.png) |
| **Mobile files** | **Sign in** |
| ![Mobile files — dark theme](docs/screenshots/beta7/files-mobile-dark.png) | ![Sign in page](docs/screenshots/beta7/fixes/login-desktop-light.png) |

[Beta 6 and Beta 7 comparison](docs/BETA7_DESIGN_SYSTEM.md#screenshots)

## ✨ Features

- **[Personal API keys](docs/API_KEYS.md)** let scripts use the REST API and resumable uploads. Issue a separate expiring key per client in Settings → API Keys. Choose Upload, Read, Write and Delete independently. The secret appears once.

- 🖥️ **Graphite Glass UI with dark / light theme** — compact folders, file cards or list view, breadcrumbs,
  context menus, keyboard selection and drag & drop. Theme and view are remembered locally.
- 🔐 **Silent refresh** — short-lived access tokens are renewed transparently in the
  background with Web Locks coordination across tabs. The browser keeps credentials in IndexedDB and requires sign-in after an ambiguous refresh.
- 🛡️ **Two-factor authentication (TOTP)** — enroll from the UI, confirm a 6-digit code,
  and the login flow automatically asks for it when 2FA is enabled.
- 🔑 **Self-service password change** — change your password in Account Settings with
  your current password and a fresh TOTP code when enabled. Sign in again after
  the change revokes your existing sessions.
- 🔗 **Public share links** — create capability URLs for any file with an optional expiry
  (7 days by default, 90 days max). Review and revoke active links in Public links. Save the URL when creating it.
- 📤 **Resumable uploads** — the browser sends 32 MiB parts and resumes from the confirmed byte offset after a connection loss. Transfers shows sent and confirmed bytes, pause, resume, cancel, and server verification.
  New installations have no fixed per-file size limit by default. Local disk, staging, quota and the A02 journal govern admission. [Large-file settings and acceptance](docs/BETA7_LARGE_FILES.md)
- 📥 **Native downloads** — single files support Range. Folder and group downloads stream a Store ZIP with ZIP64 support. An interrupted ZIP needs a new ticket.
- 🖼️ **Fullscreen preview** — browse image galleries, search PDFs, play supported audio and video,
  and read text within preview limits. File cards cache thumbnails.
- 🗂️ **Organize in batches** — select loaded files or folders and move them or send them to Trash.
- 📁 **Folders, moves and quota** — nested folder tree with cycle-safe moves, per-user
  storage quota enforced before recording a reservation. New accounts default to Unlimited.
- 🔎 **[Advanced search](docs/ADVANCED_SEARCH.md)** — combine a name, file type, size, local dates and
  location. Filters work without a name. Sort results and open their containing folder.
- 🗑️ **Trash and restore** — restore files and folder trees during retention, permanently delete
  selected items or empty Trash. Storage is released as the janitor removes the data.
- **File names** — on a name conflict, keep both files with a numbered suffix, replace the current
  content with version history, or cancel the upload.
  Existing duplicates remain accessible by their own IDs.
- 🧱 **Clean, testable architecture** — handlers → services → repositories, with storage
  hidden behind an interface and integration tests against real PostgreSQL.

Use **Replace file** in a file’s menu to save the previous content. **Version history**
lets the owner preview, download, restore or permanently delete earlier versions.
Replacement and restoration revoke public links. History counts against quota,
including in Trash. [Retention, recovery and API](docs/FILE_VERSIONS.md)

## Deployment

### Quick Start

For v1.2.0 use Linux amd64, rootful Docker Engine 29.7+ with cgroup v2,
Docker Compose 2.34+, at least 1 GiB RAM and 1 vCPU. Allow local disk space
for files, staging, PostgreSQL and backups.

**Existing RC5 installation?** Follow the [direct upgrade procedure](docs/UPGRADE.md)
before starting v1.2.0. Set `GCE_PORT=8080` to keep the RC5 default port.
The steps below are for new installations.

[Verify the signed release and OCI mapping](docs/RELEASE_VERIFICATION.md#online-installation-compose)
before installation. In a new `gocloudengine` directory, save the verifier's
export as `compose.yaml` or copy the digest-pinned YAML from the
[official release notes](https://github.com/yaretsuo/gocloudengine/releases)
and check its SHA-256 against the verified Stack layer digest. The attached
version-tagged `compose.yaml` is for offline use. Private GHCR packages require
an authenticated Docker client.

Check `docker compose ls` before first startup. Both the development and
release files default to project `gocloudengine`. For a separate instance,
choose a unique `COMPOSE_PROJECT_NAME` and a free `GCE_PORT` in `.env`.

```bash
docker compose up -d
# Wait until app is healthy in docker compose ps.
docker compose exec app /app setup-token
```

Open the printed **Setup URL** on the Docker host. By default this is
`http://127.0.0.1:18473/setup`. Until setup finishes, `/` redirects to `/setup`
and `/login` offers an **Initial setup** link. Setup, Login, My Drive and Administration use one origin.
Enter the one-time token, email and password, confirm the password and choose
a quota. The server verifies the token when you create the account. This invalidates
the token. Select **Continue to sign in** to open Login.
Keep the token out of URLs and logs. Public access requires a domain, TLS
certificate and trusted reverse proxy. Keep the app port on loopback.
GoCloudEngine has no built-in ACME client.

For a different host port, set `GCE_PORT` in the installation directory's
`.env` and run `docker compose up -d --wait`. **Set `GCE_PORT=8080` before
upgrading** to keep the previous default. The container still listens on 8080.
If the browser uses another origin, set `GCE_PUBLIC_URL` to that exact origin.
See [local access and port conflicts](docs/DOCKER_DEPLOYMENT.md#локальный-доступ),
[SSH forwarding](docs/DOCKER_DEPLOYMENT.md#ssh-туннель) and
[HTTPS on a VPS](docs/DOCKER_DEPLOYMENT.md#публичный-https).

Only `app` and `db` stay running. Compose pulls both images, generates
persistent secrets and prepares PostgreSQL 16.16 with clean schema 23.
[Online and offline installation](docs/DOCKER_DEPLOYMENT.md#установка) ·
[Backup and restore](docs/DOCKER_DEPLOYMENT.md#backup-и-restore)

The local v1.2.0 candidate (`38602c9`) passed all 10 standalone checks on
Debian 13.8 with 1 GiB RAM, 1 vCPU and no swap. App memory peaked at
352.05 MiB against a 352 MiB limit. Allow 2 GiB RAM for headroom and measure
public TLS proxy overhead and sustained loads separately.
[Release notes and sizing](docs/RELEASE_NOTES.md#v120)

Production Compose with HAProxy and the two-container lightweight profile are
also available. [Production installation](docs/INSTALL.md) · [Lightweight](docs/LIGHTWEIGHT.md)

### Working with files

Choose **Home** (default) or **My Drive** under **Account settings → Preferences → Start Page**.
Your choice is saved automatically for your account and applies across devices when you
sign in or open `/`. Direct links and restored history entries keep their destinations.

Home provides shortcuts. In My Drive, use Create → New file for a zero-byte
upload session finalized without parts. Link manages public shares. Starred
keeps per-account file and folder marks across moves and renames. Trash hides
marks until restore. Restoring a file does not reactivate its old public links.

Click to select, double-click to open. Use Ctrl/Cmd to toggle, Shift for a range
and Ctrl/Cmd+Shift to add a range. Drag from empty space in My Drive for a
marquee. Grid and List share selection. Ctrl/Cmd+A selects only loaded items.
Show more does not extend an existing selection. F2 renames one item, Delete
requests Trash confirmation and Escape dismisses the active UI or selection.
On touch screens, tap to open unless selection mode is active.

| Action | Selection and limits |
|---|---|
| Star or Unstar | Up to 100 active files and folders in one transaction |
| Group Move or Move to Trash | Up to 100 siblings in My Drive. Each source parent is checked again. No group move or trash from Search or Starred |
| Copy | Up to 25 files in My Drive, Starred or Search. Each copy uses a file slot, quota and independent storage. The trusted-reader size cap follows the effective multipart limit (1 GiB by default with unlimited uploads) |
| Group Restore | Up to 100 independent restorable files in Trash. Restore folder trees individually |
| Download | One file or up to 100 ZIP roots in My Drive, Starred or Search. No downloads in Trash |

Move, Trash, Copy and Restore batches run sequentially and can partially succeed.
Stopping prevents further requests after the current item resolves. If a result
is unknown, check the source and destination before issuing another command.
Absence from a live page cannot establish rollback. Never blindly replay a mutation.

## 🚀 Development Quick Start

The repository's `docker-compose.yml` is for development. It uses CLI account
creation and has no `/setup` route. Use the [release Compose file](#quick-start)
for browser setup. Keep projects and volumes separate if both run on one host.
Use a distinct project name (`-p`) and `GCE_PORT` for the second stack.

### Prerequisites

- **Go 1.27.5**
- **Docker** with **Docker Compose** (used for PostgreSQL)
- `make` (optional, but convenient)

### 1. Clone and configure

```bash
git clone https://github.com/yaretsuo/gocloudengine.git
cd gocloudengine

cp .env.example .env
```

Open `.env` and set a real `JWT_SECRET` (at least 32 bytes). The rest of the defaults work
with the bundled Compose file. The development web port now binds to loopback
only. When reusing an old `.env`, remove a stale `PUBLIC_BASE_URL` to derive
the URL from `GCE_PORT`, or keep the old local address with `GCE_PORT=8080`.

Uploads and their reconciler initially fail closed behind `UPLOAD_ROLLOUT_ENABLED=false`.
Before enabling them, follow [A02 rollout and recovery](docs/A02_STAGE7.md), measure the
storage/ingress budgets, and configure `UPLOAD_JOURNAL_MAX_BYTES`. Reads remain available;
there is no fallback to the old uploader. Existing installations must stop all old writers
and maintenance binaries before migration and activation. v1.2.0 requires clean schema 23
on the primary. RC5 can upgrade directly from clean schema 18. [Upgrade and rollback](docs/UPGRADE.md)

### 2. Start the stack

```bash
docker compose up -d --build
```

This builds the distroless image and starts PostgreSQL, a one-shot `migrate` service and
the app on <http://127.0.0.1:18473>. PostgreSQL is published only on `127.0.0.1:5432`.

### 3. Create your first user

With the development Compose stack running, use the local Go toolchain to create
an account through the loopback-published database:

```bash
read -r -s -p 'Temporary password: ' gce_password
printf '\n'
printf '%s\n' "$gce_password" | go run ./cmd/app user create --email you@example.com --password-stdin
unset gce_password
```

The example reads the password without echoing it and sends it through stdin;
the password itself is absent from shell history and command-line arguments.

Sign in at **http://127.0.0.1:18473** and choose a permanent password when prompted.

<details>
<summary><b>Local development without the app container</b></summary>

The standalone binary uses `APP_ADDR` and `PUBLIC_BASE_URL` directly.
Its default address is <http://localhost:8080>.

```bash
docker compose up -d db
go run ./cmd/app migrate up
read -r -s -p 'Temporary password: ' gce_password
printf '\n'
printf '%s\n' "$gce_password" | go run ./cmd/app user create --email you@example.com --password-stdin
unset gce_password
go run ./cmd/app serve
```

</details>

<details>
<summary><b>Production build</b></summary>

```bash
make build          # produces bin/app
./bin/app migrate up
./bin/app serve
```

`make build` stamps the version from `git describe --tags`. The Docker image is
multi-stage (exact Go 1.27.5 → distroless Debian 13 nonroot, both pinned by digest) and runs as UID/GID 65532.
</details>

### Reset a user's password

An operator can reset a password by email. The command reads a temporary password from stdin, revokes existing sessions and keeps the active TOTP setup. The user chooses a permanent password at the next sign-in and supplies a fresh TOTP code if enabled.

```bash
read -r -s -p 'Temporary password: ' gce_new_password
printf '\n'
printf '%s\n' "$gce_new_password" | docker compose exec -T app /app user reset-password --email you@example.com --password-stdin
unset gce_new_password
```

With a local binary, use `app user reset-password --email you@example.com --password-stdin` and the operator's database configuration.

### Administration

For standalone Compose, follow [Quick Start](#quick-start). The Docker operator
can request the same token again until the first account is created.

For development, production Compose and
lightweight, create an account with the CLI first. Use `app user status` to check
for an active administrator and `app user promote-admin --email you@example.com`
to appoint the first one from an existing unblocked account. Promotion revokes its
sessions. On an RC2 upgrade, use the same commands to appoint the first administrator.

The updated Graphite Glass **Administration** panel gives `admin` accounts access to
Overview, Users, Storage, Security and Audit log. Overview includes runtime metrics
for the application and its database pool. File access is scoped to the owner. Creating a regular
user requires the administrator's current password and a fresh TOTP code if
enrolled. Creating another administrator and all other administrative writes
in the panel require both the password and a fresh TOTP code. Accounts created in the panel or CLI receive a temporary
password and must choose a permanent password before a session is issued.

Since schema 19, **Administration → Users → Delete account** permanently disables another
account after password/TOTP confirmation. Sessions, new downloads, shares and
new writes are denied as soon as the deletion is committed. Already-open download
streams may finish within their existing HTTP deadlines. Background cleanup
resumes after restart and removes files, folders, trash and upload reservations.
The email is released after cleanup completes. Historical UUIDs, upload journal,
audit and backups remain subject to their existing retention policies. The action
cannot be undone and cannot target the signed-in administrator.

If the sole active administrator loses TOTP, run
`app user recover-admin-totp --email you@example.com` from a local Linux TTY.
Supply the current password, add the displayed key to the new authenticator and
confirm with a code. Successful recovery replaces TOTP and revokes existing sessions.
[Operator commands, runtime metrics and audit retention](docs/INSTALL.md#администрирование)

### Manage storage quotas

```sh
app user set-quota --email user@example.com --quota-bytes 10737418240
app user set-quota --email user@example.com --unlimited
```

In Administration, **0** means zero bytes and **Unlimited** leaves the system
upload limits in force. `user set-quota --quota-bytes 0` sets a zero-byte quota.
Omitting the limit or passing `--quota-bytes 0` to `user create` uses the site
default. Pass `--unlimited` to select Unlimited explicitly. A finite limit must
cover used bytes, including trash, and active upload reservations.

### Configuration

All settings are environment variables, documented in [`.env.example`](.env.example).
The most important ones:

| Variable | Default | Purpose |
|---|---|---|
| `APP_ADDR` | `:8080` | HTTP listen address |
| `DATABASE_URL` | — | PostgreSQL connection string (required) |
| `JWT_SECRET` | — | HS256 signing key, **32+ bytes** (required) |
| `GCE_PORT` | `18473` | Compose host web port on 127.0.0.1 |
| `GCE_PUBLIC_URL` | `http://127.0.0.1:$GCE_PORT` | Browser origin for Compose, including the port when nonstandard |
| `PUBLIC_BASE_URL` | `http://127.0.0.1:18473` in Compose | Base for links. Release Compose derives it from the settings above. Development Compose also honors an explicit legacy value when `GCE_PUBLIC_URL` is unset. HTTPS is required in production. |
| `STORAGE_ROOT` | `./data` | Local directory for file blobs |
| `MAX_UPLOAD_BYTES` | `0` | No fixed per-file limit at zero. A positive value caps the file in bytes. |
| `UPLOAD_STAGING_MAX_BYTES` | `0` | Automatic staging budget based on free disk and reserves. A positive value adds a fixed staging cap. |
| `UPLOAD_MULTIPART_MAX_BYTES` | `0` | Automatic finite compatibility limit for legacy requests. With unlimited file size, the default is 1 GiB. |
| `UPLOAD_CHUNK_BYTES` | `33554432` | Part size for new sessions, from 1 to 64 MiB. |
| `UPLOAD_SESSION_IDLE_TIMEOUT` | `24h` | Time without newly confirmed bytes. |
| `UPLOAD_SESSION_MAX_AGE` | `168h` | Maximum lifetime of a session. |
| `UPLOAD_SESSION_VERIFY_TIMEOUT` | `6h` | Maximum time for one attempt at server verification. |
| `UPLOAD_ROLLOUT_ENABLED` | `false` | Activate journaled uploads and reconciler after the rollout gate |
| `UPLOAD_JOURNAL_MAX_BYTES` | `0` | Operator-measured journal admission threshold; required when enabling |
| `DEFAULT_QUOTA_BYTES` | `0` | Default quota for new accounts. Zero selects Unlimited. |
| `AUDIT_RETENTION` | `2160h` | Administrative audit retention. Set a positive duration such as `720h`. |
| `ACCESS_TOKEN_TTL` | `15m` | Access token lifetime |
| `REFRESH_TOKEN_TTL` | `720h` | Refresh token lifetime |

## 🏗️ Architecture

```text
Browser
   │  HTTP + JWT
   ▼
chi router / middleware            internal/httpx
   │
   ▼
handler                            internal/<domain>/handlers.go
   │
   ▼
service (business rules)           internal/<domain>/service.go
   │                    │
   ▼                    ▼
repository (SQL)     Storage interface
   │                    │
   ▼                    ▼
PostgreSQL           Local filesystem
(metadata)           (file bytes)
```

**Layers.** Every domain follows the same dependency direction:
`handler → service → repository`. Handlers only deal with HTTP, services own business
rules and transactions, and repositories own SQL. Interfaces are declared where they are
consumed, and dependencies are wired manually in `cmd/app`.

**Storage.** PostgreSQL is the single source of truth for metadata: users, refresh tokens,
folders, files and share links. File bytes live on the local filesystem under
`STORAGE_ROOT`, behind a `Storage` interface. It requires seeking, independent reader
lifetime and local publication/cleanup guarantees; a network/S3 adapter needs a separate
design rather than a simple backend substitution. Uploads confirm pending on primary, stream
without SQL locks, publish without overwrite, then atomically finalize file + journal state.
Successful local publication syncs file data/mode and the shard-directory chain; errors
after publication preserve the final blob for journal resolution. The filesystem and
hardware assumptions are documented in [B6_IMPLEMENTATION](docs/B6_IMPLEMENTATION.md).
Downloads and public shares are served with `http.ServeContent`,
so Range requests work for free.

**Maintenance.** The retention janitor purges expired trash separately from upload cleanup.
The rollout-gated reconciler repeatedly cleans only confirmed aborted operations with no
file references; tombstones are retained indefinitely. Legacy/untracked objects are report-only.
Online destructive `fsck` and age-based `CleanupTemp` are disabled. Backup/restore must pair
the PostgreSQL journal with the blob tree while writers and maintenance are stopped.
Fsck streams metadata/storage batches and caps issue samples; janitor passes have
explicit work budgets and skip failed victims. See [B6_IMPLEMENTATION](docs/B6_IMPLEMENTATION.md)
for live-scan semantics, CLI options, migration 12 and measured limits.

```text
cmd/app              composition root + CLI (serve, migrate, user, fsck, healthcheck)
internal/auth        login, JWT access tokens, rotating refresh tokens, TOTP 2FA
internal/users       users, argon2id password hashing, quotas
internal/files       files + folders, upload/download, moves, soft delete
internal/shares      public share links (token hashing, expiry)
internal/storage     Storage interface + local filesystem implementation
internal/database    pgx/sql, transactions, embedded migrations
internal/httpx       middleware, JSON errors, JWT auth middleware
internal/web         server-rendered web UI (templates + static assets)
docs/DESIGN.md       detailed design document and API reference
```

## 🧪 Testing

```bash
make test                    # go test -mod=readonly ./..., JSON evidence in artifacts/
make test-race               # go test -mod=readonly -race ./...
make vet                    # go vet -mod=readonly ./...
make check                  # gofmt, mod verify/tidy, version/action pins
make lint                   # pinned golangci-lint, explicit B6 baseline; full report retained
make test-integration POSTGRES=16  # real isolated PostgreSQL, integration tags, cmd/app too
make test-integration POSTGRES=17
make test-critical          # barrier-based SQL regressions, each repeated 3 times
make fuzz                  # five bounded fuzz targets, 3 seconds each
```

Integration needs a local Docker daemon; missing Docker/build tags cannot silently pass.
No commands above use `data/` or an existing PostgreSQL volume. The lint gate rejects new
findings; it does **not** mean that the full legacy lint report is clean.

Browser tests (Linux amd64, Python 3.12 or 3.14):

```bash
python3 -m venv .venv
.venv/bin/pip install --require-hashes --only-binary=:all: -r test/acceptance/requirements.lock
.venv/bin/python -m playwright install chromium firefox
# On Ubuntu, install OS libraries with: .venv/bin/python -m playwright install-deps chromium firefox
export CHROMIUM_PATH="$(.venv/bin/python -c 'from playwright.sync_api import sync_playwright; p=sync_playwright().start(); print(p.chromium.executable_path); p.stop()')"
make test-browser PYTHON=.venv/bin/python
GCE_BETA4_BROWSER=firefox .venv/bin/python test/acceptance/beta4_browser.py
GCE_BETA5_BROWSER=firefox .venv/bin/python test/acceptance/beta5_browser.py
GCE_BETA5_BROWSER=firefox .venv/bin/python test/acceptance/beta5_navigation.py
GCE_BETA5_BROWSER=firefox .venv/bin/python test/acceptance/beta5_directory.py
GCE_BETA7_BROWSER=firefox .venv/bin/python test/acceptance/beta7_browser.py
GCE_RC37_BROWSER=firefox .venv/bin/python test/acceptance/rc37_browser.py
GCE_B7_BROWSER=firefox .venv/bin/python test/acceptance/b7_e2e.py \
  RealBackend.test_expired_access_two_tabs_rotate_once_and_logout \
  RealBackend.test_totp_enrollment_revocation_login_and_replay
for browser in chromium firefox; do
  GCE_WORKSPACE_BROWSER="$browser" .venv/bin/python test/acceptance/workspace_e2e.py
done
```

On Arch, `CHROMIUM_PATH=/usr/bin/chromium` uses system Chromium instead. B4/B5 tests use a
controlled HTTP fixture; B7 E2E uses the shipped Go backend, PostgreSQL 17 and temporary
storage. It includes genuine JWT expiry (about 32 seconds), a Web Locks barrier across
two tabs, TOTP enrollment/login/replay, 1001 folders, upload/download and image/PDF preview.
Test accounts, profiles and containers are isolated and removed after execution.
CI runs the administration suite and all four real workspace E2E scenarios in
Chromium and Firefox against the pinned PostgreSQL 16.16 image and schema 23.
The workspace checks cover the file lifecycle, partial group Copy, native ZIP
and independent public sharing and revocation. Both browsers also cover password change and Account
Settings Back/Forward, with required back-forward cache restores in selected Chromium
scenarios. The browser job selects the signed official Ubuntu archive before Playwright first
invokes APT, then installs OS dependencies and both browsers. APT has bounded retries and
timeouts. Browser fixtures and real backend
E2E remain required. See [CI runner recovery](docs/CI_RUNNER_RECOVERY.md) for the current
runner incident and Docker restart diagnostics.

## Builds, releases and dependency audit

```bash
make build                   # backend build never regenerates frontend assets
make assets-check            # checksums + byte-identical pinned Tailwind rebuild
make docker-build            # production binary/templates/static assets/migrations, nonroot
make release VERSION=vX.Y.Z   # clean fixed HEAD, official Go 1.27.5, linux/amd64 candidate
(cd dist && sha256sum -c SHA256SUMS)
python3 scripts/ci/scan.py --image gocloudengine:YOUR_LOCAL_TAG
```

`release.yml` runs on version tags or explicit dispatch, runs CI, compares two binary
builds and verifies equality with the container binary. Production, restore and lightweight
smoke tests run on the versioned candidate. The Linux amd64 images receive local
GHCR tags. Successful Stable tag builds produce the installation kit, signed
SHA256SUMS, build provenance and SBOMs for Go, browser, App and deployment-db.
An independent job verifies the signed payload. The separate owner-controlled
OCI finalization workflow signs the verified App, DB and Stack manifest mapping
with read-only registry access. Signing uses GitHub OIDC; staging and publication
remain owner-controlled. The hosted synthetic OIDC smoke succeeded, and signing
and verification of the actual Stable release must pass on its exact release SHA.
[Release checklist and owner commands](docs/RELEASE_VERIFICATION.md#v120-release-checklist).
For a local uncommitted dry-run use `python3 scripts/ci/release.py --allow-dirty --version local-test`; its
build metadata explicitly records `dirty=true`. Such output is not a release.
The Linux amd64 executable uses CGO off, trimmed paths, an empty build ID
and an explicit version stamp. The release script records the Git revision
and dirty flag in a separate build-info.json. The application tarball contains
app and LICENSE in that order with the commit timestamp and a zero gzip mtime.
Compare like toolchains, inputs and platforms. Scanner reports, SBOM generation
metadata and OCI layers have separate inputs. In particular, the deployment-db
stage installs Alpine packages with minimum versions from mutable repositories.
The pinned base digest alone cannot reproduce those package choices.

Both modes require the exact official Go toolchain; `--allow-dirty` does not bypass
that check. A successful PR CI is separate from execution of the security and release
workflows. See [B7.10 acceptance](docs/B7_IMPLEMENTATION.md#b710--release-acceptance-a20)
for the verified revision, remaining release validation and safe dispatch prerequisites.
RC5 pins Go 1.27.5 for the standard-library security fixes. [Go release history](https://go.dev/doc/devel/release#go1.27.5)

`security.yml` runs weekly, on demand and when the `security-audit` label is added
to a pull request from the same repository. Go reachability, all Go modules, final image and
browser SBOMs/raw findings are retained. Exit 2 means scanner/tool/network failure;
exit 10 means blocking findings; neither is PASS. See [B7](docs/B7_IMPLEMENTATION.md) for
historical acceptance evidence, the removal of legacy test dependencies, PDF.js 6.5.438 remediation,
the lint baseline and exact verified versions/digests. Mitigations do not waive HIGH
findings in either gate. SBOMs are inventories,
not proof of absence of vulnerabilities. Tool/action/image locks and browser provenance
are documented in [vendor README](internal/web/static/vendor/README.md); updates require
reviewed upstream hashes, regenerated reports and the same regression/smoke checks.
Focused PDF parser/lifecycle regressions run without npm dependencies:
`GOMAXPROCS=2 UV_THREADPOOL_SIZE=2 node --test --test-isolation=none --test-concurrency=1 test/acceptance/pdf_test.mjs`
(Node 26 was used locally). These tests do not replace Chromium rendering E2E.

## Production operations and limits

For OCI, follow the [offline paired backup and recovery procedure](docs/DOCKER_DEPLOYMENT.md#backup-и-restore).
For the production and lightweight profiles, use the matching `backup.py`
procedure for paired database and storage recovery. [Installation](docs/INSTALL.md)

```bash
python3 scripts/backup.py --env-file .env.prod backup backups/NEW_EMPTY_DIRECTORY
python3 scripts/backup.py verify backups/NEW_EMPTY_DIRECTORY
# Restore only into explicitly selected fresh recovery volumes/environment:
python3 scripts/backup.py --env-file .env.recovery restore backups/NEW_EMPTY_DIRECTORY
```

**[Upgrade RC5 directly to v1.2.0](docs/UPGRADE.md#обновление-до-v120).**
Keep PostgreSQL 16.16. Stop ingress, writers and maintenance. Confirm clean
schema 18 and test a paired database and storage backup using RC5 tools.
Keep the project, volumes, secrets and public origin. To retain the RC5 default
port, set `GCE_PORT=8080` in the project `.env` before starting the new Compose
file. New installations default to 18473.

Deploy the matching v1.2.0 images together. One migration run applies 19–23.
There was no v1.1.0 release. Clean intermediate schemas 19–22 can also
upgrade to 23. Verify grants, `version=23 dirty=false`, readiness and data
before reopening access. To roll back, restore the original pair on fresh
volumes with the original tools. Never run older writers on schema 23.

RC4 → RC5 upgrades schema 17 to 18 on PostgreSQL 16.16. Stop writers and maintenance and verify a
paired database and storage backup before updating. Restore RC4 archives with
RC4 tools before upgrading. For rollback, restore the paired RC4 backup to
fresh volumes using the RC4 images. Data created after the backup requires
a separate transfer. [Upgrade, backup and rollback](docs/UPGRADE.md)

Offline backup pairs PostgreSQL with the object tree, staging and the upload journal. Restore verifies file SHA-256 and acknowledged upload prefixes. `app fsck` reads data and reports consistency. Reconciler reclaims abandoned staging after confirmed A02 aborts. [Backup and restore](docs/LIGHTWEIGHT.md#резервное-копирование-и-восстановление)

The operational RPO target is 24 hours, assuming successful, regularly verified
paired backups kept in independent storage. ST.4.1 restored a 33,625,600-byte
local backup with five files and 32 MiB of confirmed upload staging in 18.55 seconds,
including preparation of fresh volumes, startup and user verification. The RTO target
is 60 minutes for the agreed small dataset. Host provisioning, obtaining remote
artifacts, and arbitrary data volumes are outside that measurement.
[Recovery objectives and backup policy](docs/DOCKER_DEPLOYMENT.md#цели-восстановления-и-политика-резервного-копирования)

### Authentication and transfers

Passwords use Argon2id. Browser sessions use bearer access tokens with
rotating refresh tokens. Scripts send a personal key as a bearer token over
HTTPS. Keys cannot manage accounts, security settings or other keys.
After either restore procedure, sign in and replace the credentials in your
scripts. Rate limits and runtime admission are process-local.
After an uncertain password change, sign in again to check the outcome.
The password update and session revocation commit together. A lost response
does not establish which password applies. Do not retry the change automatically.
Protect public links like passwords. Revocation and expiry prevent new access
but cannot recover bytes already delivered.

After reload, reselect the same local file to resume a known upload session.
Only confirmed bytes count toward the saved offset. If interruption precedes
saving the session ID, the browser may be unable to resume it. Check the listing
and pending reservations before starting over. Native download tickets are
single-use and expire within 60 seconds or earlier with the access grant.
Request a fresh ticket after interruption. Check archive integrity before use.

RC5 T07 tested a 64 MiB + 17 byte HTTP upload separately from a real ZIP64
download with a directly seeded sparse file of 4 GiB + 123 bytes. This leaves
HTTP uploads above 4 GiB and real network throughput unverified by T07.

The browser uses `/api/v1/upload-sessions`. Old clients can continue to use `POST /api/v1/files` with its finite multipart budget. A positive `MAX_UPLOAD_BYTES` limits both paths. Beta 7 Final completed a 10 GiB upload and download. The RC1 acceptance report records the transfers repeated on the release candidate. [Beta 7 limits](docs/BETA7_LARGE_FILES.md) · [RC1 acceptance](docs/RC1_ACCEPTANCE.md)

The supported deployment uses one application instance with local storage. Folder pages max/default 1000, UI pages
200. Live keyset pages reflect current data. Browser-native downloads stream directly, PDF preview uses bounded Range reads, and image preview uses a bounded Blob. Local Put success means file and required
directory entries were fsynced under the filesystem/hardware assumptions in
[B6](docs/B6_IMPLEMENTATION.md); power-loss guarantees were not tested by cutting power.
A successful CI alone is not a production-readiness claim.

## 🛠 What I'd do next

- **WebDAV endpoint** — mount storage as a network drive in Finder, Explorer and rclone.
- **S3-compatible backend** — design ranged reads/seek, reader lifetime, publication and
  maintenance capabilities before implementing an adapter for AWS S3, MinIO or R2.
- **User registration** — self-service sign-up with email verification and invite codes,
  while keeping the CLI as an admin fallback.

## 📄 License

[MIT](LICENSE) © 2026 yaretsuo
