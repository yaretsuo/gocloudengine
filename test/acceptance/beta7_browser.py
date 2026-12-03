#!/usr/bin/env python3
"""Beta 7 transfer and directory behavior against the built app and isolated PostgreSQL."""
import base64
from contextlib import contextmanager
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
import struct
import threading
import unittest
from urllib.parse import urlsplit

from playwright.sync_api import expect

from b7_e2e import BackendFixture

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
def gated_receipt(upstream):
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
            headers = {key: value for key, value in self.headers.items() if key.lower() not in hop}
            conn = http.client.HTTPConnection(target.hostname, target.port, timeout=15)
            try:
                conn.request(self.command, self.path, body, headers)
                with conn.getresponse() as response:
                    output = response.read()
                    if self.command == "POST" and urlsplit(self.path).path == "/api/v1/files":
                        outcome.append((response.status, length))
                        received.set()
                        if not release.wait(25):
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

        do_GET = do_HEAD = do_POST = forward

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

    def test_list_touch_and_long_names(self):
        name = "Review-" + "long-name-" * 19 + ".txt"
        self.upload(name)
        context = self.browser.new_context(storage_state=self.context.storage_state(), has_touch=True,
                                           viewport={"width": 320, "height": 640}, reduced_motion="reduce")
        self.addCleanup(context.close)
        page = context.new_page()
        page.goto(self.url + "/files")
        button = page.get_by_role("button", name=name, exact=True)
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
        file = page.get_by_role("button", name="move.txt", exact=True)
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
        page.get_by_role("button", name="stay.txt", exact=True).click(modifiers=["Shift"])
        expect(page.locator("#selection-count")).to_have_text("3 selected")
        page.get_by_role("button", name="stay.txt", exact=True).press("Control+a")
        expect(page.locator("#selection-count")).to_have_text("3 selected")
        page.get_by_role("button", name="stay.txt", exact=True).press("Delete")
        expect(page.get_by_role("heading", name="Delete 3 items")).to_be_visible()
        page.keyboard.press("Escape")
        expect(page.locator("#selection-count")).to_have_text("3 selected")
        page.get_by_role("button", name="stay.txt", exact=True).press("Delete")
        page.locator("#item-submit").click()
        expect(page.locator("#directory-empty")).to_be_visible()
        expect(page.locator("#status")).to_have_text("3 of 3 sent to Trash")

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
        self.page.get_by_role("button", name="List view").click()
        expect(image).to_have_count(0)
        self.assertTrue(self.page.evaluate("url => fetch(url).then(()=>false,()=>true)", url))
        self.page.get_by_role("button", name="List view").click()
        expect(image).to_be_visible()
        self.assertEqual(requests, ["bytes=0-65535"])

    def test_upload_progress_is_distinct_from_commit_confirmation(self):
        with gated_receipt(self.url) as (origin, received, release, outcome):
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
                self.assertTrue(received.wait(15), "the real backend did not confirm the upload")
                status, request_bytes = outcome[0]
                self.assertEqual(status, 201)
                expect(self.page.locator(".upload-result")).to_have_text("Awaiting server confirmation")
                expect(self.page.get_by_role("progressbar", name="Bytes sent for measured.bin")).to_have_attribute("aria-valuenow", "100")
                expect(self.page.locator("#upload-summary")).to_contain_text("Uploading")
                self.page.get_by_role("button", name="Collapse transfers").click()
                self.assertTrue(self.page.locator("#upload-details").evaluate("el => el.inert"))
                release.set()
                expect(self.page.locator("#upload-summary")).to_contain_text("1 of 1 uploaded")
                self.page.get_by_role("button", name="Expand transfers").click()
                expect(self.page.locator(".upload-result")).to_have_text("Uploaded")
                count = f"{request_bytes:,}"
                expect(self.page.locator(".transfer-measure")).to_have_text(f"{count} / {count} B · 100% sent")
            finally:
                if cdp:
                    cdp.detach()


if __name__ == "__main__":
    unittest.main(verbosity=2)
