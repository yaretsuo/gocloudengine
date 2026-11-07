<div align="center">

# ☁️ GoCloudEngine

**A self-hosted, SaaS-style file storage platform written in Go.**

Upload, organize and share files on your own infrastructure — with a polished web UI,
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
| ![My files — light theme](docs/screenshots/my-files-light.png) | ![My files — dark theme](docs/screenshots/my-files-dark.png) |
| **File actions** | **Public share link** |
| ![File context menu](docs/screenshots/context-menu.png) | ![Share link modal](docs/screenshots/share-modal.png) |
| **Drag & drop upload** | **Sign in** |
| ![Drag and drop upload](docs/screenshots/drag-and-drop.png) | ![Sign in page](docs/screenshots/login-light.png) |

## ✨ Features

- 🖥️ **Web UI with dark / light theme** — responsive layout, breadcrumbs, context menus,
  drag & drop upload and a clean file browser. Theme choice is remembered locally.
- 🔐 **Silent refresh** — short-lived access tokens are renewed transparently in the
  background, including concurrent requests, so users stay signed in without interruption.
- 🛡️ **Two-factor authentication (TOTP)** — enroll from the UI, confirm a 6-digit code,
  and the login flow automatically asks for it when 2FA is enabled.
- 🔗 **Public share links** — create capability URLs for any file with an optional expiry
  (7 days by default, 90 days max). Anyone with the link can download; no account needed.
- 📤 **Streaming uploads** — confirmed PostgreSQL admission precedes staging; atomic
  no-overwrite publication and journaled finalization preserve blobs on unknown COMMIT.
- 📥 **Streaming downloads with Range support** — resumable downloads and media seeking work.
- 🖼️ **Image and PDF preview** — click a file card to inspect it in a modal without downloading.
- 📁 **Folders, moves and quota** — nested folder tree with cycle-safe moves, per-user
  storage quota enforced before bytes are committed.
- 🗑️ **Soft delete + background janitor** — deleted files are retained for a configurable
  window, then hard-deleted together with their blobs; read-only `fsck` audits consistency.
- 🧱 **Clean, testable architecture** — handlers → services → repositories, with storage
  hidden behind an interface and integration tests against real PostgreSQL.

## 🚀 Quick Start

### Prerequisites

- **Go 1.27+**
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
and maintenance binaries before migration/activation; seamless mixed-version rollout is not supported.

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
multi-stage (`golang:1.27-alpine` → `distroless/static:nonroot`) and runs as UID/GID 65532.
</details>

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
| `MAX_UPLOAD_BYTES` | `1073741824` | Maximum size of a single upload: 1 byte..1 TiB; staging budget must cover it |
| `UPLOAD_ROLLOUT_ENABLED` | `false` | Activate journaled uploads and reconciler after the rollout gate |
| `UPLOAD_JOURNAL_MAX_BYTES` | `0` | Operator-measured journal admission threshold; required when enabling |
| `DEFAULT_QUOTA_BYTES` | `5368709120` | Default per-user quota |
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
`STORAGE_ROOT`, behind a `Storage` interface — which keeps an S3 backend a drop-in
addition requiring its own contracts later. Uploads confirm pending on primary, stream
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
make test              # unit tests with the race detector
make test-integration  # integration tests (requires Docker / testcontainers)
make lint              # golangci-lint
```

## 🛠 What I'd do next

- **WebDAV endpoint** — mount storage as a network drive in Finder, Explorer and rclone.
- **S3-compatible backend** — implement the existing `Storage` interface for AWS S3,
  MinIO and R2, enabling horizontal scaling and cheaper cold storage.
- **User registration** — self-service sign-up with email verification and invite codes,
  while keeping the CLI as an admin fallback.

## 📄 License

[MIT](LICENSE) © 2026 yaretsuo
