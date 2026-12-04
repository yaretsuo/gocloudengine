# GoCloudEngine v1.0.0-rc.1

GoCloudEngine is a single-host file cloud with isolated user accounts, TOTP, public file links, and resumable uploads. RC1 uses PostgreSQL schema 15 and includes the Beta 7 interface with light and dark themes, keyboard controls, multi-selection, and Transfers.

- Transfers shows confirmed bytes, pause and resume, and server verification. With the original file, an interrupted upload can continue from its confirmed byte offset.
- New accounts default to Unlimited. Existing quotas stay in effect. Disk, inode, staging and journal budgets still govern admission.
- Firefox renews expired access credentials across tabs when sending requests with no body.
- The Linux amd64 installation kit contains production Compose with containerized TLS and lightweight Compose with two persistent containers and HAProxy on the host. A paired backup includes PostgreSQL, file blobs, staging and the upload journal.

## Acceptance status

The lightweight profile passed resource acceptance on Debian 13 with **1 GiB RAM and 1 vCPU** and swap disabled. Available memory stayed above 401.9 MiB during normal load and 311.0 MiB at peak. **2 GiB RAM is recommended.** The 768 MiB profile is experimental and unsupported.

**NO-GO for publication** pending GitHub Actions CI, Security and Release results for the tested revision.

Offline upgrades and rollback were exercised from Beta 3 (schema 12), Beta 5 (13), Beta 7 (14) and Beta 7 Final (15). The Beta 7 Final drill resumed a restored upload session and checked the completed file by SHA-256. [Upgrade and rollback](UPGRADE.md)

Use the image archive, install archive, checksums and CycloneDX SBOMs from the same distribution. The acceptance report records the tested image digest, measured limits and physical-device coverage. [Acceptance](RC1_ACCEPTANCE.md) · [Installation](INSTALL.md)
