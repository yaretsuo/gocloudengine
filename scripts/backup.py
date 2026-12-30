#!/usr/bin/env python3
"""Offline, paired PostgreSQL/storage backups. Requires Docker Compose + Python stdlib.

No command restarts writers. A failed or unverified restore remains offline.
"""
import argparse
import csv
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import tarfile

ROOT = Path(__file__).resolve().parents[1]
ARTIFACTS = ("database.dump", "storage.tar", "files.csv", "journal.csv")
RESUMABLE_SCHEMAS = (15, 16, 17, 18, 19, 20, 21, 22, 23)
VERSIONED_SCHEMAS = (21, 22, 23)
KEY = re.compile(r"[0-9a-f]{2}/[0-9a-f]{2}/[0-9a-f-]{36}\Z")
ID = re.compile(r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\Z")
FILES_SQL = """COPY (SELECT id,owner_id,storage_key,size,encode(sha256,'hex') AS sha256,
 coalesce(upload_operation_id::text,'') AS upload_operation_id,name,mime,folder_id,created_at,deleted_at
 FROM files ORDER BY id) TO STDOUT WITH CSV HEADER"""
VERSIONS_SQL = """COPY (SELECT v.id,v.owner_id,v.storage_key,v.size,encode(v.sha256,'hex') AS sha256,
 coalesce(v.upload_operation_id::text,'') AS upload_operation_id,f.name,v.mime,f.folder_id,v.created_at,f.deleted_at,
 v.file_id,f.current_version_id,f.content_generation,v.archived_at,v.purge_started
 FROM file_versions v JOIN files f ON f.id=v.file_id AND f.owner_id=v.owner_id ORDER BY v.id) TO STDOUT WITH CSV HEADER"""
JOURNAL_SQL = "COPY (SELECT * FROM upload_operations ORDER BY id) TO STDOUT WITH CSV HEADER"


def digest(stream):
    result = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1 << 20), b""):
        result.update(chunk)
    return result.hexdigest()


def safe_name(name):
    path = PurePosixPath(name)
    if path.is_absolute() or ".." in path.parts:
        raise ValueError("unsafe archive path")
    return str(path)


def staging_digest(stream, confirmed, chunk):
    whole = hashlib.sha256()
    prefix = bytes(32)
    while confirmed:
        part = hashlib.sha256()
        left = min(chunk, confirmed)
        confirmed -= left
        while left:
            data = stream.read(min(left, 1 << 20))
            if not data:
                raise ValueError("truncated confirmed upload prefix")
            part.update(data)
            whole.update(data)
            left -= len(data)
        prefix = hashlib.sha256(prefix + part.digest()).digest()
    for data in iter(lambda: stream.read(1 << 20), b""):
        whole.update(data)
    return whole.hexdigest(), prefix.hex()


def storage_hashes(path=None, *, source=None, prefixes=None):
    result = {}
    checked = {}
    prefixes = prefixes or {}
    with tarfile.open(path, "r|*", fileobj=source) as archive:
        for member in archive:
            name = safe_name(member.name)
            if member.isdir():
                continue
            if name in result:
                raise ValueError("duplicate archive file")
            if member.isfile():
                with archive.extractfile(member) as source:
                    if name in prefixes:
                        confirmed, chunk, _ = prefixes[name]
                        full, checked[name] = staging_digest(source, confirmed, chunk)
                        result[name] = (member.size, full)
                    else:
                        result[name] = (member.size, digest(source))
            elif member.islnk() and safe_name(member.linkname) in result:
                target = safe_name(member.linkname)
                result[name] = result[target]
                if name in prefixes and prefixes[name] == prefixes.get(target):
                    checked[name] = checked[target]
            else:
                raise ValueError("unsupported archive entry (symlink/device/unknown hard link)")
    for name in prefixes.keys() & result.keys():
        if checked.get(name) != prefixes[name][2]:
            raise ValueError("invalid confirmed upload prefix: " + name)
    return result


def rows(path):
    with path.open(newline="") as source:
        yield from csv.DictReader(source)


