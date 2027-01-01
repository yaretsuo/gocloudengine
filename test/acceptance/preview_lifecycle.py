#!/usr/bin/env python3
"""Targeted lifecycle acceptance with system browsers, temporary profiles and synthetic loopback HTTP."""
import json
import mimetypes
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit

HERE = Path(__file__).resolve().parent
WEB = HERE.parents[1] / "internal/web"
FIRST = "/files/00000000-0000-4000-8000-000000000001"
CSP = ("default-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'; "
       "script-src 'self'; style-src 'self'; img-src 'self' data: blob:; font-src 'self'; "
       "connect-src 'self'; frame-src 'self' blob:; form-action 'self'; worker-src 'self' blob:")


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def send(self, body, kind):
        self.send_response(200)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Security-Policy", CSP)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        path = urlsplit(self.path).path
        if path == FIRST:
            html = (WEB / "templates/index.html").read_bytes()
            return self.send(html.replace(b"</body>", b'<script src="/preview-test.js"></script></body>'), "text/html")
        if path == "/preview-test.js":
            return self.send((HERE / "preview_lifecycle.js").read_bytes(), "text/javascript")
        if path == "/fixture.pdf":
            return self.send((HERE / "fixtures/preview.pdf").read_bytes(), "application/pdf")
        if path.startswith("/static/"):
            asset = (WEB / path[1:]).resolve()
            if asset.is_relative_to(WEB / "static") and asset.is_file():
                return self.send(asset.read_bytes(), mimetypes.guess_type(asset.name)[0] or "application/octet-stream")
        self.send_error(404)

    def do_POST(self):
        if self.path == "/api/v1/auth/logout":
            return self.send(b"{}", "application/json")
        if self.path != "/result" or self.headers.get("Origin") != self.server.origin:
            return self.send_error(403)
        self.server.result = json.loads(self.rfile.read(min(8192, int(self.headers["Content-Length"]))))
        self.send(b"{}", "application/json")
        self.server.done.set()


def run(browser):
    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server, tempfile.TemporaryDirectory() as profile:
        server.origin = f"http://127.0.0.1:{server.server_port}"
        server.done = threading.Event()
        threading.Thread(target=server.serve_forever, daemon=True).start()
        flags = {
            "chromium": ["--headless", "--no-first-run", "--disable-background-networking", "--disable-gpu",
                         "--no-default-browser-check", f"--user-data-dir={profile}"],
            "firefox": ["--headless", "--no-remote", "--profile", profile],
        }
        env = dict(os.environ, HOME=profile, XDG_CACHE_HOME=profile, XDG_CONFIG_HOME=profile)
        with subprocess.Popen([browser, *flags[browser], server.origin + FIRST], env=env) as process:
            try:
                for _ in range(90):
                    if server.done.wait(1):
                        print(browser, server.result, flush=True)
                        if not server.result.get("ok"):
                            raise RuntimeError("Browser assertions failed")
                        return
                    if process.poll() is not None:
                        raise RuntimeError(f"{browser} exited {process.returncode}")
                raise TimeoutError(browser)
            finally:
                process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                server.shutdown()


if __name__ == "__main__":
    for name in sys.argv[1:] or ["chromium", "firefox"]:
        run(name)
