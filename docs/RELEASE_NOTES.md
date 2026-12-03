# GoCloudEngine v1.0.0-rc.1

GoCloudEngine is a single-host file cloud with isolated user accounts, TOTP, public file links, and resumable uploads. RC1 uses PostgreSQL schema 15 and includes the Beta 7 interface with light and dark themes, keyboard controls, multi-selection, and Transfers.

- Transfers shows confirmed bytes, pause and resume, and server verification. With the original file, an interrupted upload can continue from its confirmed byte offset.
- New accounts default to Unlimited. Existing quotas stay in effect. Disk, inode, staging and journal budgets still govern admission.
- Firefox renews expired access credentials across tabs when sending requests with no body.
- The Linux amd64 installation kit contains production Compose with containerized TLS and lightweight Compose with two persistent containers and HAProxy on the host. A paired backup includes PostgreSQL, file blobs, staging and the upload journal.

See the acceptance report for the tested image digest, system requirements, physical-device coverage and release status. Use the same distribution's image archive, install archive, checksums and CycloneDX SBOMs for acceptance. [Acceptance](RC1_ACCEPTANCE.md) · [Installation](INSTALL.md) · [Upgrade and rollback](UPGRADE.md)
