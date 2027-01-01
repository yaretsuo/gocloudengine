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

    @classmethod
    def setUpClass(cls):
        super().setUpClass()
        cls.environment["JANITOR_INTERVAL"] = "100ms"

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
            if request.method == "POST" and path.path == "/api/v1/upload-sessions":
                self.mutations.append((request.method, path.path, {"folder_id": [request.post_data_json["folder_id"] or ""]}))
            elif request.method == "PATCH":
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
        self.page.locator("#folder-list").get_by_role("button", name=name, exact=True).dblclick()
        expect(self.page.locator("#directory-heading")).to_have_text(name)

    def upload(self, files, group=None, *, keep_as=None):
        control = (group or self.directory).get_by_role("button", name="Upload files", exact=True)
        with self.page.expect_file_chooser() as picker:
            control.press("Enter")
        picker.value.set_files(files)
        if keep_as:
            dialog = self.page.locator("#upload-conflict")
            expect(dialog).to_be_visible()
            expect(dialog.locator("#conflict-copy")).to_have_text(keep_as)
            dialog.get_by_role("button", name="Keep both", exact=True).click()
            expect(dialog).to_be_hidden()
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
        self.card(source).drag_to(self.breadcrumb("My Drive"))
        expect(self.card(source)).to_have_count(0)
        self.assertIsNone(self.call(f"/api/v1/folders/{source}")["parent_id"])
        self.assertEqual([method for method, *_ in self.mutations], ["POST", "PATCH", "PATCH", "PATCH", "PATCH"])
        status, body = self.request(f"/api/v1/files/{file}/content", token=self.token)
        self.assertEqual((status, body), (200, small_file("move.txt")["buffer"]))
        expect(p.locator("#drop-hint")).to_be_hidden()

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
        expect(self.card(target)).to_have_class(re.compile("drop-target"))
        expect(p.locator("#drop-hint")).to_be_hidden()
        p.evaluate("""() => {
            dragFixture.toSource('dragend');
            dragFixture.transfer.items.add(new File(['payload'], 'external.txt', {type:'text/plain'}));
            dragFixture.toTarget('drop');
        }""")
        expect(self.card(target)).not_to_have_class(re.compile("drop-target"))
        self.assertEqual(self.mutations, [])

        # Keep the original cards rendered while a separate request makes the
        # destination a descendant. The live server must reject the cycle.
        self.call(f"/api/v1/folders/{target}", method="PATCH", data={"parent_id": source})
        p.evaluate("dragFixture.start(); dragFixture.toTarget('dragover')")
        expect(self.card(target)).to_have_class(re.compile("drop-target"))
        with p.expect_response(lambda response: response.request.method == "PATCH") as response:
            p.evaluate("dragFixture.toTarget('drop'); dragFixture.toTarget('drop')")
        self.assertEqual(response.value.status, 409)
        expect(p.locator("#status")).to_contain_text("descendant")
        self.assertEqual(self.mutations, [("PATCH", f"/api/v1/folders/{source}", {})])
        self.assertIsNone(self.call(f"/api/v1/folders/{source}")["parent_id"])
        expect(p.locator("#drop-hint")).to_be_hidden()

    def start_external_drag(self, files):
        self.page.evaluate("""files => {
            const transfer = new DataTransfer();
            for (const [name,text] of files) {
                transfer.items.add(new File([text], name, {type:"text/plain"}));
            }
            window.externalDrag = transfer;
        }""", files)

    def external_event(self, target, phase):
        target.evaluate("""(element, phase) => element.dispatchEvent(new DragEvent(phase, {
            bubbles: true, cancelable: true, dataTransfer: externalDrag, clientX: 240, clientY: 260
        }))""", phase)

    def assert_file(self, folder, name, content):
        file = self.file_id(folder, name)
        status, body = self.request(f"/api/v1/files/{file}/content", token=self.token)
        self.assertEqual((status, body), (200, content.encode()))

    def test_external_files_follow_cards_free_space_and_breadcrumbs(self):
        p = self.page
        parent = self.folder("Parent")
        current = self.folder("Current", parent)
        target = self.folder("Destination", current)
        p.goto(f"{self.url}/folders/{current}")
        card = self.card(target)
        expect(card).to_be_visible()
        hint = p.locator("#drop-hint")
        zone = p.locator("#drop-zone")

        for theme in ("light", "dark"):
            if theme == "dark":
                p.get_by_role("button", name="Dark theme", exact=True).click()
                expect(p.locator("html")).to_have_class(re.compile("dark"))
                p.emulate_media(reduced_motion="reduce")
            normal_background = card.evaluate("node => getComputedStyle(node).backgroundColor")
            self.start_external_drag([("cancelled.txt", "unused")])
            self.external_event(card, "dragover")
            expect(hint).to_have_text("Upload to Destination")
            expect(hint).to_have_css("pointer-events", "none")
            expect(card).to_have_class(re.compile("drop-target"))
            expect(zone).not_to_have_class(re.compile("upload-current"))
            expect(card).not_to_have_css("background-color", normal_background)
            expect(card).to_have_css("outline-color", hint.evaluate("node => getComputedStyle(node).borderTopColor"))
            seconds = card.evaluate("node => parseFloat(getComputedStyle(node).transitionDuration)")
            if theme == "light":
                self.assertGreaterEqual(seconds, 0.10)
                self.assertLessEqual(seconds, 0.15)
            else:
                self.assertEqual(seconds, 0)
            self.external_event(card, "dragleave")
            expect(hint).to_be_hidden()
            expect(card).not_to_have_class(re.compile("drop-target"))
        self.assertEqual(self.mutations, [])

        cases = [
            (card, target, "Destination", [("one.txt", "one")]),
            (card, target, "Destination", [("two.txt", "two"), ("three.txt", "three")]),
            (zone, current, "Current", [("current.txt", "current bytes")]),
            (self.breadcrumb("Parent"), parent, "Parent", [("parent.txt", "parent bytes")]),
            (self.breadcrumb("My Drive"), "", "My Drive", [("root.txt", "root bytes")]),
        ]
        for element, destination, name, files in cases:
            self.start_external_drag(files)
            self.external_event(element, "dragenter")
            expect(hint).to_have_text(f"Upload to {name}")
            if destination == current:
                expect(zone).to_have_class(re.compile("upload-current"))
            else:
                expect(element).to_have_class(re.compile("drop-target"))
            self.external_event(element, "drop")
            expect(p.locator("#upload-summary")).to_contain_text(f"{len(files)} of {len(files)} uploaded")
            expect(p.locator("#upload-dismiss")).to_be_visible()
            # Even a repeated delivery after the first batch completes is ignored.
            self.external_event(element, "drop")
            expect(hint).to_be_hidden()
            expect(p.locator(".drop-target")).to_have_count(0)
            for filename, content in files:
                self.assert_file(destination, filename, content)
        self.assertEqual([query["folder_id"][0] for _, _, query in self.mutations],
                         [target, target, target, current, parent, ""])
        expect(p).to_have_url(f"{self.url}/folders/{current}")

    def test_removed_external_target_does_not_fall_back(self):
        p = self.page
        removed = self.folder("Removed")
        disappearing = self.folder("Disappearing")
        p.reload()
        hint = p.locator("#drop-hint")
        card = self.card(removed)
        expect(card).to_be_visible()
        self.start_external_drag([("stale.txt", "stale")])
        self.external_event(card, "dragover")
        self.call(f"/api/v1/folders/{removed}", method="DELETE", expected=204)
        with p.expect_response(lambda response: response.request.method == "POST") as response:
            self.external_event(card, "drop")
        self.assertEqual(response.value.status, 404)
        expect(p.locator(".upload-result")).to_have_text("The upload session or destination is no longer available.")
        expect(hint).to_be_hidden()
        self.assertEqual(self.mutations, [("POST", "/api/v1/upload-sessions", {"folder_id": [removed]})])

        self.start_external_drag([("detached.txt", "detached")])
        self.external_event(self.card(disappearing), "dragover")
        self.call(f"/api/v1/folders/{disappearing}", method="DELETE", expected=204)
        p.evaluate("reloadListing('folder', currentFolderId)")
        expect(self.card(disappearing)).to_have_count(0)
        zone = p.locator("#drop-zone")
        self.external_event(zone, "dragover")
        self.external_event(zone, "drop")
        expect(p.locator("#status")).to_have_text("The destination folder is unavailable.")
        self.assertEqual(self.call("/api/v1/files")["items"], [])
        self.assertEqual(len(self.mutations), 1)
        expect(hint).to_be_hidden()

    def test_upload_and_empty_states_after_navigation_on_mobile(self):
        p = self.page
        p.set_viewport_size({"width": 390, "height": 844})
        empty = p.locator("#directory-empty")
        actions = self.directory
        expect(empty).to_be_visible()
        create = actions.locator("#directory-create summary")
        expect(create).to_be_visible()
        expect(p.get_by_role("button", name="New folder", exact=True)).to_have_count(0)
        expect(p.get_by_role("button", name="Upload files", exact=True)).to_have_count(1)
        self.assertTrue(p.locator("#sidebar").evaluate("el => el.inert"))
        self.assertTrue(p.evaluate("document.documentElement.scrollWidth <= innerWidth"))
        create.press("Enter")
        actions.get_by_role("button", name="New folder", exact=True).press("Enter")
        expect(p.locator("#new-folder-name")).to_be_focused()
        p.locator("#new-folder-name").fill("Content")
        p.locator("#new-folder-form").get_by_role("button", name="Create", exact=True).press("Enter")
        expect(p.locator("#folder-count")).to_have_text("1")
        expect(empty).to_be_hidden()
        expect(create).to_be_focused()
        expect(p.locator("#file-section")).to_be_hidden()
        content = self.call("/api/v1/folders")["items"][0]["id"]
        self.open_folder("Content")
        expect(empty).to_be_visible()
        statuses = []
        p.on("response", lambda r: statuses.append(r.status)
             if r.request.method == "POST" and urlsplit(r.url).path == "/api/v1/upload-sessions" else None)
        self.upload([small_file("same.txt"), small_file("other.txt")], actions)
        expect(p.locator("#file-count")).to_have_text("2")
        expect(empty).to_be_hidden()
        expect(p.locator("#folder-section")).to_be_hidden()

        p.go_back()
        expect(p.locator("#directory-heading")).to_have_text("My Drive")
        p.go_forward()
        expect(p.locator("#directory-heading")).to_have_text("Content")
        self.upload(small_file("same.txt"), keep_as="same (1).txt")
        expect(p.locator("#file-count")).to_have_text("3")
        p.reload()
        expect(p.locator("#directory-heading")).to_have_text("Content")
        self.upload(small_file("same.txt"), keep_as="same (2).txt")
        expect(p.locator("#file-count")).to_have_text("4")
        # A picker already opened in Content keeps its destination when the
        # page switches routes before the selection is delivered.
        with p.expect_file_chooser() as picker:
            self.directory.get_by_role("button", name="Upload files", exact=True).press("Enter")
        self.breadcrumb("My Drive").press("Enter")
        expect(p.locator("#directory-heading")).to_have_text("My Drive")
        picker.value.set_files(small_file("selected.txt"))
        expect(p.locator("#upload-summary")).to_contain_text("1 of 1 uploaded to My Drive / Content")
        expect(p.locator("#file-count")).to_have_text("0")
        # Five admitted uploads plus the two name conflicts resolved explicitly above.
        self.assertCountEqual(statuses, [201] * 5 + [409] * 2)
        self.assertEqual(len(self.mutations), 7)
        self.assertTrue(all(method == "POST" and query.get("folder_id") == [content]
                            for method, _, query in self.mutations))
        entries = self.call(f"/api/v1/files?folder_id={content}")["items"]
        self.assertEqual(sorted(item["name"] for item in entries if item["name"].startswith("same")),
                         ["same (1).txt", "same (2).txt", "same.txt"])


    def test_quota_display_restore_and_actual_janitor(self):
        p = self.page
        self.sql(f"UPDATE users SET quota_bytes=6 WHERE id='{self.owner}'")
        p.reload()
        storage = p.locator("#storage-detail")
        expect(storage).to_have_text("0 B used of 6 B")
        self.upload(small_file("quota.txt"))
        expect(storage).to_have_text("6 B used of 6 B")
        file = self.file_id(None, "quota.txt")
        storage_key = self.sql(f"SELECT storage_key FROM files WHERE id='{file}'")
        blob = self.temp / "storage" / "objects" / storage_key
        self.assertEqual(blob.read_bytes(), small_file("quota.txt")["buffer"])

        def delete():
            p.get_by_role("button", name="Actions for quota.txt").click()
            p.get_by_role("menuitem", name="Move to Trash", exact=True).click()
            p.get_by_role("button", name="Move to Trash", exact=True).click()
            expect(self.card(file)).to_have_count(0)
            expect(storage).to_have_text("6 B used of 6 B")
            self.assertEqual(self.call("/api/v1/me")["used_bytes"], 6)

        delete()
        with p.expect_response(lambda response: response.request.method == "POST"
                               and urlsplit(response.url).path == "/api/v1/upload-sessions") as denied:
            p.locator("#file-input").set_input_files(small_file("over-quota.txt"))
        self.assertEqual(denied.value.status, 413)
        self.assertEqual(denied.value.json()["error"]["code"], "quota_exceeded")
        expect(p.locator(".upload-result")).to_contain_text("does not have enough quota")
        p.get_by_role("button", name="Trash", exact=True).click()
        p.get_by_role("button", name="Restore quota.txt").click()
        p.get_by_role("button", name="Restore", exact=True).click()
        expect(p.locator("#catalog-feedback")).to_have_text("Trash is empty.")
        expect(storage).to_have_text("6 B used of 6 B")
        self.assertEqual(self.call("/api/v1/me")["used_bytes"], 6)
        p.get_by_role("button", name="My Drive", exact=True).click()
        expect(self.card(file)).to_be_visible()
        delete()

        # Age the one test tombstone and wait for the real service janitor.
        self.sql(f"UPDATE files SET deleted_at=clock_timestamp()-interval '8 days' WHERE id='{file}'")
        p.evaluate("""() => {
            window.quotaReleased = false;
            const interval = setInterval(async () => {
                if ((await api('/api/v1/me')).data?.used_bytes === 0) {
                    window.quotaReleased = true;
                    clearInterval(interval);
                }
            }, 100);
        }""")
        p.wait_for_function("() => window.quotaReleased")
        self.assertFalse(blob.exists())
        self.call(f"/api/v1/files/{file}", expected=404)
        p.reload()
        expect(storage).to_have_text("0 B used of 6 B")
        self.upload(small_file("fits-after-cleanup.txt"))
        expect(storage).to_have_text("6 B used of 6 B")

    def test_touch_controls_search_trash_and_links_at_three_viewports(self):
        context = self.browser.new_context(has_touch=True, viewport={"width": 320, "height": 640})
        self.addCleanup(context.close)
        p = context.new_page()
        p.goto(f"{self.url}/login")
        self.login(page=p)
        destination = self.folder("Destination")
        p.reload()
        p.evaluate("window.sawTouch = false; window.addEventListener('touchstart', () => { window.sawTouch = true; });")
        actions = p.get_by_role("group", name="Directory actions", exact=True)
        with p.expect_file_chooser() as picker:
            actions.get_by_role("button", name="Upload files", exact=True).tap()
        picker.value.set_files(small_file("touch.txt"))
        expect(p.locator("#file-count")).to_have_text("1")
        file = self.file_id(None, "touch.txt")
        self.call(f"/api/v1/files/{file}/shares", method="POST", data={}, expected=201)

        def fits():
            self.assertTrue(p.evaluate("document.documentElement.scrollWidth <= innerWidth"))

        def section(name):
            p.get_by_role("button", name="Open menu").tap()
            expect(p.locator("#sidebar-toggle")).to_have_attribute("aria-expanded", "true")
            p.locator("#sidebar").get_by_role("button", name=name, exact=True).tap()
            expect(p.locator("#sidebar-toggle")).to_have_attribute("aria-expanded", "false")

        for width, height in ((320, 640), (390, 844), (768, 1024)):
            with self.subTest(width=width, height=height):
                p.set_viewport_size({"width": width, "height": height})
                fits()
                expect(actions.get_by_role("button", name="Upload files", exact=True)).to_be_visible()
                actions.locator("#directory-create summary").tap()
                actions.get_by_role("button", name="New folder", exact=True).tap()
                expect(p.locator("#new-folder-name")).to_be_focused()
                fits()
                p.locator("#new-folder-cancel").tap()

                search = p.get_by_role("searchbox")
                search.fill("touch")
                expect(p.locator("#catalog-results")).to_contain_text("touch.txt")
                fits()
                search.fill("")

                section("Trash")
                expect(p.locator("#catalog-feedback")).to_have_text("Trash is empty.")
                fits()
                section("Link")
                expect(p.locator("#catalog-results")).to_contain_text("touch.txt")
                p.get_by_role("button", name="Revoke link for touch.txt").tap()
                expect(p.get_by_role("dialog", name="Revoke public link")).to_be_visible()
                fits()
                p.locator("#item-cancel").tap()
                section("My Drive")

        p.get_by_role("button", name="Actions for touch.txt").tap()
        p.get_by_role("menuitem", name="Move", exact=True).tap()
        p.locator("#move-list").get_by_role("button", name="Destination", exact=True).tap()
        p.get_by_role("button", name="Move here", exact=True).tap()
        expect(p.locator("#file-count")).to_have_text("0")
        self.assertEqual(self.call(f"/api/v1/files/{file}")["folder_id"], destination)
        self.assertTrue(p.evaluate("window.sawTouch"))

    def test_exact_storage_and_independent_directory_pages(self):
        page = self.page
        maximum = 9223372036854775807
        size = maximum - 1
        self.sql(f"""
            UPDATE users SET quota_bytes={maximum} WHERE id='{self.owner}';
            INSERT INTO folders(owner_id,name)
            SELECT '{self.owner}','folder-'||lpad(i::text,3,'0') FROM generate_series(1,201) i;
            INSERT INTO files (owner_id,name,mime,size,sha256,storage_key,created_at)
            SELECT '{self.owner}',CASE WHEN i=101 THEN 'exact.txt' ELSE 'file-'||i||'.txt' END,'text/plain',
                   CASE WHEN i=101 THEN {size} ELSE 0 END,
                   decode(repeat('00',32),'hex'),gen_random_uuid()::text,
                   statement_timestamp()+i*interval '1 second'
            FROM generate_series(1,101) i;
        """)
        profile = self.call("/api/v1/me")
        self.assertEqual(profile["used_bytes"], size)
        self.assertEqual(profile["used_bytes_exact"], str(size))
        self.assertEqual(profile["quota_bytes"], maximum)
        self.assertEqual(profile["quota_bytes_exact"], str(maximum))

        page.reload()
        expect(page.locator("#storage-detail")).to_have_text("8 EiB used of 8 EiB")
        expect(page.locator("#storage-exact")).to_have_count(0)
        usage = page.locator("#sidebar .storage-bar")
        expect(usage).to_be_visible()
        expect(page.get_by_role("progressbar", name="Storage usage")).to_have_attribute("aria-valuenow", "100")
        expect(page.locator("#folder-list > .file-card")).to_have_count(200)
        expect(page.locator("#file-list > .file-card")).to_have_count(100)
        exact_file = page.locator("#file-list .file-card").filter(has=page.get_by_role("button", name="Preview exact.txt", exact=True))
        expect(exact_file.locator(".file-size")).to_be_hidden()
        name = exact_file.locator(".card-open")
        name.press("Shift+F10")
        page.get_by_role("menuitem", name="File information").press("Enter")
        details = page.locator("#file-details-dialog")
        expect(details).to_be_visible()
        expect(details).to_contain_text("8 EiB")
        expect(details).not_to_contain_text(f"{size:,} B")
        page.keyboard.press("Escape")
        expect(name).to_be_focused()

        page.locator("#view-toggle").press("Enter")
        expect(exact_file.locator(".file-size")).to_have_text("8 EiB")
        expect(exact_file.locator(".file-size-exact")).to_be_hidden()
        exact_file.locator("summary").press("Enter")
        expect(exact_file.locator(".file-size-exact")).to_have_text(f"{size:,} B")
        expect(exact_file.locator(".file-size-exact")).to_be_visible()

        page.locator("#file-more").press("Enter")
        expect(page.locator("#file-list > .file-card")).to_have_count(101)
        expect(page.locator("#folder-list > .file-card")).to_have_count(200)
        expect(page.locator("#file-list .file-card:last-child .card-open")).to_be_focused()
        page.locator("#folder-more").press("Enter")
        expect(page.locator("#folder-list > .file-card")).to_have_count(201)
        expect(page.locator("#file-list > .file-card")).to_have_count(101)
        expect(page.locator("#folder-list .file-card:last-child .card-open")).to_be_focused()

        page.get_by_role("searchbox").fill("exact")
        expect(page.locator("#catalog-results")).to_contain_text("8 EiB")
        expect(page.locator("#catalog-results .file-size-exact")).to_have_text(f"{size:,} B")
        result = self.call("/api/v1/search?q=exact")["items"][0]
        self.assertEqual(result["size"], size)
        self.assertEqual(result["size_exact"], str(size))

        self.sql(f"UPDATE users SET quota_bytes=-1 WHERE id='{self.owner}'")
        page.reload()
        expect(page.locator("#storage-quota")).to_have_text("No storage limit")
        expect(usage).to_have_count(1)
        expect(usage).to_be_hidden()
        self.sql(f"UPDATE users SET quota_bytes=0 WHERE id='{self.owner}'")
        page.reload()
        expect(page.locator("#storage-quota")).to_have_text("0 B quota")
        expect(usage).to_have_count(1)
        expect(usage).to_be_hidden()

    def test_drawer_keyboard_themes_and_full_profile_email(self):
        page = self.page
        long_email = "profile-" + "a" * 50 + "@example.invalid"
        self.sql(f"UPDATE users SET email='{long_email}' WHERE id='{self.owner}'")
        page.set_viewport_size({"width": 320, "height": 640})
        self.email = long_email
        page.goto(f"{self.url}/login")
        self.login()
        email = page.locator("#profile-email")
        toggle = page.get_by_role("button", name="Open menu")
        theme = page.locator("#theme-toggle")
        initial = theme.get_attribute("aria-pressed")
        theme.press("Enter")
        expect(theme).to_have_attribute("aria-pressed", "true" if initial == "false" else "false")
        page.reload()
        expect(theme).to_have_attribute("aria-pressed", "true" if initial == "false" else "false")
        toggle.press("Enter")
        drawer = page.get_by_role("dialog", name="File manager menu")
        close = drawer.get_by_role("button", name="Close menu")
        brand = drawer.get_by_role("link", name="GoCloudEngine home")
        account = drawer.get_by_role("link", name="Account settings")
        sign_out = drawer.get_by_role("button", name="Sign out")
        expect(close).to_be_focused()
        expect(page.locator("#app-content")).to_have_attribute("inert", "")
        expect(page.locator("#admin-link")).to_be_hidden()
        expect(email).to_have_attribute("title", long_email)
        self.assertTrue(email.evaluate("e => e.scrollWidth > e.clientWidth"))
        sign_out.focus()
        page.keyboard.press("Shift+Tab")
        expect(account).to_be_focused()
        expect(account).to_have_accessible_description(long_email)
        expect(page.locator("#profile-email-full")).to_have_text(long_email)
        expect(page.locator("#profile-email-full")).to_be_visible()
        page.keyboard.press("Escape")
        expect(account).to_be_focused()
        expect(page.locator("#profile-email-full")).to_be_hidden()
        sign_out.focus()
        page.keyboard.press("Tab")
        expect(brand).to_be_focused()
        page.keyboard.press("Shift+Tab")
        expect(sign_out).to_be_focused()
        page.keyboard.press("Escape")
        expect(toggle).to_be_focused()
        expect(toggle).to_have_attribute("aria-expanded", "false")
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth <= innerWidth"))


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
