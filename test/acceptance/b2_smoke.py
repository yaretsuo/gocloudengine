#!/usr/bin/env python3
"""Destructive only to fresh gce-b2-test-* projects/volumes; needs Docker + openssl.

Build the current code first: docker build -t gocloudengine:b2-test .
Run: python3 test/acceptance/b2_smoke.py --version b2-test
"""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import ssl
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import uuid

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("backup", ROOT / "scripts/backup.py")
backup = importlib.util.module_from_spec(spec)
spec.loader.exec_module(backup)


def request(url, path, *, data=None, token="", headers=None, method=None):
    headers = dict(headers or {})
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request(url + path, data=data, headers=headers, method=method)
    try:
        # The certificate is generated for this isolated fixture only.
        response = urllib.request.urlopen(req, context=ssl._create_unverified_context(), timeout=10)
    except urllib.error.HTTPError as error:
        response = error
    with response:
        return response.status, response.read()


def login(url):
    status, body = request(url, "/api/v1/auth/login",
                           data=b'{"email":"b2@example.com","password":"fixture-password-only"}',
                           headers={"Content-Type": "application/json"})
    assert status == 200, f"fixture login returned HTTP {status}"
    return json.loads(body)["access_token"]


def wait_status(url, path, want):
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        try:
            if request(url, path)[0] == want:
                return
        except (OSError, urllib.error.URLError):
            pass
        time.sleep(.25)
    raise AssertionError(f"{path} did not become {want}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, help="already built image tag")
    args = parser.parse_args()
    subprocess.run(["docker", "info"], stdout=subprocess.DEVNULL, check=True)
    deployments = []
    with tempfile.TemporaryDirectory(prefix="gce-b2-drill-") as temp:
        root = Path(temp)
        secrets = root / "secrets"
        subprocess.run(["python3", str(ROOT / "scripts/prod-secrets.py"), str(secrets)], check=True)
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                        "-subj", "/CN=localhost", "-keyout", str(root / "key.pem"), "-out", str(root / "cert.pem")],
                       check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        pem = root / "tls.pem"
        pem.write_bytes((root / "cert.pem").read_bytes() + (root / "key.pem").read_bytes())
        pem.chmod(0o444)

        def deployment():
            name = "gce-b2-test-" + uuid.uuid4().hex[:12]
            subnet = "10.238." + str(10 + len(deployments))
            env_file = root / (name + ".env")
            env_file.write_text("\n".join(f"{k}={v}" for k, v in dict(
                COMPOSE_PROJECT_NAME=name, VERSION=args.version, PROD_SECRETS_DIR=secrets,
                TLS_PEM_FILE=pem, PUBLIC_BASE_URL="https://localhost", HTTPS_BIND="127.0.0.1", HTTPS_PORT="0",
                INGRESS_SUBNET=subnet + ".0/24", INGRESS_DYNAMIC_RANGE=subnet + ".128/25", PROXY_IP=subnet + ".2",
                PGDATA_VOLUME=name + "-pg", FILES_VOLUME=name + "-files", UPLOAD_ROLLOUT_ENABLED="true",
                UPLOAD_JOURNAL_MAX_BYTES="1073741824", UPLOAD_CHUNK_BYTES="1048576").items()) + "\n")
            for suffix in ("-pg", "-files"):
                subprocess.run(["docker", "volume", "create", name + suffix], check=True, stdout=subprocess.DEVNULL)
            obj = backup.Deployment(env_file)
            assert obj.project == name and obj.project.startswith("gce-b2-test-")
            deployments.append((obj, name))
            return obj

        def start(obj):
            obj.compose("up", "-d", "--wait", "app", "proxy")
            address = obj.compose("port", "proxy", "8443", capture=True).decode().strip()
            url = "https://" + address
            wait_status(url, "/readyz", 200)
            return url

        try:
            source = deployment()
            url = start(source)
            config = json.loads(source.compose("config", "--format", "json", capture=True))
            assert not config["services"]["app"].get("ports")
            assert not config["services"]["db"].get("ports")
            assert request(url, "/metrics")[0] == 404
            assert request(url, "/%6detrics")[0] == 404

            # Real runtime credentials: checking SET ROLE from an admin session
            # alone would not test whether the login can assume migration roles.
            def runtime_sql(sql):
                return source.compose("run", "--rm", "--no-deps", "--entrypoint", "sh", "db-bootstrap", "-ec",
                    'export PGPASSWORD="$(cat /run/secrets/runtime_password)"; exec psql -X -v ON_ERROR_STOP=1 '
                    '-h db -U gce_runtime -d gocloudengine -c "$1"', "sh", sql, capture=True)

            runtime_sql("SELECT count(*) FROM files; SELECT count(*) FROM upload_operations")
            for sql in ("CREATE TABLE public.denied(id int)", "ALTER TABLE files ADD COLUMN denied int",
                        "CREATE TEMP TABLE denied(id int)", "SET ROLE gce_migration",
                        "DELETE FROM upload_operations", "UPDATE schema_migrations SET dirty=true"):
                try:
                    runtime_sql(sql)
                except subprocess.CalledProcessError:
                    pass
                else:
                    raise AssertionError("runtime role accepted forbidden operation: " + sql)

            with tempfile.TemporaryFile() as password:
                password.write(b"fixture-temporary-password\n")
                password.seek(0)
                source.compose("run", "--rm", "--no-deps", "-T", "app", "user", "create", "--email", "b2@example.com",
                               "--password-stdin", source=password)
            status, _ = request(url, "/api/v1/auth/password/complete",
                                data=b'{"email":"b2@example.com","temporary_password":"fixture-temporary-password","new_password":"fixture-password-only"}',
                                headers={"Content-Type": "application/json"})
            assert status == 200, "fixture password change failed"
            token = login(url)
            payload = b"B2 paired restore drill\x00\xff"
            multipart = b'--b2\r\nContent-Disposition: form-data; name="file"; filename="drill.bin"\r\nContent-Type: application/octet-stream\r\n\r\n' + payload + b'\r\n--b2--\r\n'
            status, body = request(url, "/api/v1/files", data=multipart, token=token,
                                   headers={"Content-Type": "multipart/form-data; boundary=b2"})
            assert status == 201, body
            file = json.loads(body)
            assert file["sha256"] == hashlib.sha256(payload).hexdigest()
            part = b"r" * (1 << 20)
            tail = b"after restore"
            intent = {"request_id": str(uuid.uuid4()), "name": "drill-resume.bin", "size": len(part) + len(tail)}
            status, body = request(url, "/api/v1/upload-sessions", data=json.dumps(intent).encode(),
                                   token=token, headers={"Content-Type": "application/json"})
            assert status == 201, body
            session = "/api/v1/upload-sessions/" + json.loads(body)["id"]
            status, body = request(url, session + "/parts/0", data=part, token=token, method="PUT")
            assert status == 200 and json.loads(body)["confirmed_bytes"] == len(part)
            # One login already consumed a token; a changing spoofed XFF must
            # not provide a fresh bucket. At least the sixth request is blocked.
            for i in range(6):
                status, _ = request(url, "/api/v1/auth/login", data=b"{}",
                                    headers={"Content-Type": "application/json", "X-Forwarded-For": f"192.0.2.{i+1}"})
            assert status == 429
            archive = root / "backup"
            backup.backup(source, archive)
            target = deployment()
            backup.restore(target, archive)
            target_url = start(target)
            # Restore invalidates login sessions but preserves the user's pending upload.
            content = "/api/v1/files/" + file["id"] + "/content"
            status, _ = request(target_url, content, token=token)
            assert status == 401, f"expected HTTP 401 for pre-restore session, got {status}"
            token = login(target_url)
            status, body = request(target_url, content, token=token)
            assert status == 200, f"restored download returned HTTP {status}"
            assert body == payload
            assert hashlib.sha256(body).hexdigest() == file["sha256"]
            status, body = request(target_url, session, token=token)
            assert status == 200 and json.loads(body)["confirmed_bytes"] == len(part)
            status, body = request(target_url, session + "/parts/" + str(len(part)), data=tail, token=token, method="PUT")
            assert status == 200 and json.loads(body)["state"] == "ready"
            status, _ = request(target_url, session + "/finalize", token=token, method="POST")
            assert status == 202
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                status, body = request(target_url, session, token=token)
                state = json.loads(body)
                if status == 200 and state["state"] == "committed":
                    break
                time.sleep(.05)
            else:
                raise AssertionError("restored session failed to finalize")
            status, body = request(target_url, "/api/v1/files/" + state["file_id"] + "/content", token=token)
            assert status == 200 and hashlib.sha256(body).digest() == hashlib.sha256(part + tail).digest()
            target.compose("stop", "db")
            target.compose("exec", "-T", "app", "/app", "healthcheck")
            try:
                target.compose("exec", "-T", "app", "/app", "healthcheck", "--ready")
            except subprocess.CalledProcessError:
                pass
            else:
                raise AssertionError("database outage retained readiness")
            wait_status(target_url, "/api/v1/me", 503)
            print("PASS: TLS-only ingress, XFF rate-limit identity, runtime grants, readiness, paired restore, resumed upload and download SHA-256")
        finally:
            for obj, name in reversed(deployments):
                obj.compose("down", "--volumes", "--remove-orphans")
                # These names were freshly generated above; never delete an
                # operator-supplied or pre-existing production volume.
                for suffix in ("-pg", "-files"):
                    subprocess.run(["docker", "volume", "rm", name + suffix], check=True, stdout=subprocess.DEVNULL)


if __name__ == "__main__":
    main()
