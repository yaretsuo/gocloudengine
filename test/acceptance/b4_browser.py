#!/usr/bin/env python3
"""Real two-page Chromium tests of shipped session.js against controlled HTTP.
Run: .venv/bin/python test/acceptance/b4_browser.py
Requires the hash-pinned Playwright from test/acceptance/requirements.lock.
Uses system Chromium (CHROMIUM_PATH override), a fresh context and localhost only.
No production services, secrets, profiles, databases or volumes are accessed.
"""
import json
import os
from pathlib import Path
import threading
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import unittest
from urllib.parse import urlsplit

from playwright.sync_api import sync_playwright

ROOT = Path(__file__).resolve().parents[2]


def safe_location(value):
    """Diagnostic URL shape only: omit credentials, query, fragment and dynamic paths."""
    try:
        url = urlsplit(value)
        return {"host": url.hostname if url.hostname in {"127.0.0.1", "localhost", "b4.test"} else "<other>",
                "path": url.path if url.path in {"/", "/login", "/protected"} else "<other>"}
    except ValueError:
        return {"host": "<invalid>", "path": "<invalid>"}


class Backend:
    def __init__(self):
        self.mode = "ok"
        self.entered = threading.Event()
        self.release = threading.Event()
        self.refreshes = []
        self.serial = 0
        self.logouts = []
        self.expired_access = ""
        self.protected_statuses = []
        self.hold_timed_out = False


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass  # Never log credentials/request bodies.

    def send(self, data, kind="application/json", status=200):
        try:
            self.send_response(status)
            self.send_header("Content-Type", kind)
            self.end_headers()
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def do_GET(self):
        if self.path == "/protected":
            authorized = self.headers.get("Authorization", "")
            status = 401 if not authorized or authorized == "Bearer " + self.server.backend.expired_access else 200
            self.server.backend.protected_statuses.append(status)
            self.send(b"{}", status=status)
        elif self.path == "/session.js":
            self.send((ROOT / "internal/web/static/js/session.js").read_bytes(), "application/javascript")
        elif self.path == "/app.js":
            self.send((ROOT / "internal/web/static/js/app.js").read_bytes(), "application/javascript")
        else:
            self.send(b'<script src="/session.js"></script><script>window.s=CloudSession.create();window.events=[];addEventListener("storage",e=>events.push(e.key));</script>', "text/html")

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        backend = self.server.backend
        if self.path.endswith("logout"):
            backend.logouts.append(body["refresh_token"])
            self.send(b"{}")
            return
        if self.path.endswith("refresh"):
            backend.refreshes.append(body["refresh_token"])
            backend.entered.set()
            if backend.mode in ("hold", "timeout"):
                if not backend.release.wait(10):
                    backend.hold_timed_out = True
                    self.send(b'{"error":"fixture_gate_timeout"}', status=503)
                    return
            if backend.mode == "drop":
                self.close_connection = True
                return
            # The fixture deliberately counts every use. Reuse detection itself
            # is exercised by real PostgreSQL/API tests, never disabled there.
            identity = body["refresh_token"].split(":")[0]
        else:
            identity = body["email"]
            if backend.mode == "login_hold":
                backend.entered.set()
                backend.release.wait(10)
        backend.serial += 1
        self.send(json.dumps({"access_token": f"{identity}:a{backend.serial}", "refresh_token": f"{identity}:r{backend.serial}"}).encode())


class ControlledBrowser(unittest.TestCase):
    handler = Handler
    context_options = {}

    @classmethod
    def setUpClass(cls):
        cls.playwright = sync_playwright().start()
        # unittest runs class cleanups even when browser startup fails.
        cls.addClassCleanup(cls.playwright.stop)
        cls.browser = cls.launch_browser()
        cls.addClassCleanup(cls.browser.close)

    @classmethod
    def launch_browser(cls):
        return cls.playwright.chromium.launch(executable_path=os.environ.get("CHROMIUM_PATH"), headless=True, args=["--host-resolver-rules=MAP b4.test 127.0.0.1", "--no-proxy-server"])

    def setUp(self):
        self.backend = Backend()
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), self.handler)
        self.addCleanup(self.server.server_close)
        self.server.daemon_threads = True
        self.server.backend = self.backend
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.addCleanup(self.server.shutdown)
        self.base = f"http://127.0.0.1:{self.server.server_port}"
        self.context = self.browser.new_context(**self.context_options)
        self.addCleanup(self.context.close)
        self.addCleanup(self.backend.release.set)


