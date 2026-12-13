# Changelog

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
