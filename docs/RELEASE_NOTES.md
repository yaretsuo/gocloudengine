# GoCloudEngine release notes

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
