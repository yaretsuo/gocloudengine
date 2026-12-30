#!/usr/bin/env python3
"""Exercise the 3,123,487,256-byte upload in a disposable, disk-backed local stand."""
import argparse
from contextlib import contextmanager
import hashlib
import json
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time
from urllib import error, request

from playwright.sync_api import expect, sync_playwright

SIZE = 3123487256


def command(args, work, env=None, data=None):
    return subprocess.run(args, cwd=work, env=env, input=data, text=True, capture_output=True,
                          check=True, timeout=60).stdout


@contextmanager
def stand(binary, work, socket_dir, maximum, log):
    pg = work / "pg"
    command(["initdb", "-D", str(pg), "--auth=trust", "--username=fixture", "--locale=C.UTF-8"], work)
    command(["pg_ctl", "-D", str(pg), "-l", str(work/"pg.log"), "-o", f"-c listen_addresses= -k {socket_dir}",
             "-w", "start"], work)
    try:
        command(["createdb", "-h", str(socket_dir), "-U", "fixture", "fixture"], work)
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            host, port = sock.getsockname()
        url = f"http://{host}:{port}"
        env = {
            "DATABASE_URL": f"postgres://fixture@localhost/fixture?host={socket_dir}&sslmode=disable",
            "JWT_SECRET": secrets.token_hex(32), "APP_ADDR": f"{host}:{port}", "PUBLIC_BASE_URL": url,
            "STORAGE_ROOT": str(work/"storage"), "UPLOAD_ROLLOUT_ENABLED": "true",
            "UPLOAD_JOURNAL_MAX_BYTES": str(1 << 30), "DEFAULT_QUOTA_BYTES": str(5 << 30),
            "UPLOAD_MAX_CONCURRENT": "1", "UPLOAD_MAX_CONCURRENT_PER_USER": "1", "LOG_FORMAT": "json",
        }
        if maximum is not None:
            env.update(MAX_UPLOAD_BYTES=str(maximum), UPLOAD_STAGING_MAX_BYTES=str(maximum))
        command([str(binary), "migrate", "up"], work, env)
        password = secrets.token_urlsafe(24)
        temporary = secrets.token_urlsafe(24)
        email = "upload-fixture@example.test"
        command([str(binary), "user", "create", "--email", email, "--password-stdin"],
                work, env, temporary+"\n")
        with log.open("w") as out:
            app = subprocess.Popen([str(binary), "serve"], cwd=work, env=env, stdout=out, stderr=subprocess.STDOUT)
            try:
                until = time.monotonic() + 15
                while True:
                    try:
                        with request.urlopen(url+"/readyz", timeout=2) as ready:
                            if ready.status == 200:
                                break
                    except (OSError, error.URLError):
                        if app.poll() is not None or time.monotonic() >= until:
                            raise
                        time.sleep(.1)
                complete = request.Request(url+"/api/v1/auth/password/complete",
                                           data=json.dumps({"email": email, "temporary_password": temporary,
                                                            "new_password": password}).encode(),
                                           headers={"Content-Type": "application/json"})
                with request.urlopen(complete, timeout=5) as response:
                    assert response.status == 200
                yield url, password
            finally:
                app.terminate()
                app.wait(timeout=30)
    finally:
        command(["pg_ctl", "-D", str(pg), "-m", "fast", "-w", "stop"], work)


def exercise(url, password, filename, reject):
    with sync_playwright() as pw:
        browser = pw.chromium.launch()
        with browser.new_context() as context:
            context.add_init_script("""(() => {
                const send = XMLHttpRequest.prototype.send;
                window.uploadEvents = { sent: 0 };
                XMLHttpRequest.prototype.send = function (...args) {
                    if (args[0] instanceof FormData) {
                        this.upload.addEventListener("progress", e => {
                            uploadEvents.sent = Math.max(uploadEvents.sent, e.loaded);
                            uploadEvents.total = e.total;
                        });
                        for (const type of ["load", "error", "abort"]) {
                            this.addEventListener(type, () => { uploadEvents.event = type; uploadEvents.status = this.status; });
                        }
                    }
                    return send.apply(this, args);
                };
            })()""")
            page = context.new_page()
            page.goto(url+"/files")
            page.wait_for_url(url+"/login?return=%2Ffiles")
            page.locator("#email").fill("upload-fixture@example.test")
            page.locator("#password").fill(password)
            page.locator("#login-submit").click()
            expect(page.locator("#folder-count")).to_have_text("0")
            page.locator("#file-input").set_input_files(filename)
            expect(page.locator("#upload-dismiss")).to_be_visible(timeout=180000)
            result = page.locator(".upload-result").inner_text()
            observed = page.evaluate("window.uploadEvents")
            if reject:
                assert result != "Uploaded", result
                expect(page.locator("#file-count")).to_have_text("0")
            else:
                assert result == "Uploaded", (result, observed)
                token = page.evaluate("session.read().access")
                headers = {"Authorization": f"Bearer {token}"}
                with request.urlopen(request.Request(url+"/api/v1/files", headers=headers), timeout=10) as listing:
                    file = json.load(listing)["items"][0]
                with filename.open("rb") as stream:
                    digest = hashlib.file_digest(stream, "sha256").hexdigest()
                content = request.Request(url+f"/api/v1/files/{file['id']}/content", headers=headers)
                with request.urlopen(content, timeout=120) as stream:
                    assert int(stream.headers["Content-Length"]) == SIZE
                    downloaded = hashlib.file_digest(stream, "sha256").hexdigest()
                assert downloaded == digest == file["sha256"]
                observed["sha256"] = digest
                observed["file_size"] = file["size"]
            observed["browser"] = browser.version
            observed["result"] = result
        browser.close()
    return observed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--artifacts", type=Path, required=True, help="directory on a disk with at least 5 GiB free")
    parser.add_argument("--reject", action="store_true", help="reproduce against the default 1 GiB limit")
    args = parser.parse_args()
    output = args.artifacts.resolve()
    output.mkdir(parents=True, exist_ok=True)
    with (tempfile.TemporaryDirectory(prefix="large-fixture-", dir=output) as temp,
          tempfile.TemporaryDirectory(prefix="gce-pg-sock-", dir="/tmp") as socket_dir):
        work = Path(temp)
        filename = work/"manual-size.bin"
        with filename.open("wb") as file:
            file.write(b"GoCloudEngine Beta 7 large upload fixture\n")
            file.seek(SIZE - 4)
            file.write(b"end\n")
        log = output/"backend.log"
        with stand(args.binary.resolve(strict=True), work, socket_dir, None if args.reject else SIZE, log) as (url, password):
            observed = exercise(url, password, filename, args.reject)
            query = "SELECT state||':'||coalesce(reserved_bytes::text,'NULL') FROM upload_operations"
            observed["journal"] = command(["psql", "-XAt", "-h", socket_dir, "-U", "fixture", "-d", "fixture",
                                           "-c", query], work).splitlines()
        for line in log.read_text().splitlines():
            entry = json.loads(line)
            if entry.get("method") == "POST" and entry.get("route", "").startswith("/api/v1/files"):
                observed["http_status"] = entry.get("status")
        if args.reject:
            assert observed.get("http_status") == 413, observed
            assert observed["journal"] == ["aborted:0"], observed
        else:
            assert observed["journal"] == ["committed:0"], observed
        (output/"result.json").write_text(json.dumps(observed, indent=2)+"\n")
        print(json.dumps(observed), flush=True)


if __name__ == "__main__":
    main()
