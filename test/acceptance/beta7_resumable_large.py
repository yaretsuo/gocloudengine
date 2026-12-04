#!/usr/bin/env python3
"""Stream synthetic files through an isolated app and temporary PostgreSQL 17."""
import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import random
import secrets
import shutil
import socket
import subprocess
import tempfile
import time
import uuid

ROOT = Path(__file__).resolve().parents[2]
API = "/api/v1"
GIB = 1 << 30


def command(*args, **kwargs):
    return subprocess.run(args, check=True, stdout=subprocess.PIPE, timeout=90, **kwargs).stdout.decode().strip()


def eventually(test, timeout=30):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        try:
            result = test()
            if result:
                return result
        except (ConnectionError, http.client.HTTPException):
            pass
        time.sleep(0.06)
    raise RuntimeError("timed out waiting for isolated fixture")


class Client:
    def __init__(self, port):
        self.port = port
        self.conn = http.client.HTTPConnection("127.0.0.1", port, timeout=40)
        self.token = ""

    def call(self, method, path, body=None, want=200):
        headers = {"Authorization": f"Bearer {self.token}"} if self.token else {}
        if isinstance(body, dict):
            headers["Content-Type"] = "application/json"
            body = json.dumps(body).encode()
        elif body is not None:
            headers["Content-Type"] = "application/octet-stream"
        try:
            self.conn.request(method, path, body=body, headers=headers)
            response = self.conn.getresponse()
            data = response.read()
        except (OSError, http.client.HTTPException):
            self.conn.close()
            raise
        if response.status != want:
            raise RuntimeError(f"{method} returned {response.status}, expected {want}: {data[:400]!r}")
        return json.loads(data) if data else None

    def download_hash(self, file_id, size):
        self.conn.request("GET", f"{API}/files/{file_id}/content", headers={"Authorization": f"Bearer {self.token}"})
        response = self.conn.getresponse()
        assert response.status == 200 and int(response.getheader("Content-Length")) == size
        sha, count = hashlib.sha256(), 0
        for data in iter(lambda: response.read(1 << 20), b""):
            sha.update(data)
            count += len(data)
        assert count == size
        return sha.hexdigest()

    def disconnect_part(self, path, part):
        with socket.create_connection(("127.0.0.1", self.port), timeout=10) as conn:
            headers = (f"PUT {path} HTTP/1.1\r\nHost: localhost\r\n"
                       f"Authorization: Bearer {self.token}\r\nContent-Type: application/octet-stream\r\n"
                       f"Content-Length: {len(part)}\r\n\r\n")
            conn.sendall(headers.encode())
            conn.sendall(memoryview(part)[:len(part) // 2])

    def reconnect(self):
        self.conn.close()


def rss_peak(process):
    for line in Path(f"/proc/{process.pid}/status").read_text().splitlines():
        if line.startswith("VmHWM:"):
            return int(line.split()[1])
    raise RuntimeError("application RSS high-water mark is unavailable")


def io_read_count(process):
    return int(Path(f"/proc/{process.pid}/io").read_text().splitlines()[0].split()[1])


def run(binary, disk):
    image = json.loads((ROOT / "scripts/ci/images.lock.json").read_text())["postgres17"]
    name = "gce-beta7-large-" + secrets.token_hex(8)
    db_password, password, temporary = (secrets.token_hex(16) for _ in range(3))
    owner = "large-file-test@example.invalid"
    with tempfile.TemporaryDirectory(prefix="gce-beta7-run-") as work, \
            tempfile.TemporaryDirectory(prefix="gce-beta7-data-", dir=disk) as data, \
            tempfile.TemporaryFile() as logs:
        command("docker", "run", "-d", "--name", name, "--tmpfs", "/var/lib/postgresql/data:rw,size=256m",
                "-p", "127.0.0.1::5432", "-e", "POSTGRES_USER=large_test", "-e", "POSTGRES_DB=large_test",
                "-e", "POSTGRES_PASSWORD", image, env=dict(os.environ, POSTGRES_PASSWORD=db_password))
        process = None
        try:
            pg_port = command("docker", "port", name, "5432/tcp").rsplit(":", 1)[1]
            eventually(lambda: subprocess.run(
                ["docker", "exec", name, "pg_isready", "-h", "127.0.0.1", "-U", "large_test", "-d", "large_test"],
                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=5).returncode == 0)
            with socket.socket() as listener:
                listener.bind(("127.0.0.1", 0))
                app_port = listener.getsockname()[1]
            client = Client(app_port)
            env = {"PATH": os.environ["PATH"], "DATABASE_URL": f"postgres://large_test:{db_password}@127.0.0.1:{pg_port}/large_test?sslmode=disable",
                   "JWT_SECRET": secrets.token_hex(32), "APP_ADDR": f"127.0.0.1:{app_port}", "STORAGE_ROOT": data,
                   "UPLOAD_ROLLOUT_ENABLED": "true", "UPLOAD_JOURNAL_MAX_BYTES": str(64 << 20), "UPLOAD_RECONCILE_INTERVAL": "1s",
                   "GOMAXPROCS": "1", "LOG_LEVEL": "warn"}
            command(binary, "migrate", "up", cwd=work, env=env)
            command(binary, "user", "create", "--email", owner, "--password-stdin", cwd=work, env=env, input=temporary.encode())

            def start():
                app = subprocess.Popen([binary, "serve"], cwd=work, env=env, stdout=logs, stderr=subprocess.STDOUT)
                return app

            def stop(app, crash=False):
                client.reconnect()
                app.kill() if crash else app.terminate()
                app.wait(25)

            sizes = (0, 119, 32 << 20, GIB, 3 * GIB - 7021, 5 * GIB, 10 * GIB)
            for size in sizes:
                free = shutil.disk_usage(data).free
                assert free > max(3 * GIB, size * 5 // 4 + 2 * GIB), "insufficient test-space headroom"
                process = start()
                eventually(lambda: client.call("GET", "/readyz"))
                if temporary:
                    client.call("POST", f"{API}/auth/password/complete",
                                {"email": owner, "temporary_password": temporary, "new_password": password})
                    temporary = None
                if not client.token:
                    client.token = client.call("POST", f"{API}/auth/login", {"email": owner, "password": password})["access_token"]
                assert client.call("GET", f"{API}/me")["quota_unlimited"]
                start_time = time.monotonic()
                session = client.call("POST", f"{API}/upload-sessions", {"request_id": str(uuid.uuid4()),
                                      "name": f"synthetic-{size}.bin", "size": size}, 201)
                chunk = session["chunk_bytes"]
                assert chunk == 32 << 20
                # One deterministic part in RAM, with no full source or download copy.
                block = random.Random(size).randbytes(1 << 20)
                blob = block * (chunk // len(block))
                offset, peaks, incidents = 0, [], {}
                sha = hashlib.sha256()
                path = f"{API}/upload-sessions/{session['id']}"
                while offset < size:
                    if offset % (128 << 20) == 0:
                        assert shutil.disk_usage(data).free > 2 * GIB, "test disk reserve reached"
                    part = memoryview(blob)[:min(size - offset, chunk)]
                    part_path = f"{path}/parts/{offset}"
                    if size == 10 * GIB and offset == 9 * GIB:
                        client.disconnect_part(part_path, part)
                        staged = next(Path(data).glob(f"objects/.tmp/uploads/{session['id']}/*/{session['id']}"))
                        eventually(lambda: offset < staged.stat().st_size < offset + len(part))
                        assert client.call("GET", path)["confirmed_bytes"] == offset
                        peaks.append(rss_peak(process))
                        stop(process, crash=True)
                        process = start()
                        eventually(lambda: client.call("GET", "/readyz"))
                        assert client.call("GET", path)["confirmed_bytes"] == offset
                        incidents["network_disconnect_and_sigkill_at_bytes"] = offset
                    result = client.call("PUT", part_path, part)
                    offset += len(part)
                    sha.update(part)
                    assert result["confirmed_bytes"] == offset
                before_verify = io_read_count(process)
                client.call("POST", path + "/finalize", want=202)
                if size == 10 * GIB:
                    eventually(lambda: io_read_count(process) - before_verify >= 32 << 20)
                    assert client.call("GET", path)["state"] == "verifying"
                    peaks.append(rss_peak(process))
                    stop(process, crash=True)
                    process = start()
                    eventually(lambda: client.call("GET", "/readyz"))
                    assert client.call("GET", path)["state"] == "ready"
                    client.call("POST", path + "/finalize", want=202)
                    incidents["sigkill_during_verification"] = True

                def committed():
                    result = client.call("GET", path)
                    if result.get("finalize_error"):
                        raise RuntimeError(f"server verification failed: {result['finalize_error']}")
                    return result if result["state"] == "committed" else None

                saved = eventually(committed, timeout=180)
                repeated = client.call("POST", path + "/finalize")
                assert repeated["file_id"] == saved["file_id"]
                file_id = saved["file_id"]
                meta = client.call("GET", f"{API}/files/{file_id}")
                digest = client.download_hash(file_id, size)
                assert digest == sha.hexdigest() == meta["sha256"]
                peaks.append(rss_peak(process))
                print(json.dumps({"bytes": size, "sha256": digest, "app_peak_rss_kib": max(peaks),
                                  "seconds": round(time.monotonic() - start_time, 2), **incidents}), flush=True)
                client.call("DELETE", f"{API}/files/{file_id}", want=204)
                client.call("POST", f"{API}/trash/purge", {"items": [{"kind": "file", "id": file_id}]}, want=202)
                eventually(lambda: client.call("GET", f"{API}/me")["used_bytes"] == 0)
                stop(process)
                process = None
        finally:
            if process and process.poll() is None:
                process.kill()
                process.wait(10)
            command("docker", "rm", "-f", "-v", name)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--disk-dir", type=Path, required=True)
    args = parser.parse_args()
    run(args.binary.resolve(), args.disk_dir.resolve())
