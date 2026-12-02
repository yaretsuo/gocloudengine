#!/usr/bin/env python3
"""Directory actions and native drag & drop on the shipped app."""
import json
import os
import re
import signal
import unittest
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect

from b7_e2e import BackendFixture
from beta4_browser import small_file


class DirectoryUX(BackendFixture):
    access_token_ttl = "15m"

    @classmethod
    def launch_browser(cls):
        engine = os.environ.get("GCE_BETA5_BROWSER", "chromium")
        if engine not in ("chromium", "firefox"):
            raise ValueError("GCE_BETA5_BROWSER must be chromium or firefox")
        return getattr(cls.playwright, engine).launch()

    def setUp(self):
        super().setUp()
        self.page.set_viewport_size({"width": 1440, "height": 900})
        self.login()
        self.token = self.page.evaluate("session.read().access")
        self.directory = self.page.get_by_role("group", name="Directory actions", exact=True)
        self.mutations = []
        errors = []
        self.page.on("pageerror", lambda error: errors.append(str(error)))
        self.addCleanup(lambda: self.assertEqual(errors, []))

        def record(request):
            path = urlsplit(request.url)
            if request.method == "PATCH" or (request.method == "POST" and path.path == "/api/v1/files"):
                self.mutations.append((request.method, path.path, parse_qs(path.query, keep_blank_values=True)))

        self.page.on("request", record)

    def call(self, path, *, method="GET", data=None, expected=200):
        status, body = self.request(path, token=self.token, method=method, data=data)
        self.assertEqual(status, expected, body)
        return json.loads(body) if body else None

    def folder(self, name, parent=None):
        return self.call("/api/v1/folders", method="POST", data={"name": name, "parent_id": parent}, expected=201)["id"]

    def card(self, key):
        return self.page.locator(f'.file-card[data-id="{key}"]')

    def open_folder(self, name):
        self.page.locator("#folder-list").get_by_role("button", name=name, exact=True).click()
        expect(self.page.locator("#directory-heading")).to_have_text(name)

    def upload(self, files, group=None):
        control = (group or self.directory).get_by_role("button", name="Upload files", exact=True)
        with self.page.expect_file_chooser() as picker:
            control.press("Enter")
        picker.value.set_files(files)
        count = len(files) if isinstance(files, list) else 1
        expect(self.page.locator("#upload-summary")).to_contain_text(f"{count} of {count} uploaded")
        expect(self.page.locator("#upload-dismiss")).to_be_visible()

    def breadcrumb(self, name):
        return self.page.get_by_role("navigation", name="Breadcrumb").get_by_role("button", name=name, exact=True)

    def file_id(self, folder, name):
        page = self.call(f"/api/v1/files?folder_id={folder or ''}")
        return next(item["id"] for item in page["items"] if item["name"] == name)

    def test_native_move_file_and_folder_between_cards_and_breadcrumbs(self):
        p = self.page
        parent = self.folder("Parent")
        target = self.folder("Target", parent)
        source = self.folder("Source", parent)
        leaf = self.folder("Leaf", source)
        p.goto(f"{self.url}/folders/{parent}")
        self.upload(small_file("move.txt"))
        file = self.file_id(parent, "move.txt")

        self.card(file).drag_to(self.card(target))
        expect(p.locator("#status")).to_have_text("File moved.")
        expect(self.card(file)).to_have_count(0)
        self.assertEqual(self.call(f"/api/v1/files/{file}")["folder_id"], target)
        self.assertEqual([method for method, *_ in self.mutations], ["POST", "PATCH"])

        self.card(source).drag_to(self.card(target))
        expect(p.locator("#status")).to_have_text("Folder moved.")
        expect(self.card(source)).to_have_count(0)
        self.assertEqual(self.call(f"/api/v1/folders/{source}")["parent_id"], target)
        self.assertEqual(self.call(f"/api/v1/folders/{leaf}")["parent_id"], source)

        self.open_folder("Target")
        self.card(file).drag_to(self.breadcrumb("Parent"))
        expect(self.card(file)).to_have_count(0)
        self.assertEqual(self.call(f"/api/v1/files/{file}")["folder_id"], parent)
        self.card(source).drag_to(self.breadcrumb("My files"))
        expect(self.card(source)).to_have_count(0)
        self.assertIsNone(self.call(f"/api/v1/folders/{source}")["parent_id"])
        self.assertEqual([method for method, *_ in self.mutations], ["POST", "PATCH", "PATCH", "PATCH", "PATCH"])
        status, body = self.request(f"/api/v1/files/{file}/content", token=self.token)
        self.assertEqual((status, body), (200, small_file("move.txt")["buffer"]))
        expect(p.locator(".drop-overlay")).to_be_hidden()

    def test_invalid_cancelled_and_duplicate_moves_use_server_checks(self):
        p = self.page
        source, target = self.folder("Source"), self.folder("Target")
        p.reload()
        expect(self.card(target)).to_be_visible()
        p.evaluate("""([sourceID,targetID]) => {
            const card = id => document.querySelector('.file-card[data-id="' + id + '"]');
            window.dragFixture = {
                start() {
                    this.transfer = new DataTransfer();
                    this.event(card(sourceID), 'dragstart');
                },
                event(element, type) {
                    element.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer: this.transfer }));
                },
                toSource(type) { this.event(card(sourceID), type); },
                toTarget(type) { this.event(card(targetID), type); },
            };
        }""", [source, target])

        p.evaluate("dragFixture.start(); dragFixture.toSource('dragover'); dragFixture.toSource('drop')")
        self.assertEqual(self.mutations, [])
        p.evaluate("dragFixture.start(); dragFixture.toTarget('dragover')")
        expect(self.card(target)).to_have_class(re.compile("move-target"))
        expect(p.locator(".drop-overlay")).to_be_hidden()
        p.evaluate("""() => {
            dragFixture.toSource('dragend');
            dragFixture.transfer.items.add(new File(['payload'], 'external.txt', {type:'text/plain'}));
            dragFixture.toTarget('drop');
        }""")
        expect(self.card(target)).not_to_have_class(re.compile("move-target"))
        self.assertEqual(self.mutations, [])

        # Keep the original cards rendered while a separate request makes the
        # destination a descendant. The live server must reject the cycle.
        self.call(f"/api/v1/folders/{target}", method="PATCH", data={"parent_id": source})
        p.evaluate("dragFixture.start(); dragFixture.toTarget('dragover')")
        expect(self.card(target)).to_have_class(re.compile("move-target"))
        with p.expect_response(lambda response: response.request.method == "PATCH") as response:
            p.evaluate("dragFixture.toTarget('drop'); dragFixture.toTarget('drop')")
        self.assertEqual(response.value.status, 409)
        expect(p.locator("#status")).to_contain_text("descendant")
        self.assertEqual(self.mutations, [("PATCH", f"/api/v1/folders/{source}", {})])
        self.assertIsNone(self.call(f"/api/v1/folders/{source}")["parent_id"])
        expect(p.locator(".drop-overlay")).to_be_hidden()

    def test_upload_and_empty_states_after_navigation_on_mobile(self):
        p = self.page
        p.set_viewport_size({"width": 390, "height": 844})
        empty = p.locator("#directory-empty")
        actions = p.get_by_role("group", name="Empty folder actions", exact=True)
        expect(empty).to_be_visible()
        self.assertTrue(p.locator("#sidebar").evaluate("el => el.inert"))
        self.assertTrue(p.evaluate("document.documentElement.scrollWidth <= innerWidth"))
        actions.get_by_role("button", name="New folder", exact=True).press("Enter")
        expect(p.locator("#new-folder-name")).to_be_focused()
        p.locator("#new-folder-name").fill("Content")
        p.get_by_role("button", name="Create", exact=True).press("Enter")
        expect(p.locator("#folder-count")).to_have_text("1")
        expect(empty).to_be_hidden()
        expect(self.directory.get_by_role("button", name="New folder", exact=True)).to_be_focused()
        expect(p.locator("#file-section")).to_be_hidden()
        content = self.call("/api/v1/folders")["items"][0]["id"]
        self.open_folder("Content")
        expect(empty).to_be_visible()
        self.upload([small_file("same.txt"), small_file("other.txt")], actions)
        expect(p.locator("#file-count")).to_have_text("2")
        expect(empty).to_be_hidden()
        expect(p.locator("#folder-section")).to_be_hidden()

        p.go_back()
        expect(p.locator("#directory-heading")).to_have_text("My files")
        p.go_forward()
        expect(p.locator("#directory-heading")).to_have_text("Content")
        self.upload(small_file("same.txt"))
        expect(p.locator("#file-count")).to_have_text("3")
        p.reload()
        expect(p.locator("#directory-heading")).to_have_text("Content")
        self.upload(small_file("same.txt"))
        expect(p.locator("#file-count")).to_have_text("4")
        child = self.folder("Drop target", content)
        p.goto(f"{self.url}/folders/{content}")
        expect(self.card(child)).to_be_visible()
        p.evaluate("""id => {
            const card = document.querySelector('.file-card[data-id="' + id + '"]');
            window.externalDrag = new DataTransfer();
            externalDrag.items.add(new File(['external payload'], 'external.txt', {type:'text/plain'}));
            card.dispatchEvent(new DragEvent('dragover', {bubbles:true, cancelable:true, dataTransfer:externalDrag}));
        }""", child)
        expect(p.locator(".drop-overlay")).to_be_visible()
        expect(self.card(child)).not_to_have_class(re.compile("move-target"))
        p.evaluate("""id => {
            const card = document.querySelector('.file-card[data-id="' + id + '"]');
            card.dispatchEvent(new DragEvent('drop', {bubbles:true, cancelable:true, dataTransfer:externalDrag}));
        }""", child)
        expect(p.locator("#file-count")).to_have_text("5")
        expect(p.locator(".drop-overlay")).to_be_hidden()
        self.assertEqual(self.call(f"/api/v1/files?folder_id={child}")["items"], [])

        # A picker already opened in Content keeps its destination when the
        # page switches routes before the selection is delivered.
        with p.expect_file_chooser() as picker:
            self.directory.get_by_role("button", name="Upload files", exact=True).press("Enter")
        self.breadcrumb("My files").press("Enter")
        expect(p.locator("#directory-heading")).to_have_text("My files")
        picker.value.set_files(small_file("selected.txt"))
        expect(p.locator("#upload-summary")).to_contain_text("1 of 1 uploaded to My files / Content")
        expect(p.locator("#file-count")).to_have_text("0")
        self.assertEqual(len(self.mutations), 6)
        self.assertTrue(all(method == "POST" and query.get("folder_id") == [content]
                            for method, _, query in self.mutations))
        entries = self.call(f"/api/v1/files?folder_id={content}")["items"]
        self.assertEqual(sum(item["name"] == "same.txt" for item in entries), 3)


if __name__ == "__main__":
    def interrupted(_signal, _frame):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, interrupted)
    try:
        completed = unittest.main(verbosity=2, exit=False)
    finally:
        if hasattr(DirectoryUX, "cleanup"):
            DirectoryUX.cleanup.close()
    raise SystemExit(not completed.result.wasSuccessful())
