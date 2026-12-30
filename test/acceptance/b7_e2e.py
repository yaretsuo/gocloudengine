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
import urllib.parse
import urllib.request
import uuid

from playwright.sync_api import sync_playwright, expect
from b8_metrics import NativeMetrics, launch_metrics_chromium
from b8_cancel import CancellationProxy, PREFIX_BYTES, ReaderWatch, reader_positions
from b8_download_evidence import DownloadEvidence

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


def fill_login_email(page, email):
    # A visible but inert form cannot accept text while session.load() waits for the lock.
    expect(page.locator("#login-form:not([inert])")).to_be_visible()
    field = page.locator("#email")
    field.fill(email)
    expect(field).to_have_value(email)


class BackendFixture(unittest.TestCase):
    access_token_ttl = "2s"
    max_upload_bytes = "1048576"
    chunk_bytes = "33554432"

    @classmethod
    def launch_browser(cls):
        return launch_metrics_chromium(cls.playwright.chromium, cls.downloads, os.environ.get("CHROMIUM_PATH"))

    @classmethod
    def setUpClass(cls):
        cls.cleanup = ExitStack()
        try:
            if os.environ.get("DOCKER_HOST", "unix:///var/run/docker.sock").split(":", 1)[0] not in ("unix", "npipe") or os.environ.get("DOCKER_CONTEXT", "default") != "default":
                raise RuntimeError("E2E requires a local default Docker daemon")
            cls.temp = Path(cls.cleanup.enter_context(tempfile.TemporaryDirectory(prefix="gce-b7-e2e-")))
            name = "gce-b7-e2e-"+uuid.uuid4().hex[:12]
            pg_password = secrets.token_hex(20)
            image = os.environ.get("GOCLOUD_TEST_POSTGRES_IMAGE") or json.loads(
                (ROOT/"scripts/ci/images.lock.json").read_text())["postgres17"]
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
                MAX_UPLOAD_BYTES=cls.max_upload_bytes, UPLOAD_CHUNK_BYTES=cls.chunk_bytes, ACCESS_TOKEN_TTL=cls.access_token_ttl, STORAGE_MIN_FREE_BYTES="0", STORAGE_MIN_FREE_INODES="0",
                UPLOAD_RECONCILE_INTERVAL="100ms", LOG_FORMAT="json")
            command([str(cls.binary), "migrate", "up"], cwd=cls.temp, env=cls.environment)
            cls.log = cls.cleanup.enter_context((cls.temp/"backend.log").open("w+"))
            cls.download_reports = []
            # After the final Go shutdown, before its log/tempdir is removed.
            cls.cleanup.callback(lambda: [e.write(server_stopped=True) for e in cls.download_reports])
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
            cls.downloads = cls.temp/"downloads"
            cls.browser = cls.launch_browser()
            cls.cleanup.callback(cls.browser.close)
            if cls.sql("SELECT version::text||':'||dirty::text FROM schema_migrations;") != "23:false":
                raise RuntimeError("E2E backend schema is not clean version 23")
            print(f"Real backend schema=23, {cls.browser.browser_type.name}={cls.browser.version}", flush=True)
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

    def restart_server(self):
        if self.server.poll() is None:
            self.server.terminate()
            self.server.wait(timeout=40)
        for evidence in self.download_reports:
            evidence.write(server_stopped=True)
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

    def setUp(self):
        # Independent process/limiter state per scenario; production limits stay
        # enabled. PostgreSQL and user accounts remain real and isolated.
        self.restart_server()
        self.email = "b7-"+uuid.uuid4().hex+"@example.invalid"
        self.password = secrets.token_hex(20)
        temporary = secrets.token_hex(20)
        command([str(self.binary), "user", "create", "--email", self.email, "--password-stdin"],
                input=temporary+"\n", cwd=self.temp, env=self.environment)
        status, _ = self.request("/api/v1/auth/password/complete", method="POST", data={
            "email": self.email, "temporary_password": temporary, "new_password": self.password,
        })
        self.assertEqual(status, 200)
        self.owner = self.sql("SELECT id FROM users WHERE email='"+self.email+"';")
        self.assertEqual(str(uuid.UUID(self.owner)), self.owner)
        self.context = self.browser.new_context(accept_downloads=True)
        self.download_evidence = None
        def close_context():
            if self.download_evidence:
                self.download_evidence.checkpoint("test_cleanup")
            try:
                self.context.close()
            finally:
                if self.download_evidence:
                    self.download_evidence.close()
        self.addCleanup(close_context)
        self.page = self.context.new_page()
        self.page.set_default_timeout(10000)
        self.page.goto(self.url+"/login")

    def login(self, page=None, code=None, origin=None):
        page = page or self.page
        fill_login_email(page, self.email)
        page.locator("#password").fill(self.password)
        if code:
            page.locator("#login-submit").click()
            expect(page.locator("#totp-group")).to_be_visible()
            page.locator("#totp").fill(code)
        page.locator("#login-submit").click()
        page.wait_for_url((origin or self.url)+"/")
        page.locator("#home-open-drive").click()
        page.wait_for_url((origin or self.url)+"/files")
        expect(page.locator("#folder-count")).to_have_text("200" if self.paginated else "0")

    paginated = False


