#!/usr/bin/env python3
"""Offline upgrade from a built historical image in a disposable Linux VM.

Requires rootful Docker, OpenSSL and a non-root haproxy system user in the VM.
Creates new gce-b6-upgrade-* Docker projects and volumes. Stops those projects
after the drill and leaves their volumes available for inspection.
"""
import argparse
from contextlib import ExitStack
import csv
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import pwd
import resource
import secrets
import socket
from statistics import mean
import subprocess
import tempfile
from threading import Event, Thread
import time
from urllib.parse import urlsplit
import uuid

from beta6_load import API, BLOCK, MIB, Client, ResumableClient, aware_otp, await_next_totp_step, check_transfer, seed_catalog

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("backup", ROOT / "scripts/backup.py")
backup = importlib.util.module_from_spec(spec)
spec.loader.exec_module(backup)


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def wait_ready(client):
    until = time.monotonic() + 30
    while time.monotonic() < until:
        try:
            if client.call("ready", "/readyz", status=(200, 503))[0] == 200:
                return
        except RuntimeError:
            pass
        time.sleep(0.25)
    raise RuntimeError("HTTPS readiness failed")


def timed(summary, name, fn, *args):
    stop_sampling = Event()
    available = []

    def sample():
        while True:
            for line in Path("/proc/meminfo").read_text().splitlines():
                if line.startswith("MemAvailable:"):
                    available.append(int(line.split()[1]))
                    break
            if stop_sampling.wait(0.1):
                return

    started = time.monotonic()
    sampler = Thread(target=sample)
    sampler.start()
    try:
        value = fn(*args)
    finally:
        stop_sampling.set()
        sampler.join()
    summary[name] = round(time.monotonic() - started, 3)
    summary.setdefault("phase_memory", {})[name] = {
        "samples": len(available), "available_min_kib": min(available), "available_mean_kib": round(mean(available)),
    }
    return value


def install_target(root, env, image, account, stack, pg_image):
    name = "gce-b6-upgrade-" + secrets.token_hex(5)
    ingress = root / (name + "-socket")
    ingress.mkdir()
    os.chown(ingress, 65532, account.pw_gid)
    ingress.chmod(0o2710)
    port = free_port()
    env_file = root / (name + ".env")
    values = dict(env, COMPOSE_PROJECT_NAME=name, APP_IMAGE=image, PG_IMAGE=pg_image,
                  PGDATA_VOLUME=name + "-db", FILES_VOLUME=name + "-files", TLS_PROXY_UID=account.pw_uid,
                  INGRESS_DIR=ingress, PUBLIC_BASE_URL=f"https://localhost:{port}", UPLOAD_ROLLOUT_ENABLED="false")
    env_file.write_text("".join(f"{key}={value}\n" for key, value in values.items()))
    for key in ("PGDATA_VOLUME", "FILES_VOLUME"):
        subprocess.run(["docker", "volume", "create", values[key]], check=True, stdout=subprocess.DEVNULL)
    deployment = backup.Deployment(env_file, "lightweight")
    config = (ROOT / "deploy/haproxy.lightweight.cfg").read_text()
    config = config.replace("bind :443 ssl crt /etc/haproxy/gocloudengine.pem",
                            f"bind 127.0.0.1:{port} ssl crt {root / 'certificates/tls.pem'}")
    config = config.replace("/var/lib/gocloudengine/ingress/backend.sock", str(ingress / "backend.sock"))
    cfg = root / (name + ".cfg")
    cfg.write_text(config)
    proxy_log = root / (name + ".log")
    with proxy_log.open("wb") as out:
        proc = subprocess.Popen(["haproxy", "-db", "-f", str(cfg)], stdin=subprocess.DEVNULL,
                                stdout=out, stderr=subprocess.STDOUT)
    stack.callback(stop, deployment)
    stack.callback(stop_proxy, proc)
    return deployment, env_file, Client(values["PUBLIC_BASE_URL"], root / "cert.pem"), ingress, proxy_log


def stop_proxy(proc):
    if proc.poll() is None:
        proc.terminate()
    proc.wait(timeout=15)


