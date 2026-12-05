#!/usr/bin/env python3
"""Isolated A02 rollout rehearsal. Never uses the developer's .env or volumes."""
import argparse
import json
import os
import pathlib
import secrets
import subprocess
import tempfile
import time
import urllib.error
import urllib.request


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--image", default="gocloudengine:a02-stage7-test")
    args = parser.parse_args()
    repo = pathlib.Path(__file__).resolve().parents[2]
    project = "gce-a02-test-" + secrets.token_hex(6)
    with tempfile.TemporaryDirectory(prefix="gce-a02-compose-") as directory:
        root = pathlib.Path(directory)
        env = root / "test.env"
        override = root / "override.yml"
        jwt_secret, password = secrets.token_hex(32), secrets.token_hex(16)
        values = {
            "JWT_SECRET": jwt_secret,
            "POSTGRES_USER": "a02_test", "POSTGRES_PASSWORD": secrets.token_hex(16),
            "POSTGRES_DB": "a02_test", "MAX_UPLOAD_BYTES": "1048576",
            "UPLOAD_JOURNAL_MAX_BYTES": "1073741824",
            "UPLOAD_METRICS_INTERVAL": "100ms", "UPLOAD_RECONCILE_INTERVAL": "100ms",
            "LOG_FORMAT": "json", "UPLOAD_ROLLOUT_ENABLED": "false",
        }

        def write_env():
            env.write_text("".join(f"{k}={v}\n" for k, v in values.items()))
            env.chmod(0o600)

        write_env()
        # JSON strings are valid YAML scalars. !override prevents inherited
        # .env files/host ports; all volumes are scoped by the unique project.
        override.write_text(f"""services:
  db:
    ports: !override []
  migrate:
    image: {json.dumps(args.image)}
    env_file: !override [{json.dumps(str(env))}]
  app:
    image: {json.dumps(args.image)}
    env_file: !override [{json.dumps(str(env))}]
    ports: !override ["127.0.0.1::8080"]
""")
        base = ["docker", "compose", "--project-name", project, "--env-file", str(env),
                "-f", str(repo / "docker-compose.yml"), "-f", str(override)]
        command_env = os.environ.copy()
        for key in set(values) | {"VERSION", "APP_STOP_GRACE_PERIOD", "DATABASE_URL"}:
            command_env.pop(key, None)
        endpoint = command_env.get("DOCKER_HOST", "unix:///var/run/docker.sock")
        if not endpoint.startswith(("unix://", "npipe://")) or command_env.get("DOCKER_CONTEXT", "default") != "default":
            raise RuntimeError("this rehearsal requires a local default Docker endpoint")

        def command(arguments, data=None, expected=0):
            result = subprocess.run(base + arguments, input=data, capture_output=True,
                                    text=True, timeout=120, check=False, env=command_env)
            if result.returncode != expected:
                raise RuntimeError("compose phase failed: " + arguments[0])
            return result.stdout

        def request(base_url, path, method="GET", token=None, data=None, content_type=None):
            headers = {}
            if token:
                headers["Authorization"] = "Bearer " + token
            if content_type:
                headers["Content-Type"] = content_type
            req = urllib.request.Request(base_url + path, data=data, headers=headers, method=method)
            try:
                response = urllib.request.urlopen(req, timeout=3)
            except urllib.error.HTTPError as error:
                response = error
            with response:
                return response.code, dict(response.headers), response.read()

        def address():
            host = command(["port", "app", "8080"]).strip()
            return "http://" + host

        def ready(url):
            deadline = time.monotonic() + 30
            while time.monotonic() < deadline:
                try:
                    if request(url, "/readyz")[0] == 200:
                        return
                except (OSError, urllib.error.URLError):
                    pass
                time.sleep(0.1)
            raise RuntimeError("test application readiness failed")

        try:
            command(["config", "--quiet"])
            command(["up", "-d", "--no-build", "--pull", "never"])
            url = address()
            ready(url)
            command(["exec", "-T", "app", "/app", "healthcheck"])
            email = "acceptance-" + secrets.token_hex(6) + "@example.invalid"
            temporary = secrets.token_hex(20)
            command(["exec", "-T", "app", "/app", "user", "create", "--email", email,
                     "--password-stdin"], temporary + "\n")
            status, _, _ = request(url, "/api/v1/auth/password/complete", "POST",
                                    data=json.dumps({"email": email, "temporary_password": temporary,
                                                     "new_password": password}).encode(),
                                    content_type="application/json")
            assert status == 200, "test password change failed"
            status, _, body = request(url, "/api/v1/auth/login", "POST",
                                      data=json.dumps({"email": email, "password": password}).encode(),
                                      content_type="application/json")
            assert status == 200, "test login failed"
            token = json.loads(body)["access_token"]
            payload = ("a02-body-" + secrets.token_hex(24)).encode()
            body = (b'--acceptance\r\nContent-Disposition: form-data; name="file"; filename="test.txt"\r\n\r\n'
                    + payload + b'\r\n--acceptance--\r\n')
            status, _, _ = request(url, "/api/v1/files", "POST", token, body,
                                    "multipart/form-data; boundary=acceptance")
            assert status == 503, "gate must fail closed"
            values["UPLOAD_ROLLOUT_ENABLED"] = "true"
            write_env()
            command(["up", "-d", "--no-deps", "--no-build", "--force-recreate", "app"])
            url = address()
            ready(url)
            status, headers, result = request(url, "/api/v1/files", "POST", token, body,
                                               "multipart/form-data; boundary=acceptance")
            assert status == 201, "activated upload failed"
            file = json.loads(result)
            location = headers.get("Location")
            assert location == "/api/v1/files/" + file["id"], "Location changed"
            assert request(url, location + "/content", token=token)[2] == payload
            status, _, result = request(url, location + "/shares", "POST", token)
            assert status == 201
            share = json.loads(result)["token"]
            assert request(url, "/s/" + share)[2] == payload
            time.sleep(0.3)
            command(["stop", "app"])
            logs = command(["logs", "--no-color", "app"])
            assert "server and maintenance stopped" in logs, "graceful join missing"
            assert '"msg":"upload metrics"' in logs, "production telemetry missing"
            for secret in (jwt_secret, password, token, share, payload.decode()):
                assert secret not in logs, "sensitive data reached logs"
            # Rollback by disabling admission/worker, retaining schema and blobs.
            values["UPLOAD_ROLLOUT_ENABLED"] = "false"
            write_env()
            command(["up", "-d", "--no-deps", "--no-build", "app"])
            url = address()
            ready(url)
            assert request(url, location + "/content", token=token)[2] == payload
            assert request(url, "/s/" + share)[2] == payload
            assert request(url, "/api/v1/files", "POST", token, body,
                           "multipart/form-data; boundary=acceptance")[0] == 503
            command(["exec", "-T", "app", "/app", "migrate", "down"], expected=1)
            assert request(url, location + "/content", token=token)[2] == payload
            command(["stop", "app"])
            print("PASS: isolated Compose gate, migration, nonroot storage, upload/download/share, telemetry, shutdown, rollback guard", flush=True)
        finally:
            command(["down", "--volumes", "--remove-orphans"])


if __name__ == "__main__":
    main()