class RealBackend(BackendFixture):
    @classmethod
    def launch_browser(cls):
        engine = os.environ.get("GCE_B7_BROWSER", "chromium")
        if engine == "firefox":
            return cls.playwright.firefox.launch()
        if engine != "chromium":
            raise ValueError("GCE_B7_BROWSER must select chromium or firefox")
        return super().launch_browser()

    def seed_large_native_file(self, mib):
        # Seed a valid, isolated storage object: upload admission is tested
        # separately and this fixture's upload limit deliberately stays 1 MiB.
        if not 16 <= mib <= 1024:
            raise ValueError("GCE_B82_DOWNLOAD_MIB must be 16..1024")
        size = mib*1024*1024
        file_id, blob_id = str(uuid.uuid4()), str(uuid.uuid4())
        key = blob_id[:2]+"/"+blob_id[2:4]+"/"+blob_id
        blob = self.temp/"storage"/"objects"/key
        blob.parent.mkdir(parents=True, exist_ok=True)
        with blob.open("wb") as output:
            output.truncate(size)  # Sparse zeros; no large Python buffer.
        with blob.open("rb") as source:
            digest = hashlib.file_digest(source, "sha256").hexdigest()
        self.sql("INSERT INTO files(id,owner_id,name,size,mime,sha256,storage_key) VALUES ('"+
                 file_id+"','"+self.owner+"','large.bin',"+str(size)+",'application/octet-stream',decode('"+
                 digest+"','hex'),'"+key+"');")
        return file_id, blob, digest, size

    def test_large_native_download_without_javascript_blob(self):
        file_id, _, digest, size = self.seed_large_native_file(int(os.environ.get("GCE_B82_DOWNLOAD_MIB", "64")))
        self.login()
        # No response body/blob interception: requests hit the real Go server.
        self.page.evaluate("""() => {
            window.b8BlobCalls = 0;
            Response.prototype.blob = async function() { b8BlobCalls++; throw new Error('unexpected full download Blob'); };
        }""")
        with NativeMetrics(self.browser, self.page, self.downloads) as metrics:
            with self.page.expect_download(timeout=15000) as received:
                self.page.evaluate("file => downloadFile(file)", {"id": file_id, "name": "large.bin"})
            download = received.value
            started = time.monotonic()
            self.assertEqual(download.suggested_filename, "large.bin")
            downloaded = Path(download.path())
            completed = time.monotonic()
            self.assertEqual(downloaded.stat().st_size, size)
            with downloaded.open("rb") as source:
                self.assertEqual(hashlib.file_digest(source, "sha256").hexdigest(), digest)
        self.assertEqual(self.page.evaluate("b8BlobCalls"), 0)
        self.assertTrue("?" not in download.url and "#" not in download.url, "download URL must not contain query/fragment")
        segments = download.url.removeprefix(self.url).split("/")
        self.assertEqual(segments[:3], ["", "dl", file_id])
        self.assertEqual(len(segments[3]), 43)
        self.assertEqual(len(segments), 4)
        # Do not put the bearer capability URL in a test failure or artifact.
        self.assertEqual(self.request(download.url.removeprefix(self.url))[0], 404)
        evidence = ROOT/"artifacts/b82/native-download-metrics.json"
        metrics.write(evidence, size=size, started=started, completed=completed)
        print("B8 native download metrics: "+str(evidence), flush=True)

    def test_native_download_cancel_closes_go_reader(self):
        # A sparse 1 GiB source avoids EOF in upstream TCP buffers. Only 64 KiB
        # reaches Chromium; no large transfer or browser body interception.
        file_id, blob, _, size = self.seed_large_native_file(1024)
        probe = lambda: reader_positions(self.server.pid, blob)
        self.assertEqual(probe(), [], "test object must not already have an open Go reader")
        with ReaderWatch(blob) as watch, CancellationProxy(self.url, file_id, probe, size) as proxy:
            self.page.goto(proxy.url+"/login")
            self.login(origin=proxy.url)
            with self.page.expect_download(timeout=10000) as received:
                self.page.evaluate("file => downloadFile(file)", {"id": file_id, "name": "large.bin"})
            download = received.value
            state = proxy.transfer
            self.assertTrue(state.started.wait(2), state.diagnostic())
            self.assertTrue(state.error is None, state.diagnostic())
            self.assertFalse(state.finished.is_set(), "transfer must still be held before browser cancel")
            self.assertEqual(state.forwarded, PREFIX_BYTES)
            watch.drain()
            opened, closed = watch.opens, watch.closes
            self.assertEqual(opened-closed, 1, "exactly one Go reader must still be open before cancel")

            download.cancel()
            self.assertEqual(download.failure(), "canceled")
            self.assertTrue(state.finished.wait(5), state.diagnostic())
            self.assertTrue(state.error is None, state.diagnostic())
            self.assertTrue(state.cancelled.is_set(), "proxy must observe browser TCP disconnect")
            self.assertLess(state.cancel_elapsed, 25, "cancel must precede B1's 30s write-idle deadline")
            self.assertEqual(state.requests, 1, "cancel must not issue another native GET")
            self.assertEqual(state.forwarded, PREFIX_BYTES, "no more payload after cancel")
            self.assertEqual(len(state.at_cancel), 1)
            self.assertLess(state.at_cancel[0]["position"], size, "reader was active, not at EOF, on disconnect")
            watch.wait_closed(timeout=5, count=closed+1)
            self.assertEqual((watch.opens, watch.closes), (opened, closed+1))
            self.assertEqual(probe(), [], "actual Go storage file descriptor must be released")

            # Real auth remains usable. Replay goes directly to this same Go
            # process, bypassing only the fixture barrier; never buffer a body.
            self.assertEqual(self.page.evaluate("async () => (await fetchWithAuth('/api/v1/me')).status"), 200)
            path = urllib.parse.urlsplit(download.url).path
            self.assertTrue(path.startswith("/dl/"+file_id+"/"), "unexpected native route")
            try:
                response = urllib.request.urlopen(self.url+path, timeout=5)
            except urllib.error.HTTPError as error:
                response = error
            with response:
                self.assertEqual(response.status, 404, "cancelled one-use ticket must not replay")
            watch.drain()
            self.assertEqual((watch.opens, watch.closes), (opened, closed+1), "replay must not reopen storage")
            print("B8 native cancel: "+json.dumps(state.diagnostic())+", Go reader closes after cancel=1, open descriptors=0", flush=True)

    def test_files_pagination_preview_download_and_api_error(self):
        self.paginated = True
        self.sql("INSERT INTO folders(owner_id,name) SELECT '"+self.owner+"','folder-'||lpad(i::text,5,'0') FROM generate_series(1,1001) i;")
        fill_login_email(self.page, self.email)
        self.page.locator("#password").fill("wrong-password")
        self.page.locator("#login-submit").click()
        expect(self.page.locator("#login-error")).to_be_visible()
        self.login()
        for count in (400,600,800,1000,1001):
            self.page.locator("#folder-more").click()
            expect(self.page.locator("#folder-count")).to_have_text(str(count))
        expect(self.page.locator("#folder-more")).to_be_hidden()
        self.assertEqual(self.page.locator(".folder-card").count(),1001)
        png = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+ip1sAAAAASUVORK5CYII=")
        self.page.locator("#file-input").set_input_files({"name":"image.png","mimeType":"image/png","buffer":png})
        # Upload verification is asynchronous. The preview appears after the
        # client observes the commit and reloads the file listing.
        expect(self.page.locator("#upload-summary")).to_have_text("1 of 1 uploaded to My Drive", timeout=20000)
        card = self.page.locator("#file-list").get_by_role("button", name="Preview image.png", exact=True)
        expect(card).to_be_visible()
        card.dblclick()
        self.page.wait_for_url("**/files/*")
        self.page.wait_for_function("() => document.getElementById('preview-image').naturalWidth===1")
        expect(self.page.locator("#preview-image")).to_be_visible()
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
        evidence = self.download_evidence = DownloadEvidence(self.browser, self.context, self.page, self.temp/"backend.log",
                                    ROOT/"artifacts/browser/pdf-download-evidence.json")
        self.download_reports.append(evidence)
        evidence.start()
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
        self.page.get_by_role("button",name="Preview preview.pdf",exact=True).dblclick()
        expect(self.page.locator("#pdf-page-info")).to_have_text("Page 1 of 2")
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
        expect(self.page.locator("#pdf-page-info")).to_have_text("Page 2 of 2")
        color([0,0,255])
        self.page.locator("#pdf-prev").click()
        color([255,0,0])
        evidence.checkpoint("download_requested")
        with self.page.expect_download() as received_pdf:
            self.page.locator("#pdf-download").click()
        self.assertEqual(Path(evidence.completed_path(received_pdf.value)).read_bytes(),small_pdf())
        evidence.checkpoint("verified_bytes")
        evidence.checkpoint("preview_close_requested")
        self.page.evaluate("window.closedPDF = preview.active.adapter")
        self.page.locator("#preview-close").click()
        self.assertTrue(self.page.evaluate("preview.active === null && closedPDF.doc === null && closedPDF.pdfLoadingTask === null"))
        self.page.get_by_role("button",name="Preview preview.pdf",exact=True).dblclick()
        expect(self.page.locator("#pdf-page-info")).to_have_text("Page 1 of 2")
        color([255,0,0])
        csp = self.page.request.get(self.url+"/").headers.get("content-security-policy","")
        self.assertIn("script-src 'self'",csp)
        self.assertNotIn("'unsafe-eval'",csp)
        self.assertNotIn("'wasm-unsafe-eval'",csp)


    def test_expired_access_two_tabs_rotate_once_and_logout(self):
        self.login()
        other = self.context.new_page()
        other.goto(self.url+"/")
        expect(other.locator("#home-heading")).to_be_visible()
        old = self.page.evaluate("session.read()")
        claims = json.loads(base64.urlsafe_b64decode(old["access"].split('.')[1]+"=="))
        exp, family = claims["exp"], uuid.UUID(claims["sid"])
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
        # Password completion issues a separate family before the browser login.
        self.assertEqual(self.sql(f"SELECT count(*) FROM refresh_tokens WHERE user_id='{self.owner}' "
                                  f"AND family_id='{family}' AND revoked_at IS NULL;"), "1")
        self.page.evaluate("session.logout()")
        # Home preserves its return path across cross-tab sign-out.
        other.wait_for_url(self.url+"/login?return=%2F")
        expect(other.locator("#login-submit")).to_be_visible()
        expect(other.locator("#home-heading")).not_to_be_visible()
        self.assertTrue(other.evaluate("async () => { await session.load(); return session.read() === null; }"), "logout must clear the other tab")
        # Retrying the already-used parent still triggers real server detection.
        status, _ = self.request("/api/v1/auth/refresh",method="POST",data={"refresh_token":old["refresh"]})
        self.assertEqual(status,401)

    def test_totp_enrollment_revocation_login_and_replay(self):
        self.login()
        old = self.page.evaluate("session.read()")
        self.page.goto(self.url+"/settings/2fa")
        self.page.locator("#setup-enroll").click()
        self.page.locator("#password").fill(self.password)
        self.page.locator("#setup-form button[type=submit]").click()
        self.page.locator("#setup-manual summary").click()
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