def staged_sessions(path, version):
    stages, prefixes = [], {}
    for op in rows(path):
        if ("session_request_id" in op) != (version in RESUMABLE_SCHEMAS):
            raise ValueError("upload journal schema differs from backup manifest")
        if op["state"] != "pending" or not op.get("session_request_id"):
            continue
        confirmed = int(op["confirmed_bytes"])
        if not confirmed:
            continue  # Crash can leave no file or an unconfirmed first part.
        operation, key = op["id"], op["storage_key"]
        size, chunk = int(op["declared_size"]), int(op["chunk_bytes"])
        prefix = op["prefix_sha256"].removeprefix("\\x")
        if not ID.fullmatch(operation) or not KEY.fullmatch(key) or not 0 < confirmed <= size:
            raise ValueError("invalid pending upload identity or size")
        if not 1 << 20 <= chunk <= 64 << 20 or not re.fullmatch(r"[0-9a-f]{64}", prefix):
            raise ValueError("invalid pending upload prefix metadata")
        stage = f"objects/.tmp/uploads/{operation}/{key.replace('/', '_')}/{operation}"
        published = f"objects/{key}" if confirmed == size else None
        stages.append((stage, published, confirmed, confirmed + min(chunk, size - confirmed)))
        prefixes[stage] = (confirmed, chunk, prefix)
        if published:
            prefixes[published] = prefixes[stage]
    return stages, prefixes


def verify(path):
    manifest = json.loads((path / "manifest.json").read_text())
    version = manifest.get("schema_version")
    supported = (manifest.get("format"), version) == (1, None) or (
        manifest.get("format") == 2 and version in RESUMABLE_SCHEMAS)
    if not supported or set(manifest["sha256"]) != set(ARTIFACTS):
        raise ValueError("unsupported/incomplete backup manifest")
    for name in ARTIFACTS:
        with (path / name).open("rb") as source:
            if digest(source) != manifest["sha256"][name]:
                raise ValueError("artifact SHA-256 mismatch: " + name)
    stages, prefixes = staged_sessions(path / "journal.csv", version)
    blobs = storage_hashes(path / "storage.tar", prefixes=prefixes)
    for stage, published, confirmed, maximum in stages:
        present = blobs.get(stage) or blobs.get(published)
        if not present or not confirmed <= present[0] <= maximum:
            raise ValueError("missing or invalid upload staging length: " + stage)
    keys = set()
    references = {}
    targets = {}
    current = set()
    for row in rows(path / "files.csv"):
        if version in VERSIONED_SCHEMAS:
            logical = (row["owner_id"], row["file_id"])
            pointer = row["current_version_id"]
            if targets.setdefault(logical, pointer) != pointer or (row["id"] == pointer) != (not row["archived_at"]):
                raise ValueError("inconsistent current version")
            if row["id"] == pointer:
                current.add(logical)
        key = row["storage_key"]
        if not KEY.fullmatch(key) or key in keys:
            raise ValueError("invalid or duplicate storage key")
        keys.add(key)
        expected = (int(row["size"]), row["sha256"].lower())
        if blobs.get("objects/" + key) != expected:
            raise ValueError("missing/corrupt blob for file " + row["id"])
        operation = row["upload_operation_id"]
        if operation:
            if operation in references:
                raise ValueError("file/upload journal invariant violation")
            references[operation] = (row["id"], row["owner_id"], key, row["size"], expected[1])
            if version in VERSIONED_SCHEMAS:
                references[operation] += (row["file_id"],)
    if current != targets.keys():
        raise ValueError("missing current version")
    operations = set()
    for op in rows(path / "journal.csv"):
        operation = op["id"]
        if operation in operations:
            raise ValueError("duplicate upload operation")
        operations.add(operation)
        if op["state"] not in ("pending", "committed", "aborted"):
            raise ValueError("invalid upload state")
        expected = references.pop(operation, None)
        if expected is not None:
            identity = (op["file_id"], op["owner_id"], op["storage_key"], op["size"], op["sha256"].removeprefix("\\x").lower())
            if version in VERSIONED_SCHEMAS:
                identity += (op["replace_file_id"] or op["file_id"],)
            if op["state"] != "committed" or identity != expected:
                raise ValueError("file/upload journal invariant violation")
        if op["state"] != "committed" and op["storage_key"] in keys:
            raise ValueError("noncommitted upload referenced by files")
    if references:
        raise ValueError("file/upload journal invariant violation")
    return blobs