def stop(deployment):
    deployment.compose("stop", *deployment.stop_services, "db")


def deploy_app(target):
    target.compose("up", "-d", "--wait", "--no-deps", "--no-build", "--pull", "never", "app")


def assert_runtime(target):
    shell = ('export PGPASSWORD="$(cat /run/secrets/runtime_password)"; '
             'exec psql -X -v ON_ERROR_STOP=1 -h db -U gce_runtime -d gocloudengine -c "$1"')

    def check(sql):
        return target.compose("run", "--rm", "--no-deps", "-T", "--entrypoint", "sh", "db-bootstrap",
                              "-ec", shell, "sh", sql, capture=True)

    check("SELECT count(*) FROM files; SELECT count(*) FROM upload_operations")
    for sql in ("CREATE TEMP TABLE blocked(id int)", "SET ROLE gce_migration",
                "DELETE FROM upload_operations", "UPDATE schema_migrations SET dirty=true"):
        try:
            check(sql)
        except subprocess.CalledProcessError:
            continue
        raise AssertionError("runtime database grants are too broad")


def run(args, root, stack):
    summary = {}
    account = pwd.getpwnam("haproxy")
    if account.pw_uid in (0, 65532):
        raise ValueError("the VM needs a separate non-root HAProxy user")
    # Only the dedicated socket's parent must be searchable by the worker.
    root.chmod(0o711)
    subprocess.run(["python3", str(ROOT / "scripts/prod-secrets.py"), str(root / "secrets")], check=True)
    subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                    "-subj", "/CN=localhost", "-addext", "subjectAltName=DNS:localhost",
                    "-keyout", str(root / "key.pem"), "-out", str(root / "cert.pem")],
                   check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    certificates = root / "certificates"
    certificates.mkdir(mode=0o700)
    pem = certificates / "tls.pem"
    pem.write_bytes((root / "cert.pem").read_bytes() + (root / "key.pem").read_bytes())
    pem.chmod(0o444)  # Host HAProxy starts as root. The temporary source container also reads this mount.
    env = dict(PROD_SECRETS_DIR=root / "secrets", PUBLIC_BASE_URL="https://localhost",
               UPLOAD_ROLLOUT_ENABLED="true", UPLOAD_JOURNAL_MAX_BYTES="536870912",
               UPLOAD_CHUNK_BYTES=str(MIB), MAX_UPLOAD_BYTES=str(2 << 30),
               UPLOAD_STAGING_MAX_BYTES=str(8 << 30), DEFAULT_QUOTA_BYTES=str(5 << 30))
    name = "gce-b6-upgrade-" + secrets.token_hex(5)
    source_env = root / ".env.source"
    subnet = f"10.237.{secrets.randbelow(254) + 1}"
    values = dict(env, COMPOSE_PROJECT_NAME=name, VERSION=args.source_tag, TLS_PEM_FILE=pem,
                  HTTPS_BIND="127.0.0.1", HTTPS_PORT="0", INGRESS_SUBNET=subnet + ".0/24",
                  INGRESS_DYNAMIC_RANGE=subnet + ".128/25", PROXY_IP=subnet + ".2",
                  PGDATA_VOLUME=name + "-db", FILES_VOLUME=name + "-files")
    for key in ("PGDATA_VOLUME", "FILES_VOLUME"):
        subprocess.run(["docker", "volume", "create", values[key]], check=True, stdout=subprocess.DEVNULL)
    source_env.write_text("".join(f"{key}={value}\n" for key, value in values.items()))
    source = backup.Deployment(source_env)
    # The historical production profile expects a larger host. Keep its
    # topology and only fit the fixture's CPU quotas to this guest.
    override = root / "source-cpu.yml"
    override.write_text("services:\n  db: {cpus: 0.75}\n  migrate: {cpus: 1.0}\n  app: {cpus: 1.0}\n")
    source.command += ["-f", str(override)]
    stack.callback(stop, source)
    source.compose("up", "-d", "--wait", "--no-build", "--pull", "never", "app", "proxy")
    assert source.sql("SELECT version::text||':'||dirty::text FROM schema_migrations").strip() == f"{args.schema}:false".encode()
    port = source.compose("port", "proxy", "8443", capture=True).decode().strip().rsplit(":", 1)[1]
    client = Client(f"https://localhost:{port}", root / "cert.pem")
    wait_ready(client)
    user = {"email": "upgrade@example.invalid", "password": secrets.token_hex(24)}
    with tempfile.TemporaryFile() as password:
        password.write(user["password"].encode() + b"\n")
        password.seek(0)
        source.compose("run", "--rm", "--no-deps", "-T", "app", "user", "create",
                       "--email", user["email"], "--quota-bytes", str(3 << 30), "--password-stdin", source=password)
    access = client.login(user)["access_token"]
    folder = client.json("folder_create", "/folders", method="POST", token=access,
                         value={"name": "Before upgrade"}, status=201)
    if args.catalog_rows:
        owner = uuid.UUID(client.json("me", "/me", token=access)["id"])
        seed_catalog(source.command, source.sql, owner, uuid.UUID(folder["id"]), args.catalog_rows)
    size = 1 << 30 if args.large else 32768
    saved = client.upload(access, "keep.bin", size)
    if args.large:
        check_transfer(saved)
    file_path = f"/files/{saved['id']}"
    client.json("file_move", file_path, method="PATCH", token=access, value={"folder_id": folder["id"]})
    trash = client.upload(access, "restore.bin", 4096)
    client.json("file_trash", f"/files/{trash['id']}", method="DELETE", token=access, status=204)
    share = client.json("share", file_path + "/shares", method="POST", token=access, value={}, status=201)
    session = None
    if args.schema == 15:
        resumable = ResumableClient(f"https://localhost:{port}", root / "cert.pem")
        session = resumable.begin(access, "open-before-upgrade.bin", MIB + 9)
        path = "/upload-sessions/" + session["id"]
        session = resumable.put_part(access, path, 0, MIB)
    user["otp"] = client.json("otp_setup", "/auth/otp/setup", method="POST", token=access,
                              value={"password": user["password"]})["otp_secret"]
    client.json("otp_confirm", "/auth/otp/confirm", method="POST", token=access, value={"code": aware_otp(user["otp"])})
    credentials_query = "SELECT id,email,password_hash,otp_secret,quota_bytes FROM users ORDER BY id"
    credentials = source.sql(credentials_query)
    archive = root / "before"
    timed(summary, "source_backup_s", backup.backup, source, archive)
    source.compose("stop", "db")

    target, target_env, restored, ingress, proxy_log = install_target(root, env, args.target_image, account, stack, args.pg_image)
    timed(summary, "target_restore_s", backup.restore, target, archive)
    assert target.sql(credentials_query) == credentials
    timed(summary, "migration_s", target.compose, "run", "--rm", "--no-deps", "-T", "migrate")
    target.compose("run", "--rm", "--no-deps", "-T", "db-grants")
    assert target.sql("SELECT version::text||':'||dirty::text FROM schema_migrations").strip() == f"{args.target_schema}:false".encode()
    assert target.sql(credentials_query) == credentials
    expected = list(backup.rows(archive / "journal.csv"))
    actual = list(csv.DictReader(io.StringIO(target.sql(backup.JOURNAL_SQL).decode())))
    assert len(actual) == len(expected)
    assert all({field: after[field] for field in before} == before for before, after in zip(expected, actual))
    summary["db_cgroup_after_migration"] = db_memory(target)
    deploy_app(target)
    wait_ready(restored)
    assert_runtime(target)
    wait_metrics(target, restored, ingress)

    await_next_totp_step()
    restored.login(dict(user, otp=""), status=401)
    access = restored.login(user)["access_token"]
    marker = secrets.token_hex(16)
    restored.call("header_scrub", "/files", token=access,
                  headers={"X-Request-ID": marker, "Forwarded": "for=192.0.2.1",
                           "X-Forwarded-Host": marker, "X-Forwarded-Proto": "http"})
    me = restored.json("quota", "/me", token=access)
    assert me["quota_bytes"] == 3 << 30 and me["used_bytes"] == size + 4096
    assert restored.json("folder", f"/folders/{folder['id']}", token=access)["name"] == folder["name"]
    assert restored.json("file", file_path, token=access)["folder_id"] == folder["id"]
    _, body = restored.call("private_sha256", API + file_path + "/content", token=access, download=True)
    assert body == (size, saved["sha256"])
    _, body = restored.call("share_sha256", urlsplit(share["url"]).path, download=True)
    assert body == (size, saved["sha256"])
    listed = restored.json("trash_list", "/trash", token=access)
    assert any(item["id"] == trash["id"] and item["restorable"] for item in listed["items"])
    restored.json("trash_restore", f"/trash/file/{trash['id']}/restore", method="POST", token=access,
                  value={}, status=204)
    _, body = restored.call("restored_sha256", f"{API}/files/{trash['id']}/content", token=access, download=True)
    assert body == (4096, trash["sha256"])
    restored.upload(access, "gate-off.bin", 1024, status=503)
    logs = target.compose("logs", "--no-color", "app", "db", capture=True) + proxy_log.read_bytes()
    share_token = urlsplit(share["url"]).path.rsplit("/", 1)[-1]
    protected = [marker, access, user["password"], user["otp"], share_token]
    protected.extend(path.read_text().strip() for path in (root / "secrets").iterdir())
    assert all(value.encode() not in logs for value in protected)

    # Backup the lightweight deployment itself, with host TLS still running.
    lightweight_archive = root / "lightweight"
    timed(summary, "lightweight_backup_s", backup.backup, target, lightweight_archive)
    summary["db_cgroup_after_backup"] = db_memory(target)
    summary["driver_max_rss_kib"] = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
    assert restored.call("offline", "/readyz", status=(503,))[0] == 503
    target_env.write_text(target_env.read_text().replace("UPLOAD_ROLLOUT_ENABLED=false", "UPLOAD_ROLLOUT_ENABLED=true"))
    deploy_app(target)
    wait_ready(restored)
    if session:
        resumed = ResumableClient(f"https://localhost:{restored.port}", root / "cert.pem")
        path = "/upload-sessions/" + session["id"]
        state = resumed.json("upload_status", path, token=access)
        assert state["state"] == "pending" and state["confirmed_bytes"] == MIB
        assert state["prefix_sha256"] == session["prefix_sha256"]
        tail = b"continues"
        resumed.json("resume_tail", f"{path}/parts/{MIB}", method="PUT", token=access, body=tail)
        saved_session = resumed.finish(access, path)
        _, body = resumed.call("resumed_sha256", f"{API}/files/{saved_session['id']}/content", token=access, download=True)
        assert body == (MIB + len(tail), hashlib.sha256(BLOCK + tail).hexdigest())
    restored.upload(access, "gate-on.bin", 1024)

    if args.rollback:
        stop(target)
        source.compose("down")
        rollback_env = root / ".env.rollback"
        rollback_values = dict(values, COMPOSE_PROJECT_NAME=name + "-rollback",
                               PGDATA_VOLUME=name + "-rollback-db", FILES_VOLUME=name + "-rollback-files")
        for key in ("PGDATA_VOLUME", "FILES_VOLUME"):
            subprocess.run(["docker", "volume", "create", rollback_values[key]], check=True, stdout=subprocess.DEVNULL)
        rollback_env.write_text("".join(f"{key}={value}\n" for key, value in rollback_values.items()))
        rollback = backup.Deployment(rollback_env)
        rollback.command += ["-f", str(override)]
        stack.callback(stop, rollback)
        timed(summary, "rollback_s", backup.restore, rollback, archive)
        assert rollback.sql("SELECT version::text||':'||dirty::text FROM schema_migrations").strip() == f"{args.schema}:false".encode()
        assert rollback.sql(credentials_query) == credentials
        rollback.compose("up", "-d", "--wait", "--no-build", "--pull", "never", "app", "proxy")
        port = rollback.compose("port", "proxy", "8443", capture=True).decode().strip().rsplit(":", 1)[1]
        reverted = Client(f"https://localhost:{port}", root / "cert.pem")
        wait_ready(reverted)
        await_next_totp_step()
        rollback_access = reverted.login(user)["access_token"]
        _, body = reverted.call("rollback_sha256", API + file_path + "/content", token=rollback_access, download=True)
        assert body == (size, saved["sha256"])

    print(json.dumps(dict(result="PASS", original_schema=args.schema, target_schema=args.target_schema,
                          resumed_open_session=bool(session), rollback=args.rollback, pg_image=args.pg_image,
                          file_bytes=size, catalog_rows=args.catalog_rows, **summary)), flush=True)


