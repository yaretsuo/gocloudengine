#!/usr/bin/env python3
"""Short deployment drill using a prepublished test Compose file or OCI reference.

Run against an isolated registry. The drill owns and removes its fresh projects
and volumes. It never uses the repository's dev Compose files or .env.
"""

import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import socket
import subprocess
import tempfile
import urllib.error
import urllib.parse
import urllib.request


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


class Stack:
    def __init__(self, compose, source, directory):
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            port = listener.getsockname()[1]
        self.url = f"http://127.0.0.1:{port}"
        self.env = {**os.environ, "GCE_PORT": str(port), "GCE_PUBLIC_URL": self.url,
                    "GCE_TRUST_PROXY": "false", "GCE_TRUSTED_PROXY_CIDRS": ""}
        self.command = [*compose, "--env-file", "/dev/null", "-f", source,
                        "-p", "gce-deploy-test-" + secrets.token_hex(6)]
        self.remote = source.startswith("oci://")
        self.directory = directory
        self.opener = urllib.request.build_opener(NoRedirect())

    def compose(self, *args, check=True, **kwargs):
        return subprocess.run([*self.command, *args], cwd=self.directory,
                              env=self.env, check=check, **kwargs)

    def operations(self, *args, check=True, **kwargs):
        if not self.remote:
            return self.compose(*args, check=check, **kwargs)
        # Compose 2.34 asks for confirmation on remote run. Resolve the
        # reviewed remote model locally before streaming command input/output.
        config = subprocess.check_output([*self.command, "--profile", "ops", "config", "--no-interpolate"],
                                         cwd=self.directory, env=self.env)
        with tempfile.NamedTemporaryFile(dir=self.directory, suffix=".yaml") as file:
            file.write(config)
            file.flush()
            local = [*self.command]
            local[local.index("-f") + 1] = file.name
            return subprocess.run([*local, *args], cwd=self.directory, env=self.env, check=check, **kwargs)

    def start(self, *services):
        # Only the test's own reviewed remote artifact is auto-confirmed here.
        self.compose("up", "-d", "--wait", "--wait-timeout", "60", *services,
                     input=b"y\ny\ny\n")

    def request(self, path, *, headers=None, data=None, token=None):
        headers = dict(headers or {})
        if token:
            headers["Authorization"] = "Bearer " + token
        request = urllib.request.Request(self.url + path, headers=headers, data=data)
        try:
            response = self.opener.open(request, timeout=15)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            return response.status, response.read()

    def wizard(self, token, email, password, quota="2"):
        data = urllib.parse.urlencode(dict(token=token, email=email, password=password, quota_gib=quota))
        return self.request("/setup", data=data.encode(),
                            headers={"Content-Type": "application/x-www-form-urlencoded"})[0]

    def login(self, email, password):
        status, body = self.request("/api/v1/auth/login",
                                    headers={"Content-Type": "application/json"},
                                    data=json.dumps(dict(email=email, password=password)).encode())
        assert status == 200
        return json.loads(body)["access_token"]

    def sql(self, query):
        return self.compose("exec", "-T", "db", "sh", "-ec",
                            'export PGPASSWORD="$(cat "$POSTGRES_PASSWORD_FILE")"; '
                            'exec psql -X -qAt -v ON_ERROR_STOP=1 -U postgres -d gocloudengine -c "$1"',
                            "sh", query, stdout=subprocess.PIPE).stdout.strip()

    def close(self):
        self.compose("down", "--volumes", "--remove-orphans")


