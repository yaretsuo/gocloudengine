#!/usr/bin/env python3
"""Beta 7 transfer and directory behavior against the built app and isolated PostgreSQL."""
import base64
from contextlib import contextmanager
import hashlib
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import struct
import threading
import time
import unittest
from urllib.parse import urlsplit

from playwright.sync_api import expect

from b7_e2e import BackendFixture, fill_login_email, small_pdf, totp

ENGINE = os.environ.get("GCE_BETA7_BROWSER", "chromium")
THUMBNAIL = base64.b64decode(
    "/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAAgGBgcGBQgHBwcJCQgKDBQNDAsLDBkSEw8UHRofHh0aHBwgJC4nICIsIxwcKDcpLDAx"
    "NDQ0Hyc5PTgyPC4zNDL/2wBDAQkJCQwLDBgNDRgyIRwhMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIy"
    "MjIyMjIyMjL/wAARCAAoACgDASIAAhEBAxEB/8QAFQABAQAAAAAAAAAAAAAAAAAAAAX/xAAUEAEAAAAAAAAAAAAAAAAAAAAA/8QA"
    "FgEBAQEAAAAAAAAAAAAAAAAAAAQH/8QAFBEBAAAAAAAAAAAAAAAAAAAAAP/aAAwDAQACEQMRAD8AjANARgAAAAAAAAAAAAAAAP/Z"
)


def image_with_thumbnail():
    tiff = b"II" + struct.pack("<HIHI", 42, 8, 0, 14)
    tiff += struct.pack("<HHHIIHHIII", 2, 0x0201, 4, 1, 44, 0x0202, 4, 1, len(THUMBNAIL), 0)
    exif = b"Exif\0\0" + tiff + THUMBNAIL
    pad = b"\0" * 65300
    return (THUMBNAIL[:2] + b"\xff\xe1" + struct.pack(">H", len(exif) + 2) + exif
            + b"\xff\xe2" + struct.pack(">H", len(pad) + 2) + pad + THUMBNAIL[2:])