def db_memory(target):
    container = target.compose("ps", "-q", "db", capture=True).strip().decode()
    pid = subprocess.check_output(["docker", "inspect", "--format", "{{.State.Pid}}", container], text=True).strip()
    path = (Path(f"/proc/{pid}/cgroup").read_text().split("0::", 1)[1]).strip().lstrip("/")
    path = Path("/sys/fs/cgroup") / path
    return {"peak_bytes": int((path / "memory.peak").read_text()),
            "events": dict((key, int(value)) for key, value in
                           (line.split() for line in (path / "memory.events").read_text().splitlines()))}


def wait_metrics(target, client, ingress):
    target.compose("exec", "-T", "app", "/app", "healthcheck", "--ready")
    stats = target.compose("exec", "-T", "app", "/app", "diagnostics", capture=True)
    assert b"gce_go_memory_limit_bytes" in stats and b"gce_db_connections_max 6\n" in stats
    for path in ("/metrics", "/%6detrics", "/debug/pprof/"):
        client.call("forbidden_endpoint", path, status=404)
    probe = ["curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}", "--unix-socket", str(ingress / "backend.sock"),
             "-H", "X-Forwarded-Proto: https", "-H", "X-Forwarded-For: 192.0.2.1"]
    assert subprocess.check_output(probe + ["http://localhost/files"]) == b"403"
    assert subprocess.check_output(["runuser", "-u", "haproxy", "--", *probe, "http://localhost/metrics"]) == b"404"
    for service, user in (("app", "65532:65532"), ("db", "70:70")):
        container = target.compose("ps", "-q", service, capture=True).strip().decode()
        net = subprocess.check_output(["docker", "inspect", "--format", "{{json .HostConfig.PortBindings}}", container])
        assert not json.loads(net)
        assert subprocess.check_output(["docker", "inspect", "--format", "{{.Config.User}}", container]).strip().decode() == user
    for i in range(6):
        code, _ = client.call("xff", API + "/auth/login", method="POST", value={},
                              status=(400, 429), headers={"X-Forwarded-For": f"192.0.2.{i+1}"})
    assert code == 429
    # Two tokens are needed for the two restored credentials checks.
    time.sleep(25)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source-tag", required=True, help="already built gocloudengine image tag")
    parser.add_argument("--schema", required=True, type=int, choices=(12, 13, 14, 15))
    parser.add_argument("--target-schema", type=int, choices=(13, 15, 16), default=16)
    parser.add_argument("--rollback", action="store_true", help="restore the original copy with the old image into new volumes")
    parser.add_argument("--target-image", required=True)
    parser.add_argument("--pg-image", default=json.loads((ROOT / "scripts/ci/images.lock.json").read_text())["postgres16"])
    parser.add_argument("--large", action="store_true", help="transfer and restore one GiB fixture")
    parser.add_argument("--catalog-rows", choices=(0, 30000), type=int, default=0)
    parser.add_argument("--scratch", type=Path, default=Path("/var/tmp"), help="disk-backed scratch directory")
    args = parser.parse_args()
    if os.geteuid() != 0:
        parser.error("run inside an isolated test VM as root to provision socket ownership")
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="gce-b6-upgrade-", dir=args.scratch) as directory, ExitStack() as stack:
        run(args, Path(directory), stack)


if __name__ == "__main__":
    main()