def drill(source, restored, archive):
    source.start()
    assert source.sql("SELECT version, dirty FROM schema_migrations") == b"15|f"
    assert source.request("/login")[0] == 303
    status, page = source.request("/setup")
    assert status == 200 and b"Set up GoCloudEngine" in page
    assert source.request("/setup", headers={"Host": "invalid.example"})[0] == 421
    token_output = source.compose("run", "--rm", "--no-deps", "-T", "setup-token",
                                  input=b"y\ny\ny\n", stdout=subprocess.PIPE).stdout.decode()
    match = re.search(r"([a-f0-9]{64})\s*\Z", token_output)
    assert match, "setup-token did not print a token"
    token = match[1]
    assert token.encode() not in page
    email = "owner@example.invalid"
    password = secrets.token_hex(24)
    assert source.wizard("0" * 64, email, password) == 403
    assert source.wizard(token, email, "short") == 400
    assert source.sql("SELECT count(*) FROM users") == b"0"
    with ThreadPoolExecutor(max_workers=2) as requests:
        results = [requests.submit(source.wizard, token, candidate, password)
                   for candidate in (email, "second@example.invalid")]
        assert sorted(result.result() for result in results) == [303, 404]
    winner = source.sql("SELECT email FROM users").decode()
    assert winner in (email, "second@example.invalid")
    assert source.sql("SELECT quota_bytes FROM users") == b"2147483648"
    assert source.wizard(token, "replay@example.invalid", password) == 404
    assert source.sql("SELECT count(*) FROM gce_deploy.completed") == b"1"
    assert source.sql("SELECT has_table_privilege('gce_runtime','gce_deploy.completed','INSERT,UPDATE,DELETE')") == b"f"
    logs = source.compose("logs", "--no-color", stdout=subprocess.PIPE).stdout
    assert token.encode() not in logs and password.encode() not in logs
    denied = source.operations("run", "--rm", "--no-deps", "-T", "setup-token",
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    assert denied.returncode != 0 and token.encode() not in denied.stdout

    access = source.login(winner, password)
    payload = b"RC2 round trip\x00\xff"
    multipart = (b'--gce\r\nContent-Disposition: form-data; name="file"; filename="rc2.bin"\r\n'
                 b'Content-Type: application/octet-stream\r\n\r\n' + payload + b'\r\n--gce--\r\n')
    status, body = source.request("/api/v1/files", token=access, data=multipart,
                                  headers={"Content-Type": "multipart/form-data; boundary=gce"})
    assert status == 201
    file = json.loads(body)
    assert file["sha256"] == hashlib.sha256(payload).hexdigest()
    download = f"/api/v1/files/{file['id']}/content"

    source.compose("down")
    source.start()
    assert source.request("/setup")[0] == 404
    assert source.request(download, token=access) == (200, payload)

    blocked = source.operations("run", "--rm", "--no-deps", "-T", "backup",
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    assert blocked.returncode != 0 and not blocked.stdout and b"storage is busy" in blocked.stderr
    source.compose("stop", "app")
    with archive.open("xb") as output:
        source.operations("run", "--rm", "--no-deps", "-T", "backup", stdout=output)
    restored.start("db")
    restored.operations("run", "--rm", "--no-deps", "-T", "db-bootstrap")
    bad = restored.operations("run", "--rm", "--no-deps", "-T", "restore",
                              input=b"invalid", stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    assert bad.returncode != 0
    with archive.open("rb") as input_file:
        restored.operations("run", "--rm", "--no-deps", "-T", "restore", stdin=input_file)
    restored.start()
    assert restored.request("/setup")[0] == 404
    assert restored.request(download, token=access)[0] == 401
    assert restored.request(download, token=restored.login(winner, password)) == (200, payload)
    print("PASS: schema 15, one-time setup, race and replay, restart, upload/download, backup and restore")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source", help="absolute Compose filename or an oci:// URI")
    parser.add_argument("--compose-bin", help="use a specific Compose binary")
    args = parser.parse_args()
    source = args.source if args.source.startswith("oci://") else str(Path(args.source).resolve())
    compose = [args.compose_bin] if args.compose_bin else ["docker", "compose"]
    with tempfile.TemporaryDirectory(prefix="gce-deploy-test-") as directory:
        original = Stack(compose, source, directory)
        restored = Stack(compose, source, directory)
        try:
            drill(original, restored, Path(directory) / "backup.tar")
        finally:
            try:
                restored.close()
            finally:
                original.close()


if __name__ == "__main__":
    main()