@contextmanager
def gated_receipt(upstream, *, drop_response=False, truncated_rejection=None):
    target = urlsplit(upstream)
    assert target.scheme == "http" and target.hostname == "127.0.0.1"
    received, release = threading.Event(), threading.Event()
    outcome = []
    hop = {"connection", "transfer-encoding", "host", "content-length"}

    class Proxy(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def forward(self):
            length = int(self.headers.get("Content-Length", "0"))
            if not 0 <= length <= 1024 * 1024 or self.headers.get("Transfer-Encoding"):
                self.send_error(400)
                return
            body = self.rfile.read(length) if length else None
            is_upload = self.command == "PUT" and "/parts/" in urlsplit(self.path).path
            if is_upload and truncated_rejection:
                status, code = truncated_rejection
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", "64")
                self.send_header("X-Upload-Error-Code", code)
                self.end_headers()
                self.wfile.write(b"{")
                self.wfile.flush()
                received.set()
                release.wait(25)
                return
            headers = {key: value for key, value in self.headers.items() if key.lower() not in hop}
            conn = http.client.HTTPConnection(target.hostname, target.port, timeout=15)
            try:
                conn.request(self.command, self.path, body, headers)
                with conn.getresponse() as response:
                    output = response.read()
                    if is_upload:
                        outcome.append((response.status, length))
                        received.set()
                        if not release.wait(25):
                            return
                        if drop_response:
                            return
                    self.send_response(response.status)
                    for key, value in response.getheaders():
                        if key.lower() not in hop:
                            self.send_header(key, value)
                    self.send_header("Content-Length", str(len(output)))
                    self.end_headers()
                    if self.command != "HEAD":
                        self.wfile.write(output)
            except (BrokenPipeError, ConnectionResetError):
                return
            finally:
                conn.close()

        do_GET = do_HEAD = do_POST = do_PUT = do_DELETE = forward

    with ThreadingHTTPServer(("127.0.0.1", 0), Proxy) as server:
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            yield f"http://127.0.0.1:{server.server_port}", received, release, outcome
        finally:
            release.set()
            server.shutdown()
            thread.join()


class Beta7(BackendFixture):
    access_token_ttl = "15m"
    max_upload_bytes = "4194304"
    chunk_bytes = "1048576"

    @classmethod
    def launch_browser(cls):
        if ENGINE not in ("chromium", "firefox"):
            raise ValueError("GCE_BETA7_BROWSER must select chromium or firefox")
        options = {"executable_path": os.environ.get("CHROMIUM_PATH")} if ENGINE == "chromium" else {}
        return getattr(cls.playwright, ENGINE).launch(**options)

    def setUp(self):
        super().setUp()
        self.login()
        self.token = self.page.evaluate("session.read().access")

    def folder(self, name, parent=None):
        status, body = self.request("/api/v1/folders", token=self.token, method="POST",
                                    data={"name": name, "parent_id": parent})
        self.assertEqual(status, 201)
        return json.loads(body)["id"]

    def upload(self, name, body=b"beta7\n", mime="text/plain"):
        self.page.locator("#file-input").set_input_files({"name": name, "buffer": body, "mimeType": mime})
        expect(self.page.locator("#upload-summary")).to_contain_text("1 of 1 uploaded")
        self.page.locator("#upload-dismiss").click()

    def capture(self, name, page=None):
        destination = os.environ.get("GCE_BETA7_FIX_SCREENSHOTS")
        if destination:
            output = Path(destination)
            output.mkdir(parents=True, exist_ok=True)
            (page or self.page).screenshot(path=output / f"{name}.png", animations="disabled")

    def test_minimal_login_and_totp(self):
        with self.browser.new_context() as context:
            page = context.new_page()
            page.set_viewport_size({"width": 1440, "height": 900})
            page.goto(self.url + "/login")
            expect(page.get_by_role("heading", name="Sign in")).to_be_visible()
            expect(page.locator("#email")).to_have_attribute("autocomplete", "username")
            expect(page.locator("#password")).to_have_attribute("autocomplete", "current-password")
            self.capture("login-desktop-light", page)
            page.set_viewport_size({"width": 390, "height": 844})
            page.locator("#theme-toggle").click()
            expect(page.locator("html")).to_have_class("dark")
            page.reload()
            expect(page.locator("html")).to_have_class("dark")
            self.capture("login-mobile-dark", page)
            fill_login_email(page, self.email)
            page.locator("#password").fill("invalid-fixture-password")
            page.locator("#login-submit").click()
            expect(page.get_by_role("alert")).to_be_visible()

            otp = {"password": self.password}
            status, body = self.request("/api/v1/auth/otp/setup", token=self.token, method="POST", data=otp)
            self.assertEqual(status, 200, body)
            secret = json.loads(body)["otp_secret"]
            status, body = self.request("/api/v1/auth/otp/confirm", token=self.token, method="POST",
                                        data={"code": totp(secret, int(time.time()) // 30 - 1)})
            self.assertEqual(status, 200, body)
            page.locator("#password").fill(self.password)
            page.locator("#login-submit").click()
            field = page.locator("#totp")
            expect(page.get_by_role("heading", name="Two-factor authentication")).to_be_visible()
            expect(field).to_be_focused()
            expect(field).to_have_attribute("autocomplete", "one-time-code")
            self.capture("totp-mobile-dark", page)
            page.set_viewport_size({"width": 1440, "height": 900})
            page.locator("#theme-toggle").click()
            self.capture("totp-desktop-light", page)
            page.set_viewport_size({"width": 320, "height": 640})
            self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))
            field.fill(totp(secret, int(time.time()) // 30))
            field.press("Enter")
            page.wait_for_url(self.url + "/files")

    def test_upload_size_boundaries_and_server_errors(self):
        page = self.page
        parts = []
        page.on("request", lambda req: parts.append(req.url) if
                req.method == "PUT" and "/parts/" in req.url else None)
        limit = int(self.max_upload_bytes)
        sizes = [limit - 1, limit + 1, limit]
        page.locator("#file-input").set_input_files([
            {"name": f"{size}.bin", "buffer": b"m" * size, "mimeType": "application/octet-stream"} for size in sizes
        ])
        rows = page.locator(".upload-result")
        expect(rows).to_have_text(["Uploaded", "The file exceeds the server's upload limit.", "Uploaded"])
        expect(page.locator("#upload-summary")).to_contain_text("2 of 3 uploaded")
        self.assertEqual(len(parts), 8)
        status, body = self.request("/api/v1/files", token=self.token)
        self.assertEqual(status, 200)
        actual = {item["size"]: item["sha256"] for item in json.loads(body)["items"]}
        self.assertEqual(actual, {size: hashlib.sha256(b"m" * size).hexdigest() for size in (limit - 1, limit)})
        page.locator("#upload-dismiss").click()
        for status, code, label in [
            (413, "quota_exceeded", "The account does not have enough quota for this file."),
            (503, "resource_staging", "The server does not have enough staging capacity for this file."),
            (503, "upload_capacity", "The server's upload journal is full."),
        ]:
            def refuse(route):
                if route.request.method == "POST":
                    route.fulfill(status=status, headers={"X-Upload-Error-Code": code}, body="")
                else:
                    route.continue_()
            pattern = "**/api/v1/upload-sessions"
            page.route(pattern, refuse)
            try:
                page.locator("#file-input").set_input_files({"name": "refused.txt", "buffer": b"a", "mimeType": "text/plain"})
                expect(rows).to_have_text(label)
                page.locator("#upload-dismiss").click()
            finally:
                page.unroute(pattern, refuse)
        self.assertEqual(len(parts), 8)

    def test_lost_part_response_is_resolved_without_retransmitting(self):
        with gated_receipt(self.url, drop_response=True) as (origin, received, release, outcome):
            page = self.page
            page.goto(origin + "/login")
            self.login(origin=origin)
            page.locator("#file-input").set_input_files({"name": "received.txt", "buffer": b"payload", "mimeType": "text/plain"})
            self.assertTrue(received.wait(15))
            expect(page.locator(".upload-result")).to_have_text("Awaiting server confirmation")
            release.set()
            expect(page.locator(".upload-result")).to_have_text("Uploaded")
            expect(page.locator("#file-count")).to_have_text("1")
            self.assertEqual([status for status, _ in outcome], [200])

    def test_pause_f5_wrong_file_and_resume(self):
        page = self.page
        part = b"p" * (1 << 20)
        payload = part + b"f" * (512 << 10)
        original = {"name": "project-archive.bin", "buffer": payload, "mimeType": "application/octet-stream"}
        pending = []
        pattern = "**/parts/1048576"
        page.route(pattern, lambda route: pending.append(route))
        page.set_viewport_size({"width": 1440, "height": 900})
        page.locator("#file-input").set_input_files(original)
        page.wait_for_function("() => document.querySelector('.transfer-measure').title.startsWith('1,048,576 of')")
        row = page.locator(".transfer-row")
        row.get_by_role("button", name="Pause", exact=True).click()
        expect(row.locator(".upload-result")).to_have_text("Paused")
        self.capture("transfers-paused-desktop-light")
        expect(page.locator("#storage-quota")).to_have_text("No storage limit")
        usage = page.locator("#sidebar .storage-bar")
        expect(usage).to_have_count(1)
        expect(usage).to_be_hidden()
        self.assertFalse(page.evaluate("Object.keys(localStorage).some(k => k === 'gce.session.v2' || k.includes('token'))"))
        self.assertEqual(self.sql("SELECT count(*) FROM files WHERE owner_id='"+self.owner+"'"), "0")
        for route in pending:
            route.abort()
        page.unroute(pattern)
        page.reload()
        expect(row.locator(".upload-result")).to_contain_text("select the original file")
        expect(row.locator(".upload-result")).to_contain_text("SHA-256")
        writes = []
        page.on("request", lambda r: writes.append(r.url) if "/parts/" in r.url or r.url.endswith("/finalize") else None)
        page.set_viewport_size({"width": 390, "height": 844})
        page.emulate_media(reduced_motion="reduce")
        page.locator("#theme-toggle").click()
        expect(page.locator("html")).to_have_class("dark")
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth <= innerWidth"))
        self.capture("transfers-resume-mobile-dark")
        with page.expect_file_chooser() as picker:
            row.get_by_role("button", name="Resume", exact=True).click()
        picker.value.set_files({**original, "buffer": b"q" * len(payload)})
        expect(row.locator(".upload-result")).to_have_text("The selected file differs from the bytes already saved.")
        self.assertEqual(writes, [])
        with page.expect_file_chooser() as picker:
            row.get_by_role("button", name="Resume", exact=True).click()
        picker.value.set_files(original)
        expect(row.locator(".upload-result")).to_have_text("Uploaded")
        self.assertTrue(writes[0].endswith("/parts/1048576"))
        self.assertEqual(self.sql("SELECT encode(sha256,'hex') FROM files WHERE owner_id='"+self.owner+"'"), hashlib.sha256(payload).hexdigest())

    def test_offline_transfer_reconnects_to_the_same_session(self):
        page = self.page

        def disconnect(route):
            self.context.set_offline(True)
            route.abort("internetdisconnected")

        page.route("**/parts/1048576", disconnect, times=1)
        payload = b"r" * ((1 << 20) + 71)
        page.locator("#file-input").set_input_files({"name": "reconnect.bin", "buffer": payload, "mimeType": "application/octet-stream"})
        expect(page.locator(".upload-result")).to_have_text("Reconnecting…")
        original = self.sql("SELECT id FROM upload_operations WHERE owner_id='"+self.owner+"' AND confirmed_bytes=1048576")
        self.assertTrue(original)
        self.context.set_offline(False)
        expect(page.locator(".upload-result")).to_have_text("Uploaded")
        self.assertEqual(self.sql("SELECT id FROM upload_operations WHERE owner_id='"+self.owner+"'"), original)
        self.assertEqual(self.sql("SELECT encode(sha256,'hex') FROM files WHERE owner_id='"+self.owner+"'"), hashlib.sha256(payload).hexdigest())

    def test_cancel_during_part(self):
        page = self.page
        pending = []
        page.route("**/parts/0", lambda route: pending.append(route))
        page.locator("#file-input").set_input_files({"name": "cancelled.bin", "buffer": b"cancel", "mimeType": "application/octet-stream"})
        row = page.locator(".transfer-row")
        expect(row.locator(".upload-result")).to_have_text("Uploading…")
        row.get_by_role("button", name="Cancel", exact=True).click()
        expect(row.locator(".upload-result")).to_have_text("Cancelled")
        self.assertEqual(self.sql("SELECT state FROM upload_operations WHERE owner_id='"+self.owner+"'"), "aborted")
        self.assertEqual(self.sql("SELECT count(*) FROM files WHERE owner_id='"+self.owner+"'"), "0")
        for route in pending:
            route.abort()

    def test_search_distinguishes_existing_duplicate_paths(self):
        parent = self.folder("asd123")
        self.sql(f"""
            INSERT INTO files (owner_id,folder_id,name,mime,size,sha256,storage_key)
            SELECT '{self.owner}','{parent}','tux.png','image/png',size,
                   decode(repeat('00',32),'hex'),gen_random_uuid()::text
            FROM (VALUES (1024),(3072)) as fixture(size)
        """)
        page = self.page
        page.set_viewport_size({"width": 1440, "height": 900})
        page.get_by_role("searchbox").fill("tux")
        rows = page.locator("#catalog-results li")
        expect(page.locator("#search-count")).to_have_text("2 results")
        expect(rows.filter(has_text="Image · 1 KiB")).to_contain_text("/asd123/tux.png")
        expect(rows.filter(has_text="Image · 3 KiB")).to_contain_text("/asd123/tux.png")
        expect(page.locator("#catalog-results use[href$='#image']")).to_have_count(2)
        ids = rows.locator("button[data-object-path]").evaluate_all("(nodes) => nodes.map(n => n.getAttribute('aria-label'))")
        self.assertTrue(all("file ID" in label for label in ids))
        self.assertEqual(len(set(ids)), 2)
        self.capture("search-desktop-light")
        rows.first.get_by_role("button", name="Open containing folder for tux.png").click()
        page.wait_for_url(f"{self.url}/folders/{parent}")
        expect(page.get_by_role("heading", name="asd123")).to_be_visible()
        page.go_back()
        expect(rows).to_have_count(2)

    def test_permanent_trash_mobile_and_restart(self):
        page = self.page
        for name in ("handoff.txt", "review-notes.txt", "scratch.txt", "obsolete.txt"):
            self.upload(name)
        _, body = self.request("/api/v1/files", token=self.token)
        items = {item["name"]: item["id"] for item in json.loads(body)["items"]}
        for file in items.values():
            self.assertEqual(self.request(f"/api/v1/files/{file}", token=self.token, method="DELETE")[0], 204)
        target = items["handoff.txt"]
        key = self.sql(f"SELECT storage_key FROM files WHERE id='{target}'")
        blob_dir = (self.temp / "storage" / "objects" / key).parent
        page.set_viewport_size({"width": 1440, "height": 900})
        page.goto(self.url + "/trash")
        action = page.get_by_role("button", name="Delete permanently: handoff.txt", exact=True)
        action.press("Enter")
        expect(page.get_by_role("button", name="Cancel", exact=True)).to_be_focused()
        page.keyboard.press("Escape")
        expect(action).to_be_focused()
        mode = blob_dir.stat().st_mode & 0o777
        blob_dir.chmod(0o500)   # Keep the isolated fixture pending until the server restarts.
        try:
            action.press("Enter")
            page.locator("#trash-confirm").click()
            expect(page.get_by_text("Cleaning up", exact=True)).to_be_visible()
            self.capture("trash-cleanup-desktop-light")
            self.server.terminate()
            self.server.wait(timeout=40)
            self.assertEqual(self.sql(f"SELECT purge_started FROM files WHERE id='{target}'"), "t")
        finally:
            blob_dir.chmod(mode)
        self.restart_server()
        page.reload()
        expect(page.get_by_text("handoff.txt", exact=True)).to_have_count(0)
        expect(page.locator("#catalog-results li")).to_have_count(3)
        page.set_viewport_size({"width": 390, "height": 844})
        page.locator("#theme-toggle").click()
        page.get_by_role("button", name="Select loaded").click()
        page.get_by_role("checkbox", name="Select obsolete.txt", exact=True).uncheck()
        expect(page.get_by_role("button", name="Delete permanently (2)", exact=True)).to_be_visible()
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))
        self.capture("trash-mobile-dark")
        page.get_by_role("button", name="Delete permanently (2)", exact=True).press("Enter")
        page.locator("#trash-confirm").click()
        expect(page.locator("#catalog-results li")).to_have_count(1)
        page.get_by_role("button", name="Empty Trash", exact=True).click()
        expect(page.get_by_role("dialog", name="Empty Trash?")).to_be_visible()
        page.locator("#trash-confirm").click()
        expect(page.get_by_text("Trash is empty.", exact=True)).to_be_visible()
        expect(page.locator("#storage-detail")).to_contain_text("0 B used", timeout=12000)
        self.assertEqual(json.loads(self.request("/api/v1/me", token=self.token)[1])["used_bytes"], 0)

    def test_list_touch_and_long_names(self):
        name = "Review-" + "long-name-" * 19 + ".txt"
        self.upload(name)
        context = self.browser.new_context(storage_state=self.context.storage_state(indexed_db=True), has_touch=True,
                                           viewport={"width": 320, "height": 640}, reduced_motion="reduce")
        self.addCleanup(context.close)
        page = context.new_page()
        page.goto(self.url + "/files")
        button = page.get_by_role("button", name="Preview " + name, exact=True)
        expect(button).to_be_visible()
        expect(button).to_have_attribute("title", name)
        expect(page.get_by_role("button", name="List view")).to_have_attribute("aria-pressed", "false")
        page.get_by_role("button", name="List view").tap()
        expect(page.locator("#file-list .file-date")).to_be_visible()
        page.reload()
        expect(page.get_by_role("button", name="List view")).to_have_attribute("aria-pressed", "true")
        expect(button).to_be_visible()
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth <= innerWidth"))
        for control in ("#sidebar-toggle", "#theme-toggle", "#view-toggle", "#selection-toggle",
                        ".directory-header [data-directory-action=upload]", ".file-card-actions"):
            hit = page.locator(control).bounding_box()
            self.assertGreaterEqual(min(hit["width"], hit["height"]), 44, control)
        page.get_by_role("button", name="Select items").tap()
        button.tap()
        expect(page.locator("#selection-count")).to_have_text("1 selected")
        expect(button).to_have_attribute("aria-pressed", "true")
        page.keyboard.press("Escape")
        expect(page.locator("#selection-bar")).to_be_hidden()
        page.locator("#directory-heading").focus()
        page.keyboard.press("/")
        expect(page.locator("#global-search")).to_be_focused()

    def test_batch_partial_move_rename_and_delete(self):
        source_folder = self.folder("Conflict")
        destination = self.folder("Destination")
        self.folder("Conflict", destination)
        self.upload("move.txt")
        self.upload("stay.txt")
        page = self.page
        page.reload()
        folder = page.locator("#folder-list").get_by_role("button", name="Conflict", exact=True)
        file = page.get_by_role("button", name="Preview move.txt", exact=True)
        folder.click(modifiers=["Control"])
        file.click(modifiers=["Control"])
        expect(page.locator("#selection-count")).to_have_text("2 selected")
        page.locator("#selection-move").click()
        page.locator("#move-list").get_by_role("button", name="Destination", exact=True).click()
        page.locator("#item-submit").click()
        expect(page.locator("#item-error")).to_contain_text("1 of 2 moved · 1 failed")
        expect(page.locator("#item-error")).to_contain_text("Conflict")
        expect(page.locator("#item-submit")).to_be_disabled()
        page.locator("#item-cancel").click()
        expect(file).to_have_count(0)
        expect(page.locator("#selection-count")).to_have_text("1 selected")
        folder.press("F2")
        page.locator("#rename-name").fill("Renamed")
        page.locator("#item-submit").click()
        expect(page.get_by_role("button", name="Renamed", exact=True)).to_be_visible()
        self.assertEqual(self.request(f"/api/v1/folders/{source_folder}/path", token=self.token)[0], 200)

        page.get_by_role("button", name="Select items").click()
        origin = page.get_by_role("button", name="Destination", exact=True)
        origin.click(modifiers=["Control"])
        stay = page.get_by_role("button", name="Preview stay.txt", exact=True)
        stay.click(modifiers=["Shift"])
        expect(page.locator("#selection-count")).to_have_text("3 selected")
        stay.press("Control+a")
        expect(page.locator("#selection-count")).to_have_text("3 selected")
        stay.press("Delete")
        expect(page.get_by_role("heading", name="Move 3 items to Trash?")).to_be_visible()
        page.keyboard.press("Escape")
        expect(page.locator("#selection-count")).to_have_text("3 selected")
        stay.press("Delete")
        page.locator("#item-submit").click()
        expect(page.locator("#directory-empty")).to_be_visible()
        expect(page.locator("#status")).to_have_text("3 of 3 sent to Trash")

    def test_pdf_cover_before_preview(self):
        requests = []
        self.page.on("request", lambda r: requests.append(r.headers.get("range"))
                     if r.url.endswith("/content") else None)
        data = small_pdf()
        self.upload("sample.pdf", data, "application/pdf")
        image = self.page.locator("#file-list .file-thumbnail")
        expect(image).to_be_visible(timeout=10000)
        self.assertTrue(image.evaluate("async i => {await i.decode(); return i.naturalWidth > 0 && i.naturalWidth <= 256}"))
        self.assertEqual(requests, [f"bytes=0-{len(data)-1}"])
        self.assertTrue(self.page.evaluate("!preview.active && !preview.retiring"))

    def test_thumbnail_only_reads_a_bounded_range(self):
        requests = []
        self.page.on("request", lambda req: requests.append(req.headers.get("range"))
                     if req.url.endswith("/content") else None)
        payload = image_with_thumbnail()
        self.assertGreater(len(payload), 65536)
        self.upload("camera.jpg", payload, "image/jpeg")
        image = self.page.locator(".file-thumbnail")
        expect(image).to_be_visible()
        self.page.wait_for_function("() => document.querySelector('.file-thumbnail').naturalWidth === 40")
        self.assertEqual(requests, ["bytes=0-65535"])
        url = image.get_attribute("src")
        # connect-src can reject fetch(blob:) even before revocation.
        self.page.evaluate("""url => {
            const revoke = URL.revokeObjectURL;
            window.previousReleases = 0;
            URL.revokeObjectURL = value => {
                if (value === url) { previousReleases++; }
                revoke(value);
            };
        }""", url)
        self.page.get_by_role("button", name="List view").click()
        expect(image).to_be_visible()
        self.assertLessEqual(image.bounding_box()["height"], 28)
        self.assertEqual(self.page.evaluate("previousReleases"), 1)
        self.assertNotEqual(image.get_attribute("src"), url)
        grid = self.page.get_by_role("button", name="Grid view")
        grid.click()
        expect(grid).to_have_attribute("aria-pressed", "true")
        expect(image).to_be_visible()
        self.assertEqual(requests, ["bytes=0-65535"])

    def test_upload_progress_is_distinct_from_commit_confirmation(self):
        with gated_receipt(self.url) as (origin, received, release, outcome):
            self.page.set_viewport_size({"width": 1440, "height": 900})
            self.page.goto(origin + "/login")
            self.login(origin=origin)
            cdp = self.context.new_cdp_session(self.page) if ENGINE == "chromium" else None
            if cdp:
                cdp.send("Network.emulateNetworkConditions", {
                    "offline": False, "latency": 10, "downloadThroughput": -1, "uploadThroughput": 131072,
                })
            try:
                self.page.locator("#file-input").set_input_files({
                    "name": "measured.bin", "buffer": b"m" * 768 * 1024, "mimeType": "application/octet-stream",
                })
                if cdp:
                    self.page.wait_for_function("""() => {
                        const percent = Number(document.querySelector(".transfer-bar")?.getAttribute("aria-valuenow"));
                        return percent > 0 && percent < 100;
                    }""")
                    expect(self.page.locator(".transfer-measure")).to_contain_text("/s")
                    expect(self.page.locator(".transfer-measure")).to_contain_text("left")
                self.assertTrue(received.wait(15), "the real backend did not confirm the part")
                status, request_bytes = outcome[0]
                self.assertEqual(status, 200)
                expect(self.page.locator(".upload-result")).to_have_text("Awaiting server confirmation")
                expect(self.page.get_by_role("progressbar", name="Transfer progress for measured.bin")).to_have_attribute("aria-valuenow", "100")
                expect(self.page.locator("#upload-summary")).to_contain_text("0 of 1 uploaded")
                expect(self.page.locator(".transfer-measure")).to_contain_text("100%")
                self.capture("transfers-desktop-light")
                self.page.get_by_role("button", name="Collapse transfers").click()
                self.assertTrue(self.page.locator("#upload-details").evaluate("el => el.inert"))
                release.set()
                expect(self.page.locator("#upload-summary")).to_contain_text("1 of 1 uploaded")
                self.page.get_by_role("button", name="Expand transfers").click()
                expect(self.page.locator(".upload-result")).to_have_text("Uploaded")
                count = f"{request_bytes:,}"
                measure = self.page.locator(".transfer-measure")
                expect(measure).to_have_attribute("title", f"{count} of {count} bytes confirmed")
                expect(measure).to_contain_text("768 KiB confirmed of 768 KiB")
                self.page.locator(".transfer-exact summary").press("Enter")
                expect(self.page.locator(".transfer-exact p")).to_have_text(f"{count} of {count} bytes confirmed")
                expect(self.page.locator(".transfer-exact p")).to_be_visible()
            finally:
                if cdp:
                    cdp.detach()


if __name__ == "__main__":
    unittest.main(verbosity=2)
