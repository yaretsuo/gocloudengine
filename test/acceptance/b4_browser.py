#!/usr/bin/env python3
"""Real two-page Chromium tests of shipped session.js against controlled HTTP.
Run: python -m pip install playwright; python test/acceptance/b4_browser.py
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

from playwright.sync_api import sync_playwright

ROOT = Path(__file__).resolve().parents[2]


class Backend:
    def __init__(self):
        self.mode = "ok"
        self.entered = threading.Event()
        self.release = threading.Event()
        self.refreshes = []
        self.serial = 0
        self.logouts = []
        self.expired_access = ""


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
                backend.release.wait(10)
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


class B4Browser(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.playwright = sync_playwright().start()
        cls.browser = cls.playwright.chromium.launch(executable_path=os.environ.get("CHROMIUM_PATH", "/usr/bin/chromium"), headless=True, args=["--host-resolver-rules=MAP b4.test 127.0.0.1", "--no-proxy-server"])

    @classmethod
    def tearDownClass(cls):
        cls.browser.close()
        cls.playwright.stop()

    def setUp(self):
        self.backend = Backend()
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        self.server.backend = self.backend
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.context = self.browser.new_context()
        self.a, self.b = self.context.new_page(), self.context.new_page()
        for page in (self.a, self.b):
            page.goto(f"http://127.0.0.1:{self.server.server_port}/")
        self.a.evaluate("s.login({email:'alice',password:'test'})")
        for page in (self.a, self.b):
            page.evaluate("window.old=s.read()")

    def tearDown(self):
        self.backend.release.set()
        self.context.close()
        self.server.shutdown()
        self.server.server_close()

    def start(self, page):
        page.evaluate("window.result=null; s.refresh(old).then(v=>result={ok:true,access:v.access}).catch(e=>result={error:e.code}); void 0;")

    def result(self, page):
        page.wait_for_function("window.result!==null")
        return page.evaluate("result")

    def test_two_tabs_refresh_once(self):
        # Success exercises the shipped 15s budget. The 700ms timeout is only
        # for explicit timeout tests below, not host/browser synchronization.
        for page in (self.a, self.b):
            page.evaluate("""window.refreshTrace=[];
                const note=(event,value)=>{
                    let state=null;
                    try { state=JSON.parse(value); } catch {}
                    refreshTrace.push({event,ms:performance.now(),status:state?.status??null,
                        epochMatches:!!state && state.epoch===localStorage.getItem('gce.session.epoch'),
                        accessChanged:!!state && state.access!==old.access});
                };
                window.s=CloudSession.create({storage:{
                    getItem(k){const v=localStorage.getItem(k);if(k==='gce.session.v2')note('read',v);return v;},
                    setItem(k,v){localStorage.setItem(k,v);if(k==='gce.session.v2')note('write',v);},
                    removeItem(k){localStorage.removeItem(k);}
                }});""")
        self.backend.mode = "hold"
        try:
            self.start(self.a)
            self.assertTrue(self.backend.entered.wait(3))
            self.start(self.b)
            # Prove two real contenders before releasing the first HTTP reply.
            self.b.wait_for_function("""async () => {
                const state=await navigator.locks.query();
                return state.held.filter(l=>l.name==='gce.session.v2').length===1 &&
                    state.pending.filter(l=>l.name==='gce.session.v2').length===1;
            }""", timeout=5000)
            self.backend.release.set()
            one, two = self.result(self.a), self.result(self.b)
            self.assertTrue(one.get("ok"))
            self.assertEqual(one, two)
            self.assertEqual(len(self.backend.refreshes), 1)
            self.assertEqual(self.a.evaluate("s.read()"), self.b.evaluate("s.read()"))
        except Exception:
            # Only status/relative timing/identity comparisons, never tokens.
            tabs=[]
            for page in (self.a,self.b):
                try:
                    tabs.append(page.evaluate("refreshTrace.slice(-24)"))
                except Exception:
                    tabs.append({"trace":"unavailable"})
            print("refresh fixture diagnostics: "+json.dumps({
                "requests":len(self.backend.refreshes),
                "tabs":tabs,
            }), file=sys.stderr)
            raise
        finally:
            self.backend.release.set()

    def test_two_expired_access_requests_through_shipped_app(self):
        self.backend.expired_access = self.a.evaluate("s.read().access")
        self.backend.mode = "hold"
        for page in (self.a, self.b):
            page.add_script_tag(url=f"http://127.0.0.1:{self.server.server_port}/app.js")
            page.evaluate("window.result=null; void fetchWithAuth('/protected').then(r=>result={status:r.status});")
        self.assertTrue(self.backend.entered.wait(3))
        self.backend.release.set()
        self.assertEqual(self.result(self.a), {"status": 200})
        self.assertEqual(self.result(self.b), {"status": 200})
        self.assertEqual(len(self.backend.refreshes), 1)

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
        self.b.evaluate("s.logout()")
        self.a.wait_for_url("**/login")
        self.assertEqual(errors, [])


if __name__ == "__main__":
    unittest.main(verbosity=2)
