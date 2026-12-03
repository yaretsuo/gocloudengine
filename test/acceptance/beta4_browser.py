#!/usr/bin/env python3
"""Beta 4 UI acceptance against the shipped Go server and an isolated PostgreSQL 17."""
import json
import os
from pathlib import Path
import re
import unittest
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect

from b7_e2e import BackendFixture, small_pdf


FILES = re.compile(r"/api/v1/files\?")


def small_file(name):
    return {"name": name, "mimeType": "text/plain", "buffer": b"beta4\n"}


class Beta4(BackendFixture):
    access_token_ttl = "15m"

    @classmethod
    def launch_browser(cls):
        browser = os.environ.get("GCE_BETA4_BROWSER", "chromium")
        if browser not in ("chromium", "firefox"):
            raise ValueError("GCE_BETA4_BROWSER must be chromium or firefox")
        options = {"executable_path": os.environ.get("CHROMIUM_PATH")} if browser == "chromium" else {}
        return getattr(cls.playwright, browser).launch(**options)

    def setUp(self):
        super().setUp()
        self.page.set_viewport_size({"width": 1440, "height": 900})
        errors = []
        self.page.on("pageerror", lambda error: errors.append(str(error)))
        self.addCleanup(lambda: self.assertEqual(errors, []))
        self.login()
        self.token = self.page.evaluate("CloudSession.create().read().access")

    def create_folder(self, name, parent=None):
        status, data = self.request("/api/v1/folders", token=self.token, method="POST",
                                    data={"name": name, "parent_id": parent})
        self.assertEqual(status, 201)
        return json.loads(data)["id"]

    def seed_files(self, folder, count):
        # Listing fixtures need metadata only. Transfer scenarios upload real bytes.
        self.sql(f"""
            INSERT INTO files (owner_id, folder_id, name, mime, size, sha256, storage_key, created_at)
            SELECT '{self.owner}', '{folder}', 'file-' || lpad(i::text, 4, '0') || '.txt',
                   'text/plain', 0, decode(repeat('00', 32), 'hex'), gen_random_uuid()::text,
                   now() + i * interval '1 second'
            FROM generate_series(1, {count}) AS i;
        """)

    def open_folder(self, name):
        self.page.locator("#folder-list").get_by_role("button", name=name, exact=True).click()
        expect(self.page.locator(".crumb-current")).to_have_text(name)

    def root(self):
        self.page.get_by_role("navigation", name="Breadcrumb").get_by_role("button", name="My files").click()
        expect(self.page.locator(".crumb-current")).to_have_text("My files")

    def actions(self, name, action):
        trigger = self.page.get_by_role("button", name=f"Actions for {name}", exact=True)
        trigger.click()
        self.page.get_by_role("menuitem", name=action, exact=True).click()
        return trigger

    def test_file_counts_and_folder_continuation(self):
        for count in (0, 1, 100, 101, 1000):
            folder = self.create_folder(f"{count} files")
            self.seed_files(folder, count)
        self.sql(f"""
            INSERT INTO folders (owner_id, name)
            SELECT '{self.owner}', 'z-' || lpad(i::text, 3, '0') FROM generate_series(1, 201) AS i;
        """)
        self.page.reload()
        expect(self.page.locator("#folder-count")).to_have_text("200")
        self.page.locator("#folder-more").click()
        expect(self.page.locator("#folder-count")).to_have_text("206")
        expect(self.page.locator("#folder-more")).to_be_hidden()
        expect(self.page.get_by_role("button", name="z-201", exact=True)).to_be_visible()
        for count in (0, 1, 100, 101, 1000):
            with self.subTest(count=count):
                self.open_folder(f"{count} files")
                expect(self.page.locator("#file-count")).to_have_text(str(min(count, 100)))
                if count == 0:
                    expect(self.page.locator("#directory-empty")).to_be_visible()
                for visible in range(100, count, 100):
                    self.page.locator("#file-more").click()
                    expect(self.page.locator("#file-count")).to_have_text(str(min(visible + 100, count)))
                expect(self.page.locator("#file-more")).to_be_hidden()
                expect(self.page.locator("#file-list .file-card")).to_have_count(count)
                if count:
                    expect(self.page.locator("#file-list .file-name").last).to_have_text("file-0001.txt")
                self.root()

    def test_retries_and_late_file_page(self):
        paged = self.create_folder("Paged")
        other = self.create_folder("Other")
        self.seed_files(paged, 101)
        self.seed_files(other, 1)
        cursor_requests = []
        failures = {"initial": True, "continuation": True}

        def fail_once(route):
            query = parse_qs(urlsplit(route.request.url).query)
            if query.get("folder_id") != [paged]:
                route.continue_()
                return
            cursor = query.get("cursor")
            if cursor:
                cursor_requests.append(cursor[0])
            stage = "continuation" if cursor else "initial"
            if failures.pop(stage, False):
                route.fulfill(status=503, json={"error": {"message": "Test list failure"}})
            else:
                route.continue_()

        self.page.route(FILES, fail_once)
        self.page.reload()
        self.open_folder("Paged")
        expect(self.page.locator("#file-feedback")).to_contain_text("Could not load files")
        expect(self.page.locator("#directory-empty")).to_be_hidden()
        expect(self.page.locator("#folder-section")).to_be_hidden()
        self.page.locator("#file-retry").click()
        expect(self.page.locator("#file-count")).to_have_text("100")
        self.page.locator("#file-more").click()
        expect(self.page.locator("#file-feedback")).to_contain_text("Could not load more files")
        expect(self.page.locator("#file-list .file-card")).to_have_count(100)
        self.page.get_by_role("button", name="Retry loading more files").click()
        expect(self.page.locator("#file-count")).to_have_text("101")
        self.assertEqual(len(cursor_requests), 2)
        self.assertEqual(cursor_requests[0], cursor_requests[1])
        self.page.unroute(FILES, fail_once)

        # Fulfill after navigation even if the request was aborted.
        self.root()
        self.open_folder("Paged")
        expect(self.page.locator("#file-count")).to_have_text("100")
        self.page.evaluate("""() => {
            const fetchPage = window.fetch;
            window.fetch = request => {
                const url = new URL(request.url);
                if (url.pathname !== '/api/v1/files' || !url.searchParams.has('cursor')) {
                    return fetchPage(request);
                }
                return new Promise(resolve => {
                    window.releasePage = () => resolve(Response.json({items: [{id: 'late', name: 'Late file'}]}));
                });
            };
            window.oldPage = loadCatalogPage('file');
        }""")
        expect(self.page.locator("#file-feedback")).to_have_text("Loading more files…")
        self.root()
        self.open_folder("Other")
        expect(self.page.locator("#file-count")).to_have_text("1")
        self.page.evaluate("async () => { window.releasePage(); await window.oldPage; }")
        expect(self.page.locator("#file-count")).to_have_text("1")
        expect(self.page.get_by_text("Late file", exact=True)).to_have_count(0)

    def test_rename_move_conflicts_and_delete_confirmation(self):
        source = self.create_folder("Source")
        self.create_folder("Target")
        self.create_folder("Nested", source)
        self.create_folder("Nested", self.create_folder("Conflict"))
        self.sql(f"""
            INSERT INTO folders (owner_id, name)
            SELECT '{self.owner}', 'a-' || lpad(i::text, 3, '0') FROM generate_series(1, 201) AS i;
        """)
        self.page.reload()
        self.page.locator("#folder-more").click()
        expect(self.page.locator("#folder-count")).to_have_text("204")

        self.actions("Source", "Rename")
        expect(self.page.locator("#rename-name")).to_be_focused()
        self.page.locator("#rename-name").fill("target")
        self.page.locator("#item-submit").click()
        expect(self.page.locator("#item-error")).to_contain_text("already exists")
        self.page.locator("#rename-name").fill("Renamed")
        self.page.locator("#item-submit").click()
        expect(self.page.get_by_role("dialog")).to_be_hidden()
        expect(self.page.get_by_role("button", name="Renamed", exact=True)).to_have_count(0)
        self.page.locator("#folder-more").click()
        self.open_folder("Renamed")
        self.page.locator("#file-input").set_input_files(small_file("first.txt"))
        expect(self.page.locator("#file-count")).to_have_text("1")
        self.actions("first.txt", "Rename")
        self.page.locator("#rename-name").fill("renamed.txt")
        self.page.locator("#item-submit").click()
        expect(self.page.get_by_role("button", name="Actions for renamed.txt")).to_be_focused()

        self.actions("Nested", "Move")
        self.page.locator("#move-more").click()
        self.page.locator("#move-list").get_by_role("button", name="Conflict", exact=True).click()
        expect(self.page.locator("#move-path")).to_have_text("My files / Conflict")
        expect(self.page.locator("#move-list").get_by_role("button", name="Nested", exact=True)).to_be_visible()
        self.page.locator("#item-submit").click()
        expect(self.page.locator("#item-error")).to_contain_text("already exists")
        self.page.locator("#move-up").click()
        self.page.locator("#move-more").click()
        self.page.locator("#move-list").get_by_role("button", name="Target", exact=True).click()
        self.page.locator("#item-submit").click()
        expect(self.page.locator("#folder-count")).to_have_text("0")

        self.actions("renamed.txt", "Move")
        self.page.locator("#item-submit").click()  # My files is the root.
        expect(self.page.locator("#file-count")).to_have_text("0")
        self.root()
        expect(self.page.locator("#file-list .file-name")).to_have_text("renamed.txt")
        trigger = self.actions("renamed.txt", "Delete")
        expect(self.page.locator("#item-cancel")).to_be_focused()
        self.page.keyboard.press("Escape")
        expect(trigger).to_be_focused()
        expect(self.page.locator("#file-count")).to_have_text("1")
        self.actions("renamed.txt", "Delete")
        self.page.locator("#item-submit").click()
        expect(self.page.locator("#file-count")).to_have_text("0")
        self.page.locator("#folder-more").click()
        self.open_folder("Target")
        expect(self.page.get_by_role("button", name="Nested", exact=True)).to_be_visible()

    def test_upload_batch_navigation_rejection_and_uncertain_outcomes(self):
        source = self.create_folder("Source")
        self.create_folder("Other")
        self.page.reload()
        self.open_folder("Source")
        pending = []

        def delay_upload(route):
            if route.request.method == "POST" and not pending:
                pending.append((route, route.fetch()))
            else:
                route.continue_()

        self.page.route(FILES, delay_upload)
        self.page.locator("#file-input").set_input_files([small_file("one.txt"), small_file("two.txt")])
        expect(self.page.locator(".upload-result")).to_have_text([re.compile(r"^(Uploading…|Awaiting server confirmation)$"), "Waiting"])
        self.root()
        self.open_folder("Other")
        expect(self.page.locator("#file-count")).to_have_text("0")
        self.assertEqual(len(pending), 1)
        route, response = pending[0]
        self.assertEqual(response.status, 201)
        route.fulfill(response=response)
        self.page.unroute(FILES, delay_upload)
        pending.clear()
        expect(self.page.locator(".upload-result")).to_have_text(["Uploaded", "Uploaded"])
        expect(self.page.locator(".crumb-current")).to_have_text("Other")
        expect(self.page.locator("#file-count")).to_have_text("0")
        self.root()
        self.open_folder("Source")
        expect(self.page.locator("#file-count")).to_have_text("2")

        huge = {**small_file("too-large.txt"), "buffer": b"x" * (1048576 + 1)}
        self.page.locator("#file-input").set_input_files([huge, small_file("skipped.txt")])
        expect(self.page.locator(".upload-result")).to_have_text([re.compile(r"^Failed\."), "Not started"])
        expect(self.page.locator("#upload-warning")).to_be_hidden()

        requests = []

        def lost_reply(route):
            if route.request.method != "POST":
                route.continue_()
                return
            requests.append(route.fetch().status)
            route.abort("connectionreset")

        self.page.route(FILES, lost_reply)
        self.page.locator("#file-input").set_input_files([small_file("saved.txt"), small_file("not-sent.txt")])
        expect(self.page.locator(".upload-result")).to_have_text(["Result unknown", "Not started"])
        expect(self.page.locator("#upload-warning")).to_contain_text("may have been saved")
        expect(self.page.locator("#file-count")).to_have_text("3")
        self.assertEqual(requests, [201])
        self.page.unroute(FILES, lost_reply)

        def stall_upload(route):
            if route.request.method == "POST":
                pending.append(route)
            else:
                route.continue_()

        self.page.route(FILES, stall_upload)
        self.page.locator("#file-input").set_input_files([small_file("stop.txt"), small_file("next.txt")])
        expect(self.page.locator(".upload-result")).to_have_text(["Uploading…", "Waiting"])
        self.page.locator("#upload-cancel").focus()
        self.page.keyboard.press("Enter")
        expect(self.page.locator("#upload-summary")).to_contain_text("Upload stopped.")
        expect(self.page.locator(".upload-result")).to_have_text(["Result unknown", "Not started"])
        expect(self.page.locator("#upload-dismiss")).to_be_focused()
        self.assertEqual(len(pending), 1)
        pending.pop().abort()
        expect(self.page.locator("#file-count")).to_have_text("3")
        status, _ = self.request(f"/api/v1/files?folder_id={source}", token=self.token)
        self.assertEqual(status, 200)

    def test_responsive_focus_and_native_transfers(self):
        page = self.page
        expect(page.locator("#sidebar-toggle")).to_be_hidden()
        expect(page.locator("#sidebar-close")).to_be_hidden()
        expect(page.get_by_role("searchbox")).to_be_visible()
        page.set_viewport_size({"width": 390, "height": 844})
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth <= innerWidth"))
        toggle = page.locator("#sidebar-toggle")
        expect(toggle).to_have_attribute("aria-expanded", "false")
        self.assertTrue(page.locator("#sidebar").evaluate("el => el.inert"))
        toggle.focus()
        page.keyboard.press("Enter")
        expect(page.locator("#sidebar-close")).to_be_focused()
        self.assertTrue(page.locator("#app-content").evaluate("el => el.inert"))
        page.locator("#sign-out").focus()
        page.keyboard.press("Tab")
        expect(page.get_by_role("link", name="GoCloudEngine home")).to_be_focused()
        page.keyboard.press("Shift+Tab")
        expect(page.locator("#sign-out")).to_be_focused()
        page.keyboard.press("Escape")
        expect(toggle).to_be_focused()
        expect(toggle).to_have_attribute("aria-expanded", "false")
        self.assertTrue(page.locator("#sidebar").evaluate("el => el.inert"))

        with page.expect_file_chooser() as picker:
            page.get_by_role("group", name="Directory actions", exact=True).get_by_role(
                "button", name="Upload files", exact=True
            ).press("Enter")
        picker.value.set_files({"name": "preview.pdf", "mimeType": "application/pdf", "buffer": small_pdf()})
        expect(page.locator("#file-count")).to_have_text("1")
        preview = page.get_by_role("button", name="Preview preview.pdf")
        preview.press("Enter")
        expect(page.locator("#preview-close")).to_be_focused()
        expect(page.locator("#pdf-page-info")).to_have_text("Page 1 of 2")
        page.get_by_role("button", name="Next page").click()
        expect(page.locator("#pdf-page-info")).to_have_text("Page 2 of 2")
        with page.expect_download() as downloaded:
            page.get_by_role("button", name="Download PDF").click()
        self.assertEqual(Path(downloaded.value.path()).read_bytes(), small_pdf())
        page.keyboard.press("Escape")
        expect(preview).to_be_focused()

        trigger = page.get_by_role("button", name="Actions for preview.pdf")
        trigger.press("Enter")
        expect(page.get_by_role("menuitem", name="Download", exact=True)).to_be_focused()
        page.keyboard.press("ArrowDown")
        expect(page.get_by_role("menuitem", name="Share", exact=True)).to_be_focused()
        page.keyboard.press("Enter")
        page.get_by_role("button", name="Create link", exact=True).press("Enter")
        link = page.get_by_role("textbox", name="Public link")
        expect(link).to_be_focused()
        public = page.request.get(link.input_value(), headers={"Range": "bytes=0-7"})
        self.assertEqual(public.status, 206)
        self.assertEqual(public.body(), small_pdf()[:8])
        page.get_by_role("button", name="Done", exact=True).focus()
        page.keyboard.press("Tab")
        expect(page.get_by_role("button", name="Close share dialog")).to_be_focused()
        page.keyboard.press("Shift+Tab")
        expect(page.get_by_role("button", name="Done", exact=True)).to_be_focused()
        page.keyboard.press("Escape")
        expect(trigger).to_be_focused()
        csp = page.request.get(self.url).headers["content-security-policy"]
        self.assertIn("script-src 'self'", csp)
        self.assertNotIn("'unsafe-eval'", csp)
        page.set_viewport_size({"width": 1440, "height": 900})
        expect(toggle).to_be_hidden()
        page.locator("#sign-out").click()
        page.wait_for_url(self.url + "/login")
        self.assertEqual(self.request("/api/v1/me", token=self.token)[0], 401)


if __name__ == "__main__":
    unittest.main(verbosity=2)
