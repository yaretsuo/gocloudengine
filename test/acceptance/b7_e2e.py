#!/usr/bin/env python3
"""Chromium -> shipped Go HTTP server -> isolated PostgreSQL 17 + local blobs.

No mocked API/routes. Temp cwd prevents reading the developer's .env. Only the
randomly named container created here is removed. No named/existing volumes.
GCE_TEST_BINARY may select an already built release binary; otherwise build it.
"""
import base64
from contextlib import ExitStack
import hashlib
import hmac
import json
import os
from pathlib import Path
import secrets
import signal
import sys
import socket
import struct
import subprocess
import tempfile
import time
import unittest
import urllib.error
import urllib.request
import uuid

from playwright.sync_api import sync_playwright, expect

ROOT = Path(__file__).resolve().parents[2]


def command(args, **kwargs):
    return subprocess.run(args, check=True, timeout=120, capture_output=True, text=True, **kwargs).stdout.strip()


def totp(secret, step):
    key = base64.b32decode(secret + "="*((-len(secret)) % 8))
    digest = hmac.new(key, struct.pack(">Q", step), hashlib.sha1).digest()
    offset = digest[-1] & 15
    return f"{(int.from_bytes(digest[offset:offset+4], 'big') & 0x7fffffff) % 1000000:06d}"


def small_pdf():
    return (ROOT/"test/acceptance/fixtures/preview.pdf").read_bytes()


