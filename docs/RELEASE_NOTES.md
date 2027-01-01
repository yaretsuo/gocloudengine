# GoCloudEngine release notes

## v1.2.0

### Upgrade from v1.0.0-rc.5

**Upgrade directly from RC5 to v1.2.0 on PostgreSQL 16.16.** v1.1.0 was
never published. Its changes ship here, including one-time setup for new
installations, quota controls and permanent account deletion by an administrator.
Existing installations skip setup. The setup-token command in the installation
instructions is for new deployments only.

1. Close ingress and stop all writers and maintenance jobs. Confirm
   `version=18 dirty=false`. Back up the database and storage together,
   including upload staging. Test recovery on fresh volumes with RC5 tools.
2. Keep the project name, volumes, secrets and public origin. **Set
   `GCE_PORT=8080` in the project `.env` before starting the new Compose file**
   to retain the RC5 default. Keep any custom port. The new default is 18473.
3. Switch Compose and both images together. The v1.2.0 migrator applies
   19 → 20 → 21 → 22 → 23 in one run. Allow space for indexes and WAL.
   Verify grants, `version=23 dirty=false`, readiness, sign-in, file hashes,
   Trash, versions, quota, links and upload resume before reopening access.
4. For rollback, restore the original pair with RC5 tools on fresh volumes.
   Never run RC5 against schema 23 or use a down migration.

