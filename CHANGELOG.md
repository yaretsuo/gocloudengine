# Changelog

## v1.2.0

- [Upgrade directly from RC5](docs/UPGRADE.md#обновление-до-v120) on PostgreSQL 16.16. The v1.2.0 migration applies schemas 19–23 in order. Set `GCE_PORT=8080` before switching Compose to keep the RC5 default.
- Includes the standalone setup and account management changes listed under v1.1.0 below.

- Preview images in a fullscreen gallery, navigate and search PDFs, play supported media and inspect bounded text. Validate image formats and dimensions before decoding and cache thumbnails.
- Manage transfers and resume interrupted uploads from confirmed offsets.
- Filter and sort files with advanced search. Schema 20 records modification dates.
- Replace files explicitly and manage previous versions. Schema 21 tracks generations, quota and expiry. Replacing or restoring content revokes public links.
- Choose Home (default) or My Drive in Account settings → Preferences. Schema 22 stores the start page per account.
- Create expiring personal API keys in Settings. Confirm with the account password and TOTP when enabled. Grant Upload, Read, Write and Delete independently. Schema 23 binds upload sessions and version actions to the issuing key.
- Restrict upload receipts without Read, keep download errors private and limit concurrent downloads across keys.
- Include search, version history and API key guides in the deployment kit. Upgrade with stopped writers and a verified paired backup. Both restore procedures invalidate restored keys and cancel their unfinished uploads.

## v1.1.0

Development milestone only. No standalone release was published.

- Install from a verified standalone Compose file with two long-lived services, App and PostgreSQL. The release page includes the digest-pinned online configuration. The signed kit retains version tags for offline loading.
- Publish one web port on `127.0.0.1:18473` by default. Set `GCE_PORT=8080` before upgrading to retain the old binding.
- Require a one-time token for first administrator setup. Run `docker compose exec app /app setup-token` after startup for the configured Setup URL and token. The separate token service and experimental bootstrap gateway are gone.
- Simplify quota selection and temporary password generation. Administrators can permanently delete another account with password and TOTP confirmation. Cleanup resumes after restart or paired restore.
- Coordinate upload and copy writes with cleanup using storage locks and a fresh check of the pending operation. Preserve the upload journal and cleanup confirmations.
- Schema 19 adds account deletion and upload cleanup tracking. It runs as part of the direct upgrade to v1.2.0.
- [Release notes](docs/RELEASE_NOTES.md#v110) · [Deployment](docs/DOCKER_DEPLOYMENT.md) · [Release verification](docs/RELEASE_VERIFICATION.md).

## v1.0.1

- Prepare the first Stable distribution for publication with the RC5 functionality and accepted Stable deployment, security, full-host resource, browser and recovery verification.
- Accept Docker archive `repositories` metadata only when it matches the verified image tag and final layer digest. Verify both exported OCI images during build-only acceptance and the tagged release workflow.
- Preserve the signed checksum, build provenance and OCI manifest verification contract. Build-only artifacts remain unsigned.
- Keep PostgreSQL 16.16, schema 18 and Go 1.27.5. Include the accepted `golang.org/x/net` v0.64.0 security fix.
- Retain the original `v1.0.0` tag. Its tagged workflow failed during OCI archive verification and no GitHub Release was published for it.
- [Release notes](docs/RELEASE_NOTES.md) · [Deployment](docs/DOCKER_DEPLOYMENT.md) · [Release verification](docs/RELEASE_VERIFICATION.md).

## v1.0.0

*Historical tagged candidate. No GitHub Release was published for this tag.*

- Stabilize the RC5 file workspace, resumable uploads, native downloads and streaming ZIP without changing schema 18 or PostgreSQL 16.16.
- Generate standalone Compose and the offline installation kit from one versioned source; verify all nine service references in the digest-pinned OCI Stack.
- Verify RC5 → Stable in-place compatibility, paired recovery and resumable upload continuity. Document the 24-hour operational RPO target and measured recovery profile.
- Complete a 90-minute full-host OCI resource acceptance on headless Debian 13 with 1 GiB RAM, 1 vCPU and no swap under the tested workload.
- Require real workspace backend E2E on Chromium and Firefox against PostgreSQL 16.16.
- Use keyless signatures for release checksums, build provenance and the OCI manifest mapping, with independent verification before owner-approved publication.
- [Release notes](docs/RELEASE_NOTES.md) · [Deployment](docs/DOCKER_DEPLOYMENT.md) · [Release verification](docs/RELEASE_VERIFICATION.md).

## v1.0.0-rc.5 (candidate)

- Refine Graphite Glass with Home, Starred, keyboard and marquee selection, and zero-byte file creation.
- Move or trash selections from one folder, restore independent files and copy files with separate storage. Batch results distinguish completed, failed, uncertain and unstarted items.
- Stream folders and mixed selections as ZIP archives with ZIP64 support. Single files keep their native download flow.
- Correct HTTPS scheme detection and document trusted ingress, private proxy logs and recovery after interrupted operations.
- Upgrade RC4 from clean schema 17 to 18 on PostgreSQL 16.16. Verify a paired database and storage backup first. [Upgrade and rollback](docs/UPGRADE.md) · [Limits and deployment notes](docs/RELEASE_NOTES.md)

## v1.0.0-rc.4

- Ship the Graphite Glass interface across setup, sign-in, the file workspace, Account Settings and public links.
- Update Administration with CPU, memory, uptime and database pool metrics. When effective CPU capacity is unavailable, CPU usage is labeled relative to one logical CPU.
- Let signed-in users change their password with their current password and a fresh TOTP code when enabled. Successful changes revoke existing sessions and record a `change_password` audit event.
- Upgrade RC3 from schema 16 to 17. Verify a paired database and storage backup before updating and use RC3 tools on fresh volumes for rollback. [Upgrade and rollback](docs/UPGRADE.md)

## v1.0.0-rc.2

- Install the same prebuilt Linux images from a standalone Compose file or an OCI artifact.
- Provision PostgreSQL, separate database roles and volume-backed credentials automatically.
- Create the first account with a one-time web setup token and choose a storage quota.
- Publish HTTP on loopback by default and support a host HTTPS reverse proxy.
- Back up and restore PostgreSQL and files together, including resumable upload state.
- Keep the RC1 production and lightweight profiles and support importing a verified RC1 backup.
- Wait for PostgreSQL before one-shot jobs connect and serialize role provisioning during restart.
- Use PostgreSQL 16.16, patched Alpine packages and a Distroless Debian 13 runtime.

## v1.0.0-rc.1

- The release workflow builds a Linux amd64 candidate with a local GHCR tag, checks both deployment profiles and assembles one installer for production and lightweight.
- Production Compose accepts a digest-pinned application image from `APP_IMAGE`. The versioned local archive works with both profiles.
- GitHub Actions runs the existing Firefox regressions and retains results alongside Chromium. The JavaScript step includes session and fixture checks.
- Firefox retries known bodyless requests after JWT refresh even when the browser omits the `Request.body` property.
- Installation, upgrade, paired recovery and rollback instructions cover schema 15 and the earlier supported source schemas.
- The lightweight installation sets the parent directory's search permission for the HAProxy group, including when setup uses a restrictive umask.

RC1 carries forward Beta 7 Final's resumable uploads, Unlimited quota for new accounts, and approved interface. Existing finite quotas, including zero, retain their values. [Release notes](docs/RELEASE_NOTES.md) · [Acceptance](docs/RC1_ACCEPTANCE.md)
