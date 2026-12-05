#!/usr/bin/env python3
"""Exercise the lightweight profile with TLS over an isolated Unix ingress."""
import argparse
from contextlib import ExitStack
import hashlib
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time
import uuid

from b2_smoke import backup, request, wait_status

ROOT = Path(__file__).resolve().parents[2]


def docker(*args, **kwargs):
    return subprocess.check_output(["docker", *args], timeout=120, **kwargs)


def run(image):
    pins = json.loads((ROOT / "scripts/ci/images.lock.json").read_text())
    project = "gce-beta7-light-" + secrets.token_hex(7)
    volumes = {"PGDATA_VOLUME": project + "-pg", "FILES_VOLUME": project + "-files"}
    with tempfile.TemporaryDirectory(prefix=project + "-") as folder, ExitStack() as cleanup:
        root = Path(folder)
        ingress = root / "ingress"
        ingress.mkdir()
        subprocess.run(["python3", str(ROOT / "scripts/prod-secrets.py"), str(root / "secrets")], check=True)
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                        "-subj", "/CN=localhost", "-addext", "subjectAltName=DNS:localhost",
                        "-keyout", str(root / "key.pem"), "-out", str(root / "cert.pem")],
                       check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        pem = root / "tls.pem"
        pem.write_bytes((root / "cert.pem").read_bytes() + (root / "key.pem").read_bytes())
        pem.chmod(0o400)

        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            port = listener.getsockname()[1]
        url = f"https://localhost:{port}"
        uid, gid = os.getuid(), os.getgid()
        docker("run", "--rm", "--network", "none", "--user", "0:0", "--entrypoint", "sh",
               "--mount", f"type=bind,src={ingress},dst=/target", pins["postgres16"],
               "-ec", f"chown 65532:{gid} /target && chmod 2710 /target")
        cleanup.callback(docker, "run", "--rm", "--network", "none", "--user", "0:0", "--entrypoint", "sh",
                         "--mount", f"type=bind,src={ingress},dst=/target", pins["postgres16"],
                         "-ec", f"chown -R {uid}:{gid} /target && chmod 0700 /target")
        cfg = (ROOT / "deploy/haproxy.lightweight.cfg").read_text()
        cfg = cfg.replace("    user haproxy\n    group haproxy\n", "")
        cfg = cfg.replace("bind :443 ssl crt /etc/haproxy/gocloudengine.pem", f"bind 127.0.0.1:{port} ssl crt /test/tls.pem")
        cfg = cfg.replace("/var/lib/gocloudengine/ingress/backend.sock", "/run/gce/backend.sock")
        (root / "haproxy.cfg").write_text(cfg)
        env = root / "fixture.env"
        values = dict(COMPOSE_PROJECT_NAME=project, APP_IMAGE=image, PROD_SECRETS_DIR=root / "secrets",
                      INGRESS_DIR=ingress, TLS_PROXY_UID=uid, PUBLIC_BASE_URL=url, UPLOAD_ROLLOUT_ENABLED="true",
                      UPLOAD_JOURNAL_MAX_BYTES=str(64 << 20), UPLOAD_CHUNK_BYTES=str(1 << 20), **volumes)
        env.write_text("".join(f"{key}={value}\n" for key, value in values.items()))
        target = backup.Deployment(env, "lightweight")
        config = json.loads(target.compose("config", "--format", "json", capture=True))
        assert target.project == project and config["services"]["app"]["image"] == image
        assert {v["name"] for v in config["volumes"].values()} == set(volumes.values())
        proxy = project + "-proxy"
        started_proxy = False
        for volume in volumes.values():
            docker("volume", "create", volume)
        try:
            target.compose("up", "-d", "--wait", "app")
            docker("run", "-d", "--name", proxy, "--network", "host", "--user", f"{uid}:{gid}",
                   "--mount", f"type=bind,src={root}/haproxy.cfg,dst=/test/haproxy.cfg,readonly",
                   "--mount", f"type=bind,src={pem},dst=/test/tls.pem,readonly",
                   "--mount", f"type=bind,src={ingress},dst=/run/gce",
                   pins["proxy"], "haproxy", "-db", "-f", "/test/haproxy.cfg")
            started_proxy = True
            wait_status(url, "/readyz", 200)
            protocol = subprocess.check_output(["curl", "--http2", "--fail", "--silent", "--cacert", str(root / "cert.pem"),
                                                "-o", "/dev/null", "-w", "%{http_version}", url + "/readyz"], timeout=10)
            assert protocol == b"2"
            assert request(url, "/metrics")[0] == 404

            email, password = "lightweight@example.invalid", secrets.token_hex(20)
            temporary = secrets.token_hex(20)
            with tempfile.TemporaryFile() as secret:
                secret.write(temporary.encode() + b"\n")
                secret.seek(0)
                target.compose("run", "--rm", "--no-deps", "-T", "app", "user", "create",
                               "--email", email, "--password-stdin", source=secret)
            headers = {"Content-Type": "application/json"}
            status, _ = request(url, "/api/v1/auth/password/complete", headers=headers,
                                data=json.dumps({"email": email, "temporary_password": temporary,
                                                 "new_password": password}).encode())
            assert status == 200, "fixture password change failed"
            status, body = request(url, "/api/v1/auth/login", headers=headers,
                                   data=json.dumps({"email": email, "password": password}).encode())
            assert status == 200
            token = json.loads(body)["access_token"]
            payload = b"l" * (1 << 20) + b"part two"
            intent = {"request_id": str(uuid.uuid4()), "name": "lightweight.bin", "size": len(payload)}
            status, body = request(url, "/api/v1/upload-sessions", headers=headers, token=token, data=json.dumps(intent).encode())
            assert status == 201
            session = "/api/v1/upload-sessions/" + json.loads(body)["id"]

            # Verify real browser-facing H2 framing on the first part, then
            # switch to HTTP/1.1 at exactly the confirmed byte boundary.
            part = root / "part.bin"
            part.write_bytes(payload[:1 << 20])
            config = f'header = "Authorization: Bearer {token}"\n'
            reply = subprocess.check_output(["curl", "--http2", "--fail", "--silent", "--cacert", str(root / "cert.pem"),
                                             "--config", "-", "-X", "PUT", "--data-binary", "@" + str(part),
                                             url + session + "/parts/0"], input=config.encode(), timeout=20)
            assert json.loads(reply)["confirmed_bytes"] == 1 << 20
            status, body = request(url, session + "/parts/1048576", token=token, data=payload[1 << 20:], method="PUT")
            assert status == 200 and json.loads(body)["state"] == "ready"
            assert request(url, session + "/finalize", token=token, method="POST")[0] == 202
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                status, body = request(url, session, token=token)
                state = json.loads(body)
                if status == 200 and state["state"] == "committed":
                    break
                time.sleep(.05)
            else:
                raise RuntimeError("lightweight verification did not complete")
            status, content = request(url, f"/api/v1/files/{state['file_id']}/content", token=token)
            assert status == 200 and hashlib.sha256(content).digest() == hashlib.sha256(payload).digest()
            print("PASS: lightweight Compose, Unix peer UID, HAProxy TLS, HTTP/2 and HTTP/1.1 upload and SHA-256", flush=True)
        finally:
            if started_proxy:
                docker("rm", "-f", proxy)
            target.compose("down", "--volumes", "--remove-orphans")
            for volume in volumes.values():
                docker("volume", "rm", volume)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True)
    run(parser.parse_args().image)