class B4Browser(ControlledBrowser):
    def setUp(self):
        super().setUp()
        self.context.add_init_script(path=str(Path(__file__).with_name("browser_fixture.js")))
        self.a, self.b = self.context.new_page(), self.context.new_page()
        self.page_events = {self.a: [], self.b: []}
        for page in (self.a, self.b):
            page.on("framenavigated", lambda frame, p=page: self.note(p, "navigation", safe_location(frame.url)) if frame == p.main_frame else None)
            page.on("pageerror", lambda error, p=page: self.note(p, "js_exception", {
                "name": error.name if error.name in {"Error", "TypeError", "ReferenceError", "SyntaxError", "AbortError", "SecurityError"} else "OtherError",
                "kind": "result_reference" if error.message in {"result is not defined", "ReferenceError: result is not defined"} else "redacted",
            }))
            page.on("close", lambda p=page: self.note(p, "closed", {}))
            page.goto(self.base + "/")
        self.a.evaluate("s.login({email:'alice',password:'test'})")
        for page in (self.a, self.b):
            page.evaluate("async () => { await s.load(); window.old=s.read(); }")

    def start(self, page):
        state = page.evaluate("__gceBrowserFixture.start(() => s.refresh(old).then(v=>({ok:true,access:v.access})).catch(e=>({error:e.code})))")
        self.note(page, "started", state)

    def result(self, page):
        try:
            # One captured promise, including its value; no poll/evaluate gap.
            # 35s bounds the existing 15s lock + 15s HTTP budgets without
            # changing session timeouts. Navigation must fail this observation.
            return page.evaluate("__gceBrowserFixture.wait(35000)")
        except Exception:
            self.diagnostics()
            raise

    def note(self, page, event, data):
        events = self.page_events.get(page)
        if events is not None:
            events.append({"event": event, **data})
            del events[:-16]

    def diagnostics(self):
        tabs = []
        for page in (self.a, self.b):
            try:
                state = page.evaluate("""() => {
                    const state=__gceBrowserFixture.snapshot();
                    const status=window.s?.read()?.status;
                    return {...state,sessionStatus:['ready','refreshing'].includes(status)?status:'missing_or_other'};
                }""")
            except Exception:
                state = {"state": "unavailable"}
            tabs.append({"location": safe_location(page.url), "events": self.page_events[page], "execution": state})
        print("browser fixture diagnostics: " + json.dumps({"tabs": tabs,
            "refresh_requests": len(self.backend.refreshes), "protected_statuses": self.backend.protected_statuses,
            "hold_timed_out": self.backend.hold_timed_out}), file=sys.stderr)

    def wait_for_refresh_contenders(self):
        self.b.wait_for_function("""async () => {
            const state=await navigator.locks.query();
            return state.held.filter(l=>l.name==='gce.session.v2').length===1 &&
                state.pending.filter(l=>l.name==='gce.session.v2').length===1;
        }""", timeout=5000)

    def test_two_tabs_refresh_once(self):
        # Success exercises the shipped 15s budget. The 700ms timeout is only
        # for explicit timeout tests below, not host/browser synchronization.
        self.backend.mode = "hold"
        try:
            self.start(self.a)
            self.assertTrue(self.backend.entered.wait(3))
            self.start(self.b)
            # Prove two real contenders before releasing the first HTTP reply.
            self.wait_for_refresh_contenders()
            self.backend.release.set()
            one, two = self.result(self.a), self.result(self.b)
            self.assertTrue(one.get("ok"))
            self.assertTrue(two.get("ok"), "second refresh failed")
            self.assertTrue(one == two, "refresh results differ")
            self.assertEqual(len(self.backend.refreshes), 1)
            self.assertTrue(self.a.evaluate("s.read()") == self.b.evaluate("s.read()"), "stored sessions differ")
        except Exception:
            self.diagnostics()
            raise
        finally:
            self.backend.release.set()

    def test_new_page_loads_credentials_outside_local_storage(self):
        for page in (self.a, self.b):
            self.assertTrue(page.evaluate("() => s.read().access === old.access"))
            self.assertFalse(page.evaluate("""() =>
                Object.values(localStorage).some(value => value.includes(old.access) || value.includes(old.refresh))
            """))
        self.b.reload()
        self.assertTrue(self.b.evaluate("async () => { await s.load(); return s.read()?.status === 'ready'; }"))
        self.assertEqual(self.backend.refreshes, [])

    def test_two_expired_access_requests_through_shipped_app(self):
        self.backend.expired_access = self.a.evaluate("s.read().access")
        self.backend.mode = "hold"
        try:
            # Both app instances must exist before either starts a request.
            for page in (self.a, self.b):
                page.add_script_tag(url=f"http://127.0.0.1:{self.server.server_port}/app.js")
                self.assertEqual(page.evaluate("async () => { await session.load(); return session.read()?.status; }"), "ready")
            for page in (self.a, self.b):
                state = page.evaluate("__gceBrowserFixture.start(() => fetchWithAuth('/protected').then(r=>({status:r.status})))")
                self.note(page, "started", state)
            self.assertTrue(self.backend.entered.wait(3))
            self.wait_for_refresh_contenders()
            self.backend.release.set()
            self.assertEqual(self.result(self.a), {"status": 200})
            self.assertEqual(self.result(self.b), {"status": 200})
            self.assertEqual(len(self.backend.refreshes), 1)
            self.assertCountEqual(self.backend.protected_statuses, [401, 401, 200, 200])
            for page in (self.a, self.b):
                self.assertEqual(safe_location(page.url)["path"], "/")
                self.assertEqual(page.evaluate("async () => { await session.load(); return session.read()?.status; }"), "ready")
                self.assertFalse(any(e["event"] == "js_exception" for e in self.page_events[page]))
        except Exception:
            self.diagnostics()
            raise
        finally:
            self.backend.release.set()

    def test_logout_during_refresh_cannot_resurrect(self):
        self.backend.mode = "hold"
        self.start(self.a)
        self.assertTrue(self.backend.entered.wait(3))
        self.b.evaluate("void s.logout()")
        self.assertIsNone(self.a.evaluate("s.read()"))
        self.backend.release.set()
        self.assertEqual(self.result(self.a)["error"], "signin_required")
        self.assertIsNone(self.b.evaluate("s.read()"))
        self.b.wait_for_function("events.includes('gce.session.epoch')")

    def test_closed_tab_does_not_retry_old_refresh(self):
        self.backend.mode = "hold"
        self.start(self.a)
        self.assertTrue(self.backend.entered.wait(3))
        self.a.close()
        self.start(self.b)
        self.assertEqual(self.result(self.b)["error"], "signin_required")
        self.assertEqual(len(self.backend.refreshes), 1)
        self.assertIsNone(self.b.evaluate("s.read()"))

    def test_timeout_and_network_failure_require_new_login(self):
        self.a.evaluate("window.s=CloudSession.create({timeout:700})")
        for mode in ("timeout", "drop"):
            with self.subTest(mode=mode):
                self.a.evaluate("s.login({email:'alice',password:'test'})")
                self.a.evaluate("old=s.read()")
                self.backend.mode = mode
                before = len(self.backend.refreshes)
                self.start(self.a)
                self.assertEqual(self.result(self.a)["error"], "signin_required")
                self.assertIsNone(self.a.evaluate("s.read()"))
                self.start(self.a)
                self.assertEqual(self.result(self.a)["error"], "session_changed")
                self.assertEqual(len(self.backend.refreshes), before + 1)
                self.backend.release.set()
                self.backend.mode = "ok"
                self.a.evaluate("s.login({email:'alice',password:'test'}); ")
                self.a.evaluate("old=s.read()")
                self.start(self.a)
                self.assertTrue(self.result(self.a)["ok"])
                self.backend.release.clear()

    def test_lock_timeout_can_retry_without_using_token(self):
        self.b.evaluate("window.s=CloudSession.create({timeout:700})")
        self.a.evaluate("window.releaseLock=null; void navigator.locks.request('gce.session.v2',()=>new Promise(r=>releaseLock=r));")
        self.a.wait_for_function("releaseLock!==null")
        self.start(self.b)
        self.assertEqual(self.result(self.b)["error"], "session_busy")
        self.assertEqual(len(self.backend.refreshes), 0)
        self.a.evaluate("releaseLock()")
        self.start(self.b)
        self.assertTrue(self.result(self.b)["ok"])

    def test_account_switch_never_retries_with_other_account(self):
        self.backend.mode = "hold"
        self.start(self.a)
        self.assertTrue(self.backend.entered.wait(3))
        self.b.evaluate("void s.logout(); window.logged=null; s.login({email:'bob',password:'test'}).then(v=>logged=v); void 0;")
        self.backend.release.set()
        self.assertEqual(self.result(self.a)["error"], "signin_required")
        self.b.wait_for_function("logged!==null")
        self.assertTrue(self.b.evaluate("s.read().access.startsWith('bob:')"))
        self.start(self.a)  # Old Alice request must never retry under Bob.
        self.assertEqual(self.result(self.a)["error"], "session_changed")
        self.assertTrue(self.b.evaluate("s.read().access.startsWith('bob:')"))
        self.assertEqual(len(self.backend.refreshes), 1)

    def test_late_login_does_not_undo_logout(self):
        self.backend.mode = "login_hold"
        self.a.evaluate("window.logged=null;s.login({email:'bob',password:'test'}).then(()=>logged='ok').catch(e=>logged=e.code); void 0;")
        self.assertTrue(self.backend.entered.wait(3))
        self.b.evaluate("void s.logout()")
        self.backend.release.set()
        self.a.wait_for_function("logged!==null")
        self.assertEqual(self.a.evaluate("logged"), "session_changed")
        self.assertIsNone(self.b.evaluate("s.read()"))

    def test_no_web_locks_fails_closed(self):
        self.a.evaluate("window.s=CloudSession.create({locks:null});")
        self.a.evaluate("s.login({email:'alice',password:'test'})")
        self.a.evaluate("old=s.read()")
        self.start(self.a)
        self.assertEqual(self.result(self.a)["error"], "refresh_unavailable")
        self.assertEqual(self.backend.refreshes, [])

    def test_http_dev_origin_without_secure_context(self):
        page = self.context.new_page()
        page.goto(f"http://b4.test:{self.server.server_port}/")
        self.assertFalse(page.evaluate("isSecureContext"))
        self.assertEqual(page.evaluate("typeof navigator.locks"), "undefined")
        self.assertTrue(page.evaluate("s.login({email:'dev',password:'test'}).then(v=>v.ok)"))
        page.evaluate("old=s.read()")
        self.start(page)
        self.assertEqual(self.result(page)["error"], "refresh_unavailable")

    def test_shipped_app_parses_and_logout_storage_event(self):
        errors = []
        self.a.on("pageerror", lambda error: errors.append(str(error)))
        self.a.add_script_tag(url=f"http://127.0.0.1:{self.server.server_port}/app.js")
        self.assertTrue(self.a.evaluate("async () => { await session.load(); observedEpoch=session.read()?.epoch; return !!session.read(); }"))
        with self.a.expect_event("framenavigated", predicate=lambda frame: frame == self.a.main_frame):
            self.b.evaluate("s.logout()")
        self.a.wait_for_load_state("load")
        # The shipped handler reloads the document on an epoch change. The
        # fixture has no protected route bootstrap to redirect it to sign-in.
        self.assertIsNone(self.a.evaluate("async () => { await s.load(); return s.read() ?? null; }"))
        self.assertEqual(errors, [])


if __name__ == "__main__":
    unittest.main(verbosity=2)