class Deployment:
    def __init__(self, env_file, profile="production"):
        filename = {"production": "docker-compose.prod.yml", "lightweight": "docker-compose.lightweight.yml"}[profile]
        self.command = ["docker", "compose", "--env-file", str(env_file), "-f", str(ROOT / filename)]
        config = json.loads(self.compose("config", "--format", "json", capture=True))
        self.project = config["name"]
        self.admin_user = config["services"]["db"]["environment"]["POSTGRES_USER"]
        self.image = config["services"]["app"]["image"]
        self.stop_services = ("proxy", "app") if "proxy" in config["services"] else ("app",)

    def compose(self, *args, capture=False, source=None, out=None):
        return subprocess.run(self.command + list(args), check=True,
                              stdin=subprocess.DEVNULL if source is None else source,
                              stdout=subprocess.PIPE if capture else out).stdout

    def admin(self, *args, capture=False, source=None, out=None):
        return self.compose("exec", "-T", "db", "sh", "-ec",
                            'export PGPASSWORD="$(cat /run/secrets/db_admin_password)"; '
                            'export PGOPTIONS="-c timezone=UTC -c datestyle=ISO"; exec "$@"',
                            "sh", *args, "--username", self.admin_user, "--dbname", "gocloudengine",
                            capture=capture, source=source, out=out)

    def sql(self, sql, out=None):
        return self.admin("psql", "-X", "-qAt", "--set=ON_ERROR_STOP=1", "-c", sql,
                          capture=out is None, out=out)

    def assert_quiescent(self):
        ids = subprocess.check_output(["docker", "ps", "-q", "--filter", "label=com.docker.compose.project=" + self.project]).split()
        if ids:
            containers = json.loads(subprocess.check_output(["docker", "inspect", *[item.decode() for item in ids]]))
            for item in containers:
                if item["Config"]["Labels"].get("com.docker.compose.service") != "db":
                    raise ValueError("writers/one-off containers still running; leave deployment offline")
        sessions = self.sql("SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type='client backend'").strip()
        if sessions != b"0":
            raise ValueError("other database clients remain; stop all external writers/maintenance")
        if self.sql("SELECT count(*) FROM pg_prepared_xacts WHERE database=current_database()").strip() != b"0":
            raise ValueError("prepared transactions require manual resolution")

    def storage(self, command, source=None, out=None, capture=False):
        return self.compose("run", "--rm", "--no-deps", "-T", "storage-tool", "-ec", command,
                            source=source, out=out, capture=capture)

    def restored_storage_hashes(self):
        args = self.command + ["run", "--rm", "--no-deps", "-T", "storage-tool", "-ec", "tar -C /data -cf - ."]
        with subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE) as process:
            try:
                hashes = storage_hashes(source=process.stdout)
                while process.stdout.read(1 << 20):
                    pass  # Drain trailing tar padding and check the producer's exit status.
            finally:
                process.stdout.close()
            status = process.wait()
            if status:
                raise subprocess.CalledProcessError(status, args)
        return hashes


