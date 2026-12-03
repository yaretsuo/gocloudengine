<div align="center">

# ☁️ GoCloudEngine

**Lightweight. Smooth. Private.**

A self-hosted file cloud written in Go.

Upload, find, organize, restore and share files on your own infrastructure — with a polished web UI,
TOTP two-factor authentication, streaming transfers and public share links.

[![Go](https://img.shields.io/github/go-mod/go-version/yaretsuo/gocloudengine?logo=go&logoColor=white&label=Go&color=00ADD8)](https://go.dev)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-16-4169E1?logo=postgresql&logoColor=white)](https://www.postgresql.org/)
[![Docker Compose](https://img.shields.io/badge/Docker-Compose-2496ED?logo=docker&logoColor=white)](https://docs.docker.com/compose/)
[![CI](https://github.com/yaretsuo/gocloudengine/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/yaretsuo/gocloudengine/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

</div>

---

## 📸 Screenshots

| Light theme | Dark theme |
|:---:|:---:|
| ![My files — light theme](docs/screenshots/beta7/files-desktop-light.png) | ![My files — dark theme](docs/screenshots/beta7/files-desktop-dark.png) |
| **List and selection** | **Resumable transfers** |
| ![List view with selected files](docs/screenshots/beta7/list-selection.png) | ![Paused upload with confirmed bytes and Unlimited quota](docs/screenshots/beta7-final/transfers-paused-desktop-light.png) |
| **Mobile files** | **Sign in** |
| ![Mobile files — dark theme](docs/screenshots/beta7/files-mobile-dark.png) | ![Sign in page](docs/screenshots/beta7/fixes/login-desktop-light.png) |

[Beta 6 and Beta 7 comparison](docs/BETA7_DESIGN_SYSTEM.md#screenshots)

## ✨ Features

- 🖥️ **Web UI with dark / light theme** — compact folders, file cards or list view, breadcrumbs,
  context menus, keyboard selection and drag & drop. Theme and view are remembered locally.
- 🔐 **Silent refresh** — short-lived access tokens are renewed transparently in the
  background with Web Locks coordination across tabs. The browser keeps credentials in IndexedDB and requires sign-in after an ambiguous refresh.
- 🛡️ **Two-factor authentication (TOTP)** — enroll from the UI, confirm a 6-digit code,
  and the login flow automatically asks for it when 2FA is enabled.
- 🔗 **Public share links** — create capability URLs for any file with an optional expiry
  (7 days by default, 90 days max). Review and revoke active links in Public links. Save the URL when creating it.
- 📤 **Resumable uploads** — the browser sends 32 MiB parts and resumes from the confirmed byte offset after a connection loss. Transfers shows sent and confirmed bytes, pause, resume, cancel, and server verification.
  New installations have no fixed per-file size limit by default. Local disk, staging, quota and the A02 journal govern admission. [Large-file settings and acceptance](docs/BETA7_LARGE_FILES.md)
- 📥 **Streaming downloads with Range support** — resumable downloads and media seeking work.
- 🖼️ **Image and PDF preview** — inspect a file in the browser with bounded preview transfers.
- 🗂️ **Organize in batches** — select loaded files or folders and move them or send them to Trash.
  JPEG cards can display embedded EXIF thumbnails with a bounded authorized range request.
- 📁 **Folders, moves and quota** — nested folder tree with cycle-safe moves, per-user
  storage quota enforced before recording a reservation. New accounts default to Unlimited.
- 🔎 **Global search** — find active files and folders by name. Results show the type, size and path
  with an action to open the containing folder.
- 🗑️ **Trash and restore** — restore files and folder trees during retention, permanently delete
  selected items or empty Trash. Storage is released as the janitor removes the data.
- **File names** — uploads that conflict with an existing file are saved with a numbered suffix.
  Existing duplicates remain accessible by their own IDs.
- 🧱 **Clean, testable architecture** — handlers → services → repositories, with storage
  hidden behind an interface and integration tests against real PostgreSQL.

## Lightweight deployment

Beta 6 provides a Linux amd64 Compose profile with two long-running containers,
GoCloudEngine and PostgreSQL. HAProxy on the host terminates TLS and reaches the app
through a Unix socket authenticated by peer UID. Install from the versioned image
archive or a registry image pinned by digest. [Install and operate](docs/LIGHTWEIGHT.md)
· [Measured resource limits](docs/BETA6_BENCHMARKS.md)

The tested minimum is **768 MiB RAM and 1 vCPU** for the full server with Docker,
PostgreSQL and host HAProxy. Peak authentication triggered a system OOM on the
512 MiB VM. The recommended profile is **1 GiB RAM**. [Benchmark results](docs/BETA6_BENCHMARKS.md)

The hardened production Compose with containerized TLS remains available for
larger hosts. [Production deployment](docs/B2_IMPLEMENTATION.md)

Beta 7 reuses the Beta 6 server profile. The release work covers the web interface,
transfer feedback and browser performance. [Implementation](docs/BETA7_IMPLEMENTATION.md) ·
[Browser measurements](docs/BETA7_PERFORMANCE.md)

In the file catalog, use Ctrl/Cmd or Shift to select items. Ctrl/Cmd+A selects loaded
items, Delete opens the Trash confirmation and F2 renames one item. The `/` key focuses
global search and Escape closes the active menu, dialog or selection.

## 🚀 Development Quick Start

### Prerequisites

- **Go 1.27.4**
- **Docker** with **Docker Compose** (used for PostgreSQL)
- `make` (optional, but convenient)

### 1. Clone and configure

```bash
git clone https://github.com/yaretsuo/gocloudengine.git
cd gocloudengine

cp .env.example .env
```

Open `.env` and set a real `JWT_SECRET` (at least 32 bytes). The rest of the defaults work
with the bundled Compose file.

Uploads and their reconciler initially fail closed behind `UPLOAD_ROLLOUT_ENABLED=false`.
Before enabling them, follow [A02 rollout and recovery](docs/A02_STAGE7.md), measure the
storage/ingress budgets, and configure `UPLOAD_JOURNAL_MAX_BYTES`. Reads remain available;
there is no fallback to the old uploader. Existing installations must stop all old writers
and maintenance binaries before migration and activation. Beta 7 Final requires clean schema 15
on the primary. [Upgrade notes](docs/BETA7_IMPLEMENTATION.md#переход-на-схему-14)

### 2. Start the stack

```bash
docker compose up -d --build
```

This builds the distroless image and starts PostgreSQL, a one-shot `migrate` service and
the app on <http://localhost:8080>. PostgreSQL is published only on `127.0.0.1:5432`.

### 3. Create your first user

Registration is intentionally CLI-only. With the Compose stack running, use the local Go
toolchain (it connects to the loopback-published database):

```bash
read -r -s -p 'Password: ' gce_password
printf '\n'
printf '%s\n' "$gce_password" | go run ./cmd/app user create --email you@example.com --password-stdin
unset gce_password
```

The example reads the password without echoing it and sends it through stdin;
the password itself is absent from shell history and command-line arguments.

Sign in at **http://localhost:8080**. 🎉

<details>
<summary><b>Local development without the app container</b></summary>

```bash
docker compose up -d db
go run ./cmd/app migrate up
read -r -s -p 'Password: ' gce_password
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
multi-stage (exact Go 1.27.4 → distroless Debian 12 nonroot, both pinned by digest) and runs as UID/GID 65532.
</details>

### Reset a user's password

An operator can reset a password by email. The command reads the new password from stdin, revokes existing sessions and keeps the active TOTP setup.

```bash
read -r -s -p 'New password: ' gce_new_password
printf '\n'
printf '%s\n' "$gce_new_password" | docker compose exec -T app /app user reset-password --email you@example.com --password-stdin
unset gce_new_password
```

With a local binary, use `app user reset-password --email you@example.com --password-stdin` and the operator's database configuration.

### Manage storage quotas

```sh
app user set-quota --email user@example.com --quota-bytes 10737418240
app user set-quota --email user@example.com --unlimited
```

Use `user create --unlimited` or `user create --quota-bytes N` to choose a quota during account creation.
A new limit must cover used bytes, including trash, and active upload reservations. Existing quotas survive upgrades. [Quota commands](docs/BETA7_LARGE_FILES.md#квоты)

### Configuration

All settings are environment variables, documented in [`.env.example`](.env.example).
The most important ones:

| Variable | Default | Purpose |
|---|---|---|
| `APP_ADDR` | `:8080` | HTTP listen address |
| `DATABASE_URL` | — | PostgreSQL connection string (required) |
| `JWT_SECRET` | — | HS256 signing key, **32+ bytes** (required) |
| `PUBLIC_BASE_URL` | `http://localhost:8080` | Absolute HTTP(S) base URL for share links; HTTPS in production; no credentials/query/fragment |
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
make test-critical          # 13 barrier-based SQL regressions, each repeated 3 times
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
```

On Arch, `CHROMIUM_PATH=/usr/bin/chromium` uses system Chromium instead. B4/B5 tests use a
controlled HTTP fixture; B7 E2E uses the shipped Go backend, PostgreSQL 17 and temporary
storage. It includes genuine JWT expiry (about 32 seconds), a Web Locks barrier across
two tabs, TOTP enrollment/login/replay, 1001 folders, upload/download and image/PDF preview.
Test accounts, profiles and containers are isolated and removed after execution.
The CI Chromium job selects the signed official Ubuntu archive before Playwright first
invokes APT, then installs OS dependencies and the browser. APT has bounded retries and
timeouts; any installation failure still fails the job. Browser fixtures and real backend
E2E remain required. See [CI runner recovery](docs/CI_RUNNER_RECOVERY.md) for the current
runner incident and Docker restart diagnostics.

## Builds, releases and dependency audit

```bash
make build                   # backend build never regenerates frontend assets
make assets-check            # checksums + byte-identical pinned Tailwind rebuild
make docker-build            # production binary/templates/static assets/migrations, nonroot
make release VERSION=vX.Y.Z   # clean fixed HEAD, official Go 1.27.4, linux/amd64 candidate
(cd dist && sha256sum -c SHA256SUMS)
python3 scripts/ci/scan.py --image gocloudengine:YOUR_LOCAL_TAG
```

`release.yml` runs on version tags or explicit dispatch, repeats CI, builds/checks the
binary twice, verifies it equals the container binary, generates SBOM/checksums and runs
a production TLS/readiness/restore smoke. It saves candidates as Actions artifacts and
**does not publish a release or registry image**. These workflows reference no publishing secrets.
For a local uncommitted dry-run use `release.py --allow-dirty --version local-test`; its
build metadata explicitly records `dirty=true`. Such output is not a release.
Both modes require the exact official Go toolchain; `--allow-dirty` does not bypass
that check. A successful PR CI is separate from execution of the security and release
workflows. See [B7.10 acceptance](docs/B7_IMPLEMENTATION.md#b710--release-acceptance-a20)
for the verified revision, remaining release validation and safe dispatch prerequisites.
The current Go 1.27.4 security update, verification results and remaining remote gates are
recorded in [Go 1.27.4 security update](docs/GO_1_27_4_SECURITY.md).

`security.yml` runs weekly/on demand. Go reachability, all Go modules, final image and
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

Use [B2 production deployment](docs/B2_IMPLEMENTATION.md), not the development Compose,
for public TLS ingress, secrets, DB role separation and hardening. Paired offline backup:

```bash
python3 scripts/backup.py --env-file .env.prod backup backups/NEW_EMPTY_DIRECTORY
python3 scripts/backup.py verify backups/NEW_EMPTY_DIRECTORY
# Restore only into explicitly selected fresh recovery volumes/environment:
python3 scripts/backup.py --env-file .env.recovery restore backups/NEW_EMPTY_DIRECTORY
```

Upgrade to schema 15 with writers and maintenance stopped and a verified paired backup. Run `app migrate up`, then apply the runtime grants in production or lightweight Compose. Existing file names, accounts, quotas and upload tombstones are preserved. A dirty state or an unknown migration result requires inspection on the primary. Rollback restores the matching database and storage backup into a fresh recovery target. [Upgrade and rollback](docs/BETA7_LARGE_FILES.md#обновление-и-копии)

Offline backup pairs PostgreSQL with the object tree, staging and the upload journal. Restore verifies file SHA-256 and acknowledged upload prefixes. `app fsck` reads data and reports consistency. Reconciler reclaims abandoned staging after confirmed A02 aborts. [Backup and restore](docs/LIGHTWEIGHT.md#резервное-копирование-и-восстановление)

The browser uses `/api/v1/upload-sessions`. Old clients can continue to use `POST /api/v1/files` with its finite multipart budget. A positive `MAX_UPLOAD_BYTES` limits both paths. The largest completed upload and download in the local acceptance run was 10 GiB. [Configuration and measured limits](docs/BETA7_LARGE_FILES.md)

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
