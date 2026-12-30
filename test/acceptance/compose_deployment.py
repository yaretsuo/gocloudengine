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
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


class Stack:
    def __init__(self, compose, source, directory, offline=False):
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            port = listener.getsockname()[1]
        self.url = f"http://127.0.0.1:{port}"
        self.env = {**os.environ, "GCE_PORT": str(port), "GCE_PUBLIC_URL": self.url,
                    "GCE_TRUST_PROXY": "false", "GCE_TRUSTED_PROXY_CIDRS": ""}
        self.project = "gce-deploy-test-" + secrets.token_hex(6)
        self.command = [*compose, "--env-file", "/dev/null", "-f", source,
                        "-p", self.project]
        self.remote = source.startswith("oci://")
        self.offline = offline
        self.directory = directory
        self.opener = urllib.request.build_opener(NoRedirect())

    def compose(self, *args, check=True, **kwargs):
        if self.offline and args[0] == "up":
            args = ("up", "--pull", "never", "--no-build", *args[1:])
        if self.offline and args[0] == "run":
            args = ("run", "--pull", "never", *args[1:])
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

    def restart_all(self):
        self.compose("restart")
        # Compose may return while one-shot commands are still executing.
        jobs = {"secrets-init", "db-bootstrap", "migrate", "db-grants"}
        deadline = time.monotonic() + 45
        while time.monotonic() < deadline:
            output = self.compose("ps", "-a", "--format", "{{.Service}} {{.State}} {{.ExitCode}}",
                                  stdout=subprocess.PIPE, text=True).stdout
            outcomes = {service: (state, code) for service, state, code in
                        map(str.split, output.splitlines()) if service in jobs}
            if outcomes.keys() == jobs and all(state == "exited" for state, _ in outcomes.values()):
                assert all(code == "0" for _, code in outcomes.values()), outcomes
                return
            time.sleep(.5)
        raise AssertionError(f"one-shot services did not finish after restart: {outcomes}")

    def request(self, path, *, headers=None, data=None, token=None, method=None):
        headers = dict(headers or {})
        if token:
            headers["Authorization"] = "Bearer " + token
        request = urllib.request.Request(self.url + path, headers=headers, data=data, method=method)
        try:
            response = self.opener.open(request, timeout=15)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            return response.status, response.read()

    def wizard(self, token, email, password, quota="2"):
        data = urllib.parse.urlencode(dict(token=token, email=email, password=password, confirm_password=password, quota_gib=quota))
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
        self.compose("--profile", "ops", "down", "--volumes", "--remove-orphans")

    def setup_token(self, expected=0):
        result = self.compose("exec", "-T", "app", "/app", "setup-token", check=False,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        assert result.returncode == expected, f"setup-token exit {result.returncode}"
        if expected:
            assert not result.stdout and not re.search(rb"[0-9a-f]{64}", result.stderr)
            if expected == 2:
                assert b"GoCloudEngine is already initialized." in result.stderr
            return None
        origin = self.env.get("GCE_PUBLIC_URL") or self.url
        assert re.findall(rb"(?m)^Setup URL: (.+)$", result.stdout) == [origin.rstrip("/").encode() + b"/setup"]
        match = re.search(rb"(?m)^Setup token: ([0-9a-f]{64})$", result.stdout)
        assert match and b"The token becomes invalid after successful setup." in result.stdout
        return match[1].decode()


def start_upload(stack, access, chunk, tail):
    status, body = stack.request("/api/v1/upload-sessions", token=access,
                                 data=json.dumps(dict(request_id=str(uuid.uuid4()),
                                                      name="resume-after-restore.bin",
                                                      size=len(chunk) + len(tail))).encode(),
                                 headers={"Content-Type": "application/json"})
    assert status == 201
    upload = json.loads(body)
    assert upload["chunk_bytes"] == len(chunk)
    path = "/api/v1/upload-sessions/" + upload["id"]
    status, body = stack.request(path + "/parts/0", token=access, data=chunk, method="PUT")
    assert status == 200
    confirmed = json.loads(body)
    assert confirmed["confirmed_bytes"] == len(chunk)
    return path, confirmed["prefix_sha256"]


def resume_upload(stack, access, path, prefix, chunk, tail):
    status, body = stack.request(path, token=access)
    assert status == 200
    saved = json.loads(body)
    assert (saved["confirmed_bytes"], saved["prefix_sha256"]) == (len(chunk), prefix)
    status, body = stack.request(f"{path}/parts/{len(chunk)}", token=access, data=tail, method="PUT")
    assert status == 200 and json.loads(body)["confirmed_bytes"] == len(chunk) + len(tail)
    assert stack.request(path + "/finalize", token=access, method="POST")[0] in (200, 202)
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        status, body = stack.request(path, token=access)
        assert status == 200
        state = json.loads(body)
        assert not state.get("finalize_error") and state["state"] not in ("aborted", "expired")
        if state["state"] == "committed":
            break
        time.sleep(.25)
    else:
        raise AssertionError("restored upload did not finalize")
    status, body = stack.request(f"/api/v1/files/{state['file_id']}/content", token=access)
    expected = hashlib.sha256(chunk)
    expected.update(tail)
    assert status == 200 and len(body) == len(chunk) + len(tail)
    assert hashlib.sha256(body).digest() == expected.digest()


def seed_deletion_account(stack, email, owner_email):
    # Synthetic test identity, using the existing fixture password hash.
    return stack.sql(f"INSERT INTO users(email,password_hash,quota_bytes) "
                     f"SELECT '{email}',password_hash,quota_bytes FROM users WHERE email='{owner_email}' RETURNING id").decode()


def admit_deletion_fixture(stack, owner, delay="0 seconds"):
    # Establish a committed deletion fixture while controlling worker timing.
    # The administrative HTTP admission and reauthentication are tested separately.
    stack.sql(f"""BEGIN;
        UPDATE users SET deletion_started_at=clock_timestamp(),deletion_next_at=clock_timestamp()+interval '{delay}',
            blocked_at=clock_timestamp(),role='user',password_hash='!deleted',password_change_required=false,
            otp_secret=NULL,otp_secret_pending=NULL,otp_pending_until=NULL,otp_last_step=NULL,
            security_version=security_version+1 WHERE id='{owner}';
        DELETE FROM admin_confirmations WHERE admin_id='{owner}';
        INSERT INTO admin_audit(id,source,target_id,action) VALUES(gen_random_uuid(),'web','{owner}','delete_user');
        COMMIT;""")


def wait_deleted(stack, owner):
    deadline = time.monotonic() + 60
    while time.monotonic() < deadline:
        if stack.sql(f"SELECT deleted_at IS NOT NULL AND email IS NULL FROM users WHERE id='{owner}'") == b"t":
            return
        time.sleep(.5)
    raise AssertionError("account cleanup did not complete")


def drill(source, restored, archive):
    source.compose("up", "-d", input=b"y\ny\ny\n")
    source.start()
    assert source.request("/readyz")[0] == 200
    assert source.sql("SELECT version, dirty FROM schema_migrations") == b"23|f"
    assert source.sql("SHOW server_version_num") == b"160016"
    assert source.sql("SELECT has_table_privilege('gce_runtime','users','DELETE,TRUNCATE')") == b"f"
    status, login = source.request("/login")
    assert status == 200 and b'href="/setup"' in login
    status, page = source.request("/setup")
    assert status == 200 and b"Create administrator" in page
    assert source.request("/setup", headers={"Host": "invalid.example"})[0] == 421
    token = source.setup_token()
    assert token.encode() not in page
    source.restart_all()
    source.start()
    assert source.setup_token() == token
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
    source.setup_token(2)
    assert source.sql("SELECT has_table_privilege('gce_runtime','gce_deploy.completed','INSERT,UPDATE,DELETE')") == b"f"
    logs = source.compose("logs", "--no-color", stdout=subprocess.PIPE).stdout
    assert token.encode() not in logs and password.encode() not in logs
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

    source.restart_all()
    source.start()
    assert source.request("/setup")[0] == 303
    assert source.request(download, token=access) == (200, payload)

    source.compose("stop", "app")
    source.compose("up", "-d", "--force-recreate", "--wait", "--wait-timeout", "60",
                   input=b"y\ny\ny\n")
    assert source.request("/readyz")[0] == 200
    assert source.request("/setup")[0] == 303
    assert source.request(download, token=access) == (200, payload)
    assert source.request(download, token=source.login(winner, password)) == (200, payload)
    assert source.sql("SELECT version, dirty FROM schema_migrations") == b"23|f"

    status, body = source.request("/api/v1/me/api-keys", token=access,
                                  headers={"Content-Type": "application/json"},
                                  data=json.dumps(dict(request_id=str(uuid.uuid4()), name="backup drill",
                                                       permissions=["read"], expires_in_days=7,
                                                       current_password=password)).encode())
    assert status == 201
    personal_key = json.loads(body)["key"]
    assert source.request(download, token=personal_key) == (200, payload)
    chunk, tail = b"x" * (32 << 20), b"restored upload"
    session, prefix = start_upload(source, access, chunk, tail)
    blocked = source.operations("run", "--rm", "--no-deps", "-T", "backup",
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    assert blocked.returncode != 0 and not blocked.stdout and b"storage is busy" in blocked.stderr
    completed = seed_deletion_account(source, "completed-deletion@example.invalid", winner)
    admit_deletion_fixture(source, completed)
    wait_deleted(source, completed)
    deleting_email = "deleting-fixture@example.invalid"
    deleting = seed_deletion_account(source, deleting_email, winner)
    deleting_access = source.login(deleting_email, password)
    status, deleted_body = source.request("/api/v1/files", token=deleting_access, data=multipart,
                                          headers={"Content-Type": "multipart/form-data; boundary=gce"})
    assert status == 201
    deleted_file = json.loads(deleted_body)["id"]
    deleting_session, _ = start_upload(source, deleting_access, chunk, tail)
    deleting_session = deleting_session.rsplit("/", 1)[1]
    source.compose("stop", "app")
    admit_deletion_fixture(source, deleting, "1 hour")
    source.start()
    assert source.sql(f"SELECT deleted_at IS NULL AND deletion_started_at IS NOT NULL FROM users WHERE id='{deleting}'") == b"t"
    assert source.request(f"/api/v1/files/{deleted_file}/content", token=deleting_access)[0] == 401
    source.compose("stop", "app")
    source.compose("up", "-d", "--force-recreate", "--wait", "--wait-timeout", "60", input=b"y\ny\ny\n")
    assert source.sql(f"SELECT deleted_at IS NULL AND deletion_started_at IS NOT NULL FROM users WHERE id='{deleting}'") == b"t"
    source.compose("stop", "app")
    # The restored worker must automatically resume an eligible deletion.
    source.sql(f"UPDATE users SET deletion_next_at=clock_timestamp() WHERE id='{deleting}'")
    with archive.open("xb") as output:
        source.operations("run", "--rm", "--no-deps", "-T", "backup", stdout=output)
    source.compose("stop", "db")
    restored.start("db")
    restored.operations("run", "--rm", "--no-deps", "-T", "db-bootstrap")
    bad = restored.operations("run", "--rm", "--no-deps", "-T", "restore",
                              input=b"invalid", stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    assert bad.returncode != 0
    with archive.open("rb") as input_file:
        restored.operations("run", "--rm", "--no-deps", "-T", "restore", stdin=input_file)
    restored.start()
    restored.setup_token(2)
    assert restored.request("/setup")[0] == 303
    assert restored.request(download, token=access)[0] == 401
    assert restored.request(download, token=personal_key)[0] == 401
    assert restored.sql("SELECT count(*) FROM personal_api_keys") == b"0"
    assert restored.sql("SELECT count(*) FROM admin_audit WHERE action='invalidate_restored_key'") == b"1"
    access = restored.login(winner, password)
    assert restored.request(download, token=access) == (200, payload)
    resume_upload(restored, access, session, prefix, chunk, tail)
    wait_deleted(restored, deleting)
    assert restored.sql(f"SELECT deleted_at IS NOT NULL AND email IS NULL FROM users WHERE id='{completed}'") == b"t"
    assert restored.sql(f"SELECT count(*) FROM files WHERE owner_id='{deleting}'") == b"0"
    assert restored.sql(f"SELECT state,account_cleanup_confirmed,disk_reserved_bytes IS NULL FROM upload_operations WHERE id='{deleting_session}'") == b"aborted|t|t"
    assert restored.sql(f"SELECT count(*) FROM upload_operations WHERE owner_id='{deleting}' AND state='committed'") == b"1"
    restored.compose("stop", "app")
    restored.operations("run", "--rm", "--no-deps", "-T", "backup", stdout=subprocess.DEVNULL)
    print("PASS: Deleting/Deleted backup and restore, persistent journal and resumed cleanup")
    print("PASS: PostgreSQL 16.16, schema 23, readiness, one-time setup, restart, recreate, backup/restore, resumed upload and SHA-256")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source", help="absolute Compose filename or an oci:// URI")
    parser.add_argument("--compose-bin", help="use a specific Compose binary")
    parser.add_argument("--offline", action="store_true", help="disable image pulls and builds for a local Compose file")
    args = parser.parse_args()
    if args.offline and args.source.startswith("oci://"):
        parser.error("--offline requires a local Compose file")
    source = args.source if args.source.startswith("oci://") else str(Path(args.source).resolve())
    compose = [args.compose_bin] if args.compose_bin else ["docker", "compose"]
    with tempfile.TemporaryDirectory(prefix="gce-deploy-test-") as directory:
        original = Stack(compose, source, directory, args.offline)
        restored = Stack(compose, source, directory, args.offline)
        try:
            drill(original, restored, Path(directory) / "backup.tar")
        finally:
            try:
                restored.close()
            finally:
                original.close()


if __name__ == "__main__":
    main()
