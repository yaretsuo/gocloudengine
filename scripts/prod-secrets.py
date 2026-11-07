#!/usr/bin/env python3
"""Create credentials once; TLS provisioning is intentionally separate."""
import os
from pathlib import Path
import secrets
import sys


def main():
    if len(sys.argv) != 2:
        raise SystemExit("usage: prod-secrets.py /protected/secrets-directory")
    root = Path(sys.argv[1])
    root.mkdir(mode=0o700, parents=True, exist_ok=True)
    if root.is_symlink() or root.stat().st_mode & 0o077:
        raise SystemExit("secrets directory must be private (mode 0700)")
    values = {name: secrets.token_hex(32) for name in (
        "db_admin_password", "runtime_password", "migration_password", "jwt_secret")}
    for name, role in (("runtime", "gce_runtime"), ("migration", "gce_migration")):
        values[name + "_dsn"] = (
            f"postgres://{role}:{values[name + '_password']}@db:5432/gocloudengine?sslmode=disable")
    if any((root / name).exists() for name in values):
        raise SystemExit("refusing to overwrite existing credentials")
    for name, value in values.items():
        fd = os.open(root / name, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as out:
            out.write(value + "\n")
            # Compose file secrets preserve host modes, not uid/gid overrides.
            # The parent stays 0700; individual read-only mounts serve nonroot.
            os.fchmod(out.fileno(), 0o444)
    print("Credentials created; install TLS PEM and store an encrypted off-host copy.")


if __name__ == "__main__":
    main()