class RealBackend(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.cleanup = ExitStack()
        try:
            if os.environ.get("DOCKER_HOST", "unix:///var/run/docker.sock").split(":", 1)[0] not in ("unix", "npipe") or os.environ.get("DOCKER_CONTEXT", "default") != "default":
                raise RuntimeError("E2E requires a local default Docker daemon")
            cls.temp = Path(cls.cleanup.enter_context(tempfile.TemporaryDirectory(prefix="gce-b7-e2e-")))
            name = "gce-b7-e2e-"+uuid.uuid4().hex[:12]
            pg_password = secrets.token_hex(20)
            image = json.loads((ROOT/"scripts/ci/images.lock.json").read_text())["postgres17"]
            # Ephemeral PGDATA in tmpfs; no existing/named volumes are touched.
            command(["docker", "run", "-d", "--name", name, "--tmpfs", "/var/lib/postgresql/data:rw,size=512m",
                     "-p", "127.0.0.1::5432", "-e", "POSTGRES_USER=b7", "-e", "POSTGRES_DB=b7",
                     "-e", "POSTGRES_PASSWORD", image], env=dict(os.environ, POSTGRES_PASSWORD=pg_password))
            cls.cleanup.callback(lambda: command(["docker", "rm", "-f", "-v", name]))
            cls.container = name
            port = command(["docker", "port", name, "5432/tcp"]).rsplit(":", 1)[1]
            deadline = time.monotonic()+45
            while True:
                ready = subprocess.run(["docker", "exec", name, "pg_isready", "-h", "127.0.0.1", "-U", "b7", "-d", "b7"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=5)
                if ready.returncode == 0:
                    break
                if time.monotonic() > deadline:
                    raise RuntimeError("isolated PostgreSQL did not start")
                time.sleep(.1)  # Service readiness polling, not transaction ordering.
            cls.binary = Path(os.environ.get("GCE_TEST_BINARY", str(cls.temp/"app"))).resolve()
            if "GCE_TEST_BINARY" not in os.environ:
                command(["go", "build", "-mod=readonly", "-trimpath", "-o", str(cls.binary), "./cmd/app"], cwd=ROOT)
            with socket.socket() as listener:
                listener.bind(("127.0.0.1", 0))
                app_port = listener.getsockname()[1]
            cls.url = f"http://127.0.0.1:{app_port}"
            # Deliberate allowlist: no inherited .env, DB URL or *_FILE secrets.
            cls.environment = {k:v for k,v in os.environ.items() if k in ("PATH", "HOME", "TMPDIR")}
            cls.environment.update(DATABASE_URL=f"postgres://b7:{pg_password}@127.0.0.1:{port}/b7?sslmode=disable",
                JWT_SECRET=secrets.token_hex(32), APP_ADDR=f"127.0.0.1:{app_port}", PUBLIC_BASE_URL=cls.url,
                STORAGE_ROOT=str(cls.temp/"storage"), UPLOAD_ROLLOUT_ENABLED="true", UPLOAD_JOURNAL_MAX_BYTES="1073741824",
                MAX_UPLOAD_BYTES="1048576", ACCESS_TOKEN_TTL="2s", STORAGE_MIN_FREE_BYTES="0", STORAGE_MIN_FREE_INODES="0",
                UPLOAD_RECONCILE_INTERVAL="100ms", LOG_FORMAT="json")
            command([str(cls.binary), "migrate", "up"], cwd=cls.temp, env=cls.environment)
            cls.log = cls.cleanup.enter_context((cls.temp/"backend.log").open("w+"))
            cls.server = subprocess.Popen([str(cls.binary), "serve"], cwd=cls.temp, env=cls.environment,
                                          stdout=cls.log, stderr=subprocess.STDOUT)
            def stop():
                cls.server.terminate()
                try:
                    cls.server.wait(timeout=40)
                except subprocess.TimeoutExpired:
                    cls.server.kill()
                    cls.server.wait(timeout=5)
                    raise RuntimeError("backend graceful shutdown timed out")
            cls.cleanup.callback(stop)
            deadline = time.monotonic()+30
            while True:
                try:
                    if cls.request("/readyz")[0] == 200:
                        break
                except (OSError, urllib.error.URLError):
                    pass
                if cls.server.poll() is not None or time.monotonic() > deadline:
                    raise RuntimeError("real backend readiness failed")
                time.sleep(.1)
            cls.playwright = cls.cleanup.enter_context(sync_playwright())
            options = {"headless": True}
            if os.environ.get("CHROMIUM_PATH"):
                options["executable_path"] = os.environ["CHROMIUM_PATH"]
            cls.browser = cls.playwright.chromium.launch(**options)
            cls.cleanup.callback(cls.browser.close)
            if cls.sql("SELECT version::text||':'||dirty::text FROM schema_migrations;") != "12:false":
                raise RuntimeError("E2E backend schema is not clean version 12")
            print("Real backend schema=12, Chromium="+cls.browser.version, flush=True)
        except BaseException:
            cls.cleanup.close()
            raise

    @classmethod
    def tearDownClass(cls):
        cls.cleanup.close()

    @classmethod
    def sql(cls, query):
        return command(["docker", "exec", "-i", cls.container, "psql", "-U", "b7", "-d", "b7", "-At", "-v", "ON_ERROR_STOP=1"], input=query)

    @classmethod
    def request(cls, path, *, token=None, data=None, method="GET"):
        headers = {}
        if token:
            headers["Authorization"] = "Bearer "+token
        if data is not None:
            headers["Content-Type"] = "application/json"
        req = urllib.request.Request(cls.url+path, data=json.dumps(data).encode() if data is not None else None,
                                     method=method, headers=headers)
        try:
            response = urllib.request.urlopen(req, timeout=5)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            return response.status, response.read()

    def setUp(self):
        # Independent process/limiter state per scenario; production limits stay
        # enabled. PostgreSQL and user accounts remain real and isolated.
        self.server.terminate()
        self.server.wait(timeout=40)
        type(self).server = subprocess.Popen([str(self.binary), "serve"], cwd=self.temp, env=self.environment,
                                            stdout=self.log, stderr=subprocess.STDOUT)
        deadline = time.monotonic()+30
        while True:
            try:
                if self.request("/readyz")[0] == 200:
                    break
            except (OSError, urllib.error.URLError):
                pass
            if self.server.poll() is not None or time.monotonic()>deadline:
                raise RuntimeError("backend restart readiness failed")
            time.sleep(.1)
        self.email = "b7-"+uuid.uuid4().hex+"@example.invalid"
        self.password = secrets.token_hex(20)
        command([str(self.binary), "user", "create", "--email", self.email, "--password-stdin"],
                input=self.password+"\n", cwd=self.temp, env=self.environment)
        self.owner = self.sql("SELECT id FROM users WHERE email='"+self.email+"';")
        self.assertEqual(str(uuid.UUID(self.owner)), self.owner)
        self.context = self.browser.new_context(accept_downloads=True)
        self.addCleanup(self.context.close)
        self.page = self.context.new_page()
        self.page.set_default_timeout(10000)
        self.page.goto(self.url+"/login")

    def login(self, page=None, code=None):
        page = page or self.page
        page.locator("#email").fill(self.email)
        page.locator("#password").fill(self.password)
        if code:
            page.locator("#login-submit").click()
            expect(page.locator("#totp-group")).to_be_visible()
            page.locator("#totp").fill(code)
        page.locator("#login-submit").click()
        page.wait_for_url(self.url+"/")
        expect(page.locator("#folder-count")).to_have_text("200" if self.paginated else "0")

    paginated = False

    def test_files_pagination_preview_download_and_api_error(self):
        self.paginated = True
        self.sql("INSERT INTO folders(owner_id,name) SELECT '"+self.owner+"','folder-'||lpad(i::text,5,'0') FROM generate_series(1,1001) i;")
        self.page.locator("#email").fill(self.email)
        self.page.locator("#password").fill("wrong-password")
        self.page.locator("#login-submit").click()
        expect(self.page.locator("#login-error")).to_be_visible()
        self.login()
        for count in (400,600,800,1000,1001):
            self.page.locator("#folder-more").click()
            expect(self.page.locator("#folder-count")).to_have_text(str(count))
        expect(self.page.locator("#folder-more")).to_be_hidden()
        self.assertEqual(self.page.locator(".folder-card").count(),1001)
        png = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=")
        self.page.locator("#file-input").set_input_files({"name":"image.png","mimeType":"image/png","buffer":png})
        card = self.page.get_by_role("button",name="Preview image.png", exact=True)
        expect(card).to_be_visible()
        card.click()
        expect(self.page.locator("#preview-image")).to_be_visible()
        self.page.wait_for_function("() => document.getElementById('preview-image').naturalWidth===1")
        with self.page.expect_download() as received:
            self.page.locator("#preview-download").click()
        download = received.value
        self.assertEqual(download.suggested_filename,"image.png")
        self.assertEqual(hashlib.sha256(Path(download.path()).read_bytes()).digest(),hashlib.sha256(png).digest())
        self.page.locator("#preview-close").click()
        # A real 404, through the shipped error UI; no route interception.
        self.page.evaluate("downloadFile({id:'00000000-0000-0000-0000-000000000000',name:'missing'})")
        expect(self.page.locator("#status")).to_contain_text("Download failed")
        self.assertEqual(self.sql("SELECT state||':'||reserved_bytes FROM upload_operations WHERE owner_id='"+self.owner+"';"),"committed:0")

    def test_pdf_preview_module_lifecycle_and_download(self):
        self.login()
        # Exercise the patched ES-module PDF renderer through
        # a genuine upload/download. Spy only on options, never mock the API.
        self.page.evaluate("""const load = getPDFJS;
            window.getPDFJS = async () => {
                const original = await load();
                return {...original, getDocument(options) {
                    window.gcePDFEvalDisabled = options.isEvalSupported === false && options.useWasm === false;
                    return original.getDocument(options);
                }};
            };""")
        self.page.locator("#file-input").set_input_files({"name":"preview.pdf","mimeType":"application/pdf","buffer":small_pdf()})
        self.page.get_by_role("button",name="Preview preview.pdf",exact=True).click()
        expect(self.page.locator("#pdf-page-info")).to_contain_text("1 из 2")
        self.assertTrue(self.page.evaluate("window.gcePDFEvalDisabled"))
        self.assertEqual(self.page.evaluate("async () => (await getPDFJS()).version"),"6.5.438")
        def color(rgb):
            self.page.wait_for_function("""rgb => {
                const c=document.getElementById('pdf-canvas');
                const p=c.getContext('2d').getImageData(c.width/2,c.height/2,1,1).data;
                return rgb.every((v,i)=>p[i]===v) && p[3]===255;
            }""",arg=rgb)
        color([255,0,0])
        width=self.page.locator("#pdf-canvas").evaluate("c=>c.width")
        self.page.locator("#pdf-zoom-in").click()
        self.page.wait_for_function("w=>document.getElementById('pdf-canvas').width>w",arg=width)
        color([255,0,0])
        self.page.locator("#pdf-next").click()
        expect(self.page.locator("#pdf-page-info")).to_contain_text("2 из 2")
        color([0,0,255])
        self.page.locator("#pdf-prev").click()
        color([255,0,0])
        with self.page.expect_download() as received_pdf:
            self.page.locator("#pdf-download").click()
        self.assertEqual(Path(received_pdf.value.path()).read_bytes(),small_pdf())
        self.page.locator("#preview-close").click()
        self.assertTrue(self.page.evaluate("pdfDoc===null && pdfLoadingTask===null"))
        self.page.get_by_role("button",name="Preview preview.pdf",exact=True).click()
        expect(self.page.locator("#pdf-page-info")).to_contain_text("1 из 2")
        color([255,0,0])
        csp = self.page.request.get(self.url+"/").headers.get("content-security-policy","")
        self.assertIn("script-src 'self'",csp)
        self.assertNotIn("'unsafe-eval'",csp)
        self.assertNotIn("'wasm-unsafe-eval'",csp)


    def test_expired_access_two_tabs_rotate_once_and_logout(self):
        self.login()
        other = self.context.new_page()
        other.goto(self.url+"/")
        expect(other.locator("#folder-count")).to_have_text("0")
        old = self.page.evaluate("session.read()")
        exp = json.loads(base64.urlsafe_b64decode(old["access"].split('.')[1]+"=="))["exp"]
        # Let the genuine server-issued JWT expire, including server leeway.
        # No clock override, forged token or mocked auth response.
        deadline = time.monotonic()+40
        while time.time() <= exp+30:
            if time.monotonic()>deadline:
                self.fail("JWT expiry deadline exceeded")
            time.sleep(.1)
        self.assertEqual(self.request("/api/v1/me",token=old["access"])[0],401)
        refreshes = []
        self.context.on("request",lambda request: refreshes.append(1) if request.url.endswith('/api/v1/auth/refresh') else None)
        # Hold the real origin lock until both expired requests are queued.
        # This is a browser synchronization barrier; all HTTP goes to Go/PG.
        self.page.evaluate("""window.gceReleaseLock=null;
            void navigator.locks.request('gce.session.v2', async () => {
                await new Promise(resolve => { window.gceReleaseLock=resolve; });
            });""")
        self.page.wait_for_function("() => window.gceReleaseLock!==null")
        for page in (self.page,other):
            page.evaluate("window.outcome=null; void fetchWithAuth('/api/v1/me').then(r=>outcome=r.status);")
        self.page.wait_for_function("async () => (await navigator.locks.query()).pending.filter(l=>l.name==='gce.session.v2').length===2")
        self.page.evaluate("window.gceReleaseLock()")
        for page in (self.page,other):
            page.wait_for_function("() => typeof window.outcome==='number'")
            self.assertEqual(page.evaluate("outcome"),200)
        self.assertEqual(len(refreshes),1)
        self.assertTrue(self.page.evaluate("session.read().access")==other.evaluate("session.read().access"),"tabs must share the new session")
        self.assertEqual(self.sql("SELECT count(*) FROM refresh_tokens WHERE user_id='"+self.owner+"' AND revoked_at IS NULL;"),"1")
        self.page.evaluate("session.logout()")
        other.wait_for_url(self.url+"/login")
        self.assertTrue(other.evaluate("CloudSession.create().read()") is None,"logout must clear the other tab")
        # Retrying the already-used parent still triggers real server detection.
        status, _ = self.request("/api/v1/auth/refresh",method="POST",data={"refresh_token":old["refresh"]})
        self.assertEqual(status,401)

    def test_totp_enrollment_revocation_login_and_replay(self):
        self.login()
        old = self.page.evaluate("session.read()")
        self.page.goto(self.url+"/settings/2fa")
        self.page.locator("#password").fill(self.password)
        self.page.locator("#setup-form button[type=submit]").click()
        expect(self.page.locator("#secret-value")).to_be_visible()
        secret = self.page.locator("#secret-value").inner_text()
        # Previous skew step for enrollment, current step for fresh login.
        while time.time()%30 > 25:
            time.sleep(.05)  # Avoid crossing a TOTP boundary during UI submission.
        step = int(time.time())//30
        self.page.locator("#setup-code").fill(totp(secret,step-1))
        self.page.locator("#setup-confirm button[type=submit]").click()
        expect(self.page.locator("#setup-success")).to_be_visible()
        self.assertEqual(self.request("/api/v1/me",token=old["access"])[0],401)
        self.assertEqual(self.request("/api/v1/auth/refresh",method="POST",data={"refresh_token":old["refresh"]})[0],401)
        self.page.goto(self.url+"/login")
        code = totp(secret,int(time.time())//30)
        self.login(code=code)
        status, _ = self.request("/api/v1/auth/login",method="POST",data={"email":self.email,"password":self.password,"totp_code":code})
        self.assertEqual(status,401)
        self.assertEqual(self.sql("SELECT (otp_last_step IS NOT NULL)::text FROM users WHERE id='"+self.owner+"';"),"true")


if __name__ == "__main__":
    def interrupted(_signal, _frame):
        raise KeyboardInterrupt
    signal.signal(signal.SIGTERM, interrupted)
    try:
        completed = unittest.main(verbosity=2, exit=False)
    finally:
        if hasattr(RealBackend, "cleanup"):
            RealBackend.cleanup.close()
    sys.exit(not completed.result.wasSuccessful())