New installations start on schema 23. Clean intermediate builds on 19–22
can migrate directly to 23 after the same precautions. The v1.2.0 OCI restore
tool accepts only clean schema 23. Restore older archives with their matching
tools before upgrading. See [upgrade and rollback](https://github.com/yaretsuo/gocloudengine/blob/v1.2.0/docs/UPGRADE.md).

### Changes and limits

[Personal API keys](https://github.com/yaretsuo/gocloudengine/blob/v1.2.0/docs/API_KEYS.md) are available in Settings. Both restore tools invalidate all restored keys and cancel their unfinished uploads. Issue replacement keys after recovery.

The fullscreen viewer supports image galleries, PDF navigation and search,
native media and bounded text. Codec support depends on the browser. Large PDFs
can generate repeated thumbnail requests. Cached metadata can still be revalidated.
After reload, reselect the original file. Resume checks the confirmed
prefix with SHA-256 before sending the remaining bytes. ZIP downloads restart with a new ticket.

[Search](https://github.com/yaretsuo/gocloudengine/blob/v1.2.0/docs/ADVANCED_SEARCH.md) sees current files and can change between pages.
Existing files start with one version. For a matching file in the same folder,
choose Keep both, Replace or Cancel. Keep both adds a numeric suffix.
Explicit replacement and restore invalidate shares. Up to ten previous versions
remain available for 30 days each, including time in Trash. Budget quota for
history, pending uploads and delayed cleanup. [Version rules](https://github.com/yaretsuo/gocloudengine/blob/v1.2.0/docs/FILE_VERSIONS.md)

### Local acceptance

The unsigned candidate `38602c9` passed 10/10 standalone checks on Debian
13.8 with 1 GiB RAM, 1 vCPU and no swap. There were no OOM events or
unplanned restarts. App memory peaked at 352.05 MiB against a 352 MiB limit.
Allow 2 GiB RAM for headroom. A separate direct migration test verified RC5
data, file hashes and a partially uploaded file across a second migration run.

## v1.1.0

**Unpublished development milestone.** These notes describe the local
candidate. Use [v1.2.0](#v120) for installation and upgrades from RC5.

One verified Compose file starts a private file cloud on a single Linux amd64
host. Only the app and PostgreSQL stay running. One-shot jobs generate persistent
secrets, initialize PostgreSQL 16.16, migrate to schema 19 and grant runtime access.

### First installation

Use Docker Engine 29.7+ and Docker Compose 2.34+ with at least 1 GiB RAM,
1 vCPU and local storage for files, staging, PostgreSQL and backups.
Allow 2 GiB RAM for more headroom. Public access requires a trusted reverse
proxy with HTTPS. Keep the application port on loopback.

Follow `docs/RELEASE_VERIFICATION.md` to verify the signed checksums, build
provenance and OCI mapping. Save the verified digest-pinned online configuration
as `compose.yaml` in a new directory. Private GHCR packages require pull access.
For offline installation use the matching signed kit, version-tagged Compose
and image archives as described in `docs/DOCKER_DEPLOYMENT.md`.

```sh
docker compose up -d
# Wait for the app to become healthy before requesting the token.
docker compose exec app /app setup-token
```

Open the printed Setup URL (default `http://127.0.0.1:18473/setup`) on the
host or use the configured HTTPS origin. A fresh installation redirects
`/` to Setup and offers **Initial setup** on `/login`. All web pages share one port. If 18473 is busy,
set a free `GCE_PORT` in `.env` and rerun `docker compose up -d --wait`.
For SSH forwarding with a different browser port or a public HTTPS proxy,
set `GCE_PUBLIC_URL` to the browser origin as described in `docs/DOCKER_DEPLOYMENT.md`.
Enter the setup token, email and password, confirm the password and choose a
quota. Creating the first administrator invalidates the token. Select **Continue to sign in**.
Keep the token out of URLs and logs. Existing installations skip setup.

### Managing users and files

- Choose unlimited or custom storage and generate temporary passwords in
  Administration. Users replace temporary passwords at first sign-in.
- **Delete account is irreversible.** An administrator confirms deletion of
  another account with their password and a fresh TOTP code. Access and new
  shares or downloads stop immediately. Open streams may finish. Cleanup
  resumes after restart or restore and releases the email only when complete.
  Historical audit records, journal entries and backups have separate retention.
- Uploads and copies recheck pending operations under a storage lock so
  cleanup can safely coordinate with writers.

### Schema 19

Account deletion and upload cleanup tracking are included in the v1.2.0
migration. No intermediate images are required.

### System acceptance and sizing

The local candidate at `f96fe17` passed all 10 F.2.2 checks in 950.601 seconds
on 1 vCPU with about 900 MiB visible RAM and no swap. Coverage included
token-only setup, authentication, a 384 MiB transfer, interrupted upload recovery,
streaming ZIP, user isolation, deletion, planned restarts and paired recovery.
Peak VM RAM was 600.9 MiB and the sampled aggregate cgroup peak was 387.5 MiB.
No OOM or automatic restart was observed. CPU reached 100% and the restore
job and restored app each reached their 352 MiB limits. Size sustained workloads
and a public TLS proxy separately.

## v1.0.1

**GoCloudEngine 1.0.1 Stable — Lightweight. Smooth. Private.**

The first Stable distribution prepared for publication consolidates the features and security and recovery
work of the release candidates. It runs one Go application instance and
PostgreSQL 16.16 on a single Linux amd64 host, using local filesystem storage
and clean schema 18. The two-container OCI deployment, Graphite Glass UI,
Argon2id authentication with optional TOTP, file organization, public links,
resumable chunked uploads, native downloads and streaming ZIP/ZIP64 are retained.

### Release engineering corrections

The existing `v1.0.0` tag identifies the earlier Stable build attempt. Its
tagged workflow stopped during OCI archive verification and no GitHub Release
was published for that tag. The tag is retained at its original revision.

The `v1.0.1` verifier accepts Docker's documented `repositories` metadata when
its repository, tag and final layer digest agree with the verified OCI graph.
Both App and deployment-db archives now pass through the same structural and
content verification during build-only acceptance and the tagged workflow.
Build-only artifacts remain unsigned. The Stable dependency graph also includes
the previously accepted `golang.org/x/net` v0.64.0 security correction for
CVE-2026-97044 and CVE-2026-97047.

### Installing and upgrading

Use the signed release payload and verified OCI manifest digests, or the matching
offline installation kit and image archives. The standalone Compose and the copy
inside the installation kit come from the same versioned source. Follow the
verification procedure in `docs/RELEASE_VERIFICATION.md` before installation;
deployment and recovery instructions are in `docs/DOCKER_DEPLOYMENT.md`,
`docs/INSTALL.md` and `docs/UPGRADE.md`.

RC5 can upgrade in place with PostgreSQL 16.16 and schema 18 (18 → 18).
Stop writers, verify a paired database/storage backup, deploy the matching images,
run the normal migration and grants sequence, and check readiness, authentication,
file integrity and pending uploads. Roll back by restoring the verified RC5 pair
with RC5 tools on fresh volumes. Data after the recovery point requires a separate
transfer. PostgreSQL major upgrades remain deferred.

### Acceptance and recovery

- The Stable development candidate passed a full-host 90-minute acceptance on
  headless Debian 13 with 1 GiB configured RAM, 1 vCPU, no swap, Docker and the
  standard OCI limits. The workload included concurrent metadata, transfers,
  maintenance and recovery; SHA-256 matched for 1012 files and no OOM kills
  were observed. 2 GiB RAM is recommended for additional headroom.
- Four real workspace backend E2E scenarios passed in each of Chromium and
  Firefox with PostgreSQL 16.16 and clean schema 18. Both engines are required
  in CI alongside the existing authentication, administration and other regressions.
- The operational RPO target is 24 hours with successful, verified, independently
  stored paired backups. A local recovery drill restored a 33,625,600-byte archive
  with five files and 32 MiB of confirmed upload staging in 18.55 seconds,
  including fresh volumes, verification, startup and user access. The RTO target
  is 60 minutes for the agreed small dataset.
- Binary reproducibility was confirmed with the official Go 1.27.5 builder in
  the tested configuration. The release trust contract uses keyless signed
  SHA256SUMS, build provenance, four CycloneDX SBOMs and a separate signed
  OCI manifest mapping. The hosted synthetic OIDC smoke passed. Verify the
  actual Stable artifacts, signatures and manifest digests from the exact
  release commit and successful workflows before installing.

### Known limitations

- Resource acceptance covers the measured 90-minute loopback HTTP workload;
  public TLS reverse proxy overhead and arbitrary sustained workloads are outside
  that profile. Optional external Caddy was tested with a private CA; public ACME
  issuance was not tested. GoCloudEngine has no built-in ACME client.
- RPO depends on successful backup scheduling, independent storage and monitoring.
  The measured RTO uses locally available images and backup; host provisioning,
  remote archive retrieval and decryption are outside that measurement.
- The local host compiler incident T08-01 remains an infrastructure issue. OCI
  byte-for-byte reproducibility has not been established; the deployment-db build
  uses mutable package repositories as well as digest-pinned bases.
- During local extraction of the failed v1.0.0 run's DB archive, one byte
  differed from the authenticated ZIP contents. Re-extraction matched the
  original archive SHA-256 and all OCI blob digests. The cause of the local
  discrepancy remains undetermined. This observation is separate from the
  confirmed archive verifier defect and the existing host compiler incident.
- Single-host, single-instance deployment is the supported topology. The ZIP
  descriptor headroom check is non-atomic; an interrupted ZIP needs a new ticket.
  HTTP uploads above 4 GiB were not verified by the earlier ZIP64 acceptance.

## v1.0.0

*Historical tagged candidate. The tagged release workflow failed during OCI
archive verification. No GitHub Release was published for this tag.*

**GoCloudEngine 1.0.0 Stable — Lightweight. Smooth. Private.**

The first Stable version consolidates the features and security and recovery
work of the release candidates. It runs one Go application instance and
PostgreSQL 16.16 on a single Linux amd64 host, using local filesystem storage
and clean schema 18. The two-container OCI deployment, Graphite Glass UI,
Argon2id authentication with optional TOTP, file organization, public links,
resumable chunked uploads, native downloads and streaming ZIP/ZIP64 are retained.

### Installing and upgrading

Use the signed release payload and verified OCI manifest digests, or the matching
offline installation kit and image archives. The standalone Compose and the copy
inside the installation kit come from the same versioned source. Follow the
verification procedure in `docs/RELEASE_VERIFICATION.md` before installation;
deployment and recovery instructions are in `docs/DOCKER_DEPLOYMENT.md`,
`docs/INSTALL.md` and `docs/UPGRADE.md`.

RC5 can upgrade in place with PostgreSQL 16.16 and schema 18 (18 → 18).
Stop writers, verify a paired database/storage backup, deploy the matching images,
run the normal migration and grants sequence, and check readiness, authentication,
file integrity and pending uploads. Roll back by restoring the verified RC5 pair
with RC5 tools on fresh volumes. Data after the recovery point requires a separate
transfer. PostgreSQL major upgrades remain deferred.

### Acceptance and recovery

- The Stable development candidate passed a full-host 90-minute acceptance on
  headless Debian 13 with 1 GiB configured RAM, 1 vCPU, no swap, Docker and the
  standard OCI limits. The workload included concurrent metadata, transfers,
  maintenance and recovery; SHA-256 matched for 1012 files and no OOM kills
  were observed. 2 GiB RAM is recommended for additional headroom.
- Four real workspace backend E2E scenarios passed in each of Chromium and
  Firefox with PostgreSQL 16.16 and clean schema 18. Both engines are required
  in CI alongside the existing authentication, administration and other regressions.
- The operational RPO target is 24 hours with successful, verified, independently
  stored paired backups. A local recovery drill restored a 33,625,600-byte archive
  with five files and 32 MiB of confirmed upload staging in 18.55 seconds,
  including fresh volumes, verification, startup and user access. The RTO target
  is 60 minutes for the agreed small dataset.
- Binary reproducibility was confirmed with the official Go 1.27.5 builder in
  the tested configuration. The release trust contract uses keyless signed
  SHA256SUMS, build provenance, four CycloneDX SBOMs and a separate signed
  OCI manifest mapping. The hosted synthetic OIDC smoke passed. Verify the
  actual Stable artifacts, signatures and manifest digests from the exact
  release commit and successful workflows before installing.

### Known limitations

- Resource acceptance covers the measured 90-minute loopback HTTP workload;
  public TLS reverse proxy overhead and arbitrary sustained workloads are outside
  that profile. Optional external Caddy was tested with a private CA; public ACME
  issuance was not tested. GoCloudEngine has no built-in ACME client.
- RPO depends on successful backup scheduling, independent storage and monitoring.
  The measured RTO uses locally available images and backup; host provisioning,
  remote archive retrieval and decryption are outside that measurement.
- The local host compiler incident T08-01 remains an infrastructure issue. OCI
  byte-for-byte reproducibility has not been established; the deployment-db build
  uses mutable package repositories as well as digest-pinned bases.
- Single-host, single-instance deployment is the supported topology. The ZIP
  descriptor headroom check is non-atomic; an interrupted ZIP needs a new ticket.
  HTTP uploads above 4 GiB were not verified by the earlier ZIP64 acceptance.

## v1.0.0-rc.5 (candidate)

RC5 refines Graphite Glass and adds Home, Starred and empty file creation.
Select loaded items with the keyboard or drag a selection rectangle. Move or
trash up to 100 items from one source folder, restore up to 100 independent
files or copy up to 25 files. Copies have their own content and do not inherit
stars or public links. These operations run item by item. Check the result
before repeating an operation whose outcome is unknown.

Download a folder or a mixed selection as a streaming ZIP. Each archive can
include up to 100 selected roots, 512 entries, 128 files and 64 GiB of source
data. One archive can stream at a time. The descriptor check leaves headroom
at admission without reserving it atomically. Start a new download after an
interruption. Local testing covered a ZIP64 stream over 4 GiB from a sparse
source and a separate resumable HTTP upload of 64 MiB plus 17 bytes.

### Upgrade from RC4

Keep PostgreSQL at 16.16. Stop writers and verify a paired database and storage
backup before migrating clean schema 17 to 18. Existing items start unstarred.
Acceptance covered resuming an upload across the upgrade and restoring both
versions separately. To roll back, restore the RC4 pair with RC4 tools on fresh
volumes. Migration 18 down discards stars. A PostgreSQL major upgrade is
deferred. [Upgrade and recovery](UPGRADE.md)

### Deployment and verification limits

- Run one app instance on one Linux host with local storage. The app and
  PostgreSQL passed a short concurrent container test. PostgreSQL reached its
  memory limit without an observed OOM. The complete 1 GiB / 1 vCPU VPS profile
  including the OS and Docker remains unverified. We recommend 2 GiB RAM.
- Optional external Caddy 2.11.9 was tested with a private CA. Public ACME
  issuance was not tested. GoCloudEngine has no built-in ACME client.
  [OCI deployment and proxy settings](DOCKER_DEPLOYMENT.md)
- The pinned official Go 1.27.5 builder passed binary reproducibility checks
  on the tested snapshot. Host compiler incident T08-01 remains open.
  Byte-for-byte reproducibility of OCI images has not been established.

## v1.0.0-rc.4

RC4 ships Graphite Glass in the file workspace, setup, sign-in, public sharing
and Account Settings. The redesigned Administration panel reports application and
database-pool metrics. CPU usage is shown relative to one logical CPU when
effective capacity is unavailable. Account Settings supports password changes
with the current password and a fresh TOTP code when enabled. Success revokes
existing sessions and records a `change_password` audit event.

The Linux amd64 OCI stack runs two long-lived containers, the app and PostgreSQL.
The minimum profile of **1 GiB RAM and 1 vCPU without swap** was verified under
the RC4 acceptance workload. **2 GiB RAM is recommended.** [OCI deployment](DOCKER_DEPLOYMENT.md)

RC3 can upgrade in place from clean schema 16 to 17 after a verified paired
backup. Use RC3 tools for RC3 archives. For rollback, restore the RC3 backup to
fresh volumes and transfer any later data separately. [Upgrade, backup and rollback](UPGRADE.md)

## GoCloudEngine v1.0.0-rc.2

RC2 packages the Linux amd64 stack as a standalone Compose file and an OCI Compose
artifact. It provisions PostgreSQL 16.16 and volume-backed credentials, then uses
a one-time browser setup to create the first account. Existing production and
lightweight profiles remain available. [Docker deployment](DOCKER_DEPLOYMENT.md)

The corrected images passed local acceptance on Debian 13 with 1 GiB RAM,
one vCPU and swap disabled. The figures below are minimum guest `MemAvailable`.

- Tested app manifest `sha256:2531cf2329f106d4cca2e193085a675c9cc1d6ae28ec74eddfceb9cb761a1136`.
- Tested database manifest `sha256:439fa560b4b0430c942097ce1c30dc7ac8a391f3188094851d0113d0a069c9f4`.

| Phase | Sampling window | Available memory |
| --- | ---: | ---: |
| Idle | 900.7 s | 489.1 MiB |
| Normal load | 3,665.2 s | 309.9 MiB |
| Peak retry | 150.1 s | 221.4 MiB |
| Recovery | 240.5 s | 474.2 MiB |

The load ran for 3,600.5 seconds and completed six 1 GiB transfers in each
direction, including resume and SHA-256 verification. The first peak reached
the fixture's 12 GiB quota after the sustained run. The retry passed with a
16 GiB fixture quota. The app and database had zero OOM events and restarts.

The original stack passed a 6.05 GiB paired backup and restore, including
resuming an open upload. The restored volumes then upgraded to the corrected
images with matching account, file and credential fingerprints. A separate
paired restore on the corrected images verified the resumed upload by SHA-256.

Local verdict for the corrected RC2 candidate is **GO**. The original build
at `e12b94f` remains **NO-GO** because of restart failures and database image
security findings. The corrected image scans found zero HIGH or CRITICAL
findings. Hosted CI and publication are pending.

## GoCloudEngine v1.0.0-rc.1

GoCloudEngine is a single-host file cloud with isolated user accounts, TOTP, public file links, and resumable uploads. RC1 uses PostgreSQL schema 15 and includes the Beta 7 interface with light and dark themes, keyboard controls, multi-selection, and Transfers.

- Transfers shows confirmed bytes, pause and resume, and server verification. With the original file, an interrupted upload can continue from its confirmed byte offset.
- New accounts default to Unlimited. Existing quotas stay in effect. Disk, inode, staging and journal budgets still govern admission.
- Firefox renews expired access credentials across tabs when sending requests with no body.
- The Linux amd64 installation kit contains production Compose with containerized TLS and lightweight Compose with two persistent containers and HAProxy on the host. A paired backup includes PostgreSQL, file blobs, staging and the upload journal.

### Acceptance status

The lightweight profile passed resource acceptance on Debian 13 with **1 GiB RAM and 1 vCPU** and swap disabled. Available memory stayed above 401.9 MiB during normal load and 311.0 MiB at peak. **2 GiB RAM is recommended.** The 768 MiB profile is experimental and unsupported.

**NO-GO for publication** pending GitHub Actions CI, Security and Release results for the tested revision.

Offline upgrades and rollback were exercised from Beta 3 (schema 12), Beta 5 (13), Beta 7 (14) and Beta 7 Final (15). The Beta 7 Final drill resumed a restored upload session and checked the completed file by SHA-256. [Upgrade and rollback](UPGRADE.md)

Use the image archive, install archive, checksums and CycloneDX SBOMs from the same distribution. The acceptance report records the tested image digest, measured limits and physical-device coverage. [Acceptance](RC1_ACCEPTANCE.md) · [Installation](INSTALL.md)