def backup(deployment, path):
    # mkdir(exist_ok=False) prevents overwriting a known-good backup.
    path.mkdir(mode=0o700, parents=False)
    deployment.compose("stop", *deployment.stop_services)
    deployment.assert_quiescent()
    schema = deployment.sql("SELECT version::text||':'||dirty::text FROM schema_migrations").strip()
    if schema not in (b"12:false", b"13:false", b"14:false", b"15:false", b"16:false", b"17:false", b"18:false", b"19:false", b"20:false", b"21:false", b"22:false", b"23:false"):
        raise ValueError("backup requires a clean schema between 12 and 23")
    version = int(schema.split(b":", 1)[0])
    with (path / "database.dump").open("wb") as out:
        deployment.admin("pg_dump", "--format=custom", "--no-owner", "--no-acl", out=out)
    with (path / "storage.tar").open("wb") as out:
        deployment.storage("tar -C /data -cf - .", out=out)
    for filename, query in (("files.csv", VERSIONS_SQL if version in VERSIONED_SCHEMAS else FILES_SQL), ("journal.csv", JOURNAL_SQL)):
        with (path / filename).open("wb") as out:
            deployment.sql(query, out=out)
    deployment.assert_quiescent()
    checksums = {}
    for name in ARTIFACTS:
        with (path / name).open("rb") as source:
            checksums[name] = digest(source)
    manifest = {"format": 1, "created_at": datetime.now(timezone.utc).isoformat(),
                "image": deployment.image, "sha256": checksums}
    if version in RESUMABLE_SCHEMAS:
        manifest.update(format=2, schema_version=version)
    (path / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
    verify(path)


def restore(deployment, path):
    expected = verify(path)  # Before changing the target.
    version = json.loads((path / "manifest.json").read_text()).get("schema_version")
    deployment.compose("up", "-d", "--wait", "db")
    deployment.assert_quiescent()
    if deployment.sql("SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='public'").strip() != b"0":
        raise ValueError("restore target database is not empty")
    if deployment.sql("SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='public'").strip() != b"0":
        raise ValueError("restore target has existing public functions")
    deployment.compose("run", "--rm", "--no-deps", "db-bootstrap")
    # Populate a NEW named storage volume from the nonroot application image.
    deployment.compose("run", "--rm", "--no-deps", "app", "version")
    if deployment.storage("find /data -mindepth 1 ! -name .keep -print -quit", capture=True).strip():
        raise ValueError("restore target storage is not empty")
    deployment.sql("DROP SCHEMA public; CREATE SCHEMA public AUTHORIZATION gce_migration")
    with (path / "database.dump").open("rb") as source:
        deployment.admin("pg_restore", "--single-transaction", "--exit-on-error", "--no-owner", "--no-acl", "--role=gce_migration", source=source)
    restored = deployment.sql("SELECT version::text||':'||dirty::text FROM public.schema_migrations").strip()
    accepted = {f"{version}:false".encode()} if version is not None else {b"12:false", b"13:false", b"14:false"}
    if restored not in accepted:
        raise ValueError("restored schema differs from backup manifest")
    for filename, query in (("files.csv", VERSIONS_SQL if version in VERSIONED_SCHEMAS else FILES_SQL), ("journal.csv", JOURNAL_SQL)):
        if deployment.sql(query) != (path / filename).read_bytes():
            raise ValueError("restored metadata differs: " + filename)
    # Compare the original journal first. Invalidation aborts only key-owned
    # pending uploads. Keep the runtime role offline until it succeeds.
    if version == 23:
        deployment.sql("UPDATE public.personal_api_keys SET revoked_at=clock_timestamp(),"
                       "revocation_reason='restore' WHERE revoked_at IS NULL; "
                       "DELETE FROM public.personal_api_keys; TRUNCATE public.refresh_tokens")
    deployment.compose("run", "--rm", "--no-deps", "db-bootstrap")
    with (path / "storage.tar").open("rb") as source:
        deployment.storage("tar -C /data -xof -", source=source)
    # Hash a fresh tar stream from the restored volume, including staging.
    if deployment.restored_storage_hashes() != expected:
        raise ValueError("restored storage SHA-256/size differs")
    deployment.compose("run", "--rm", "--no-deps", "app", "fsck")
    deployment.assert_quiescent()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", type=Path)
    parser.add_argument("--profile", choices=("production", "lightweight"), default="production")
    parser.add_argument("command", choices=("backup", "verify", "restore"))
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    os.umask(0o077)
    if args.command == "verify":
        verify(args.directory)
    else:
        default_env = ".env.lightweight" if args.profile == "lightweight" else ".env.prod"
        deployment = Deployment(args.env_file or ROOT / default_env, args.profile)
        (backup if args.command == "backup" else restore)(deployment, args.directory)
    print("Verified. Start writers after completing the recovery checklist.")


if __name__ == "__main__":
    main()
