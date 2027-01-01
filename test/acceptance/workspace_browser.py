#!/usr/bin/env python3
"""Workspace regressions against shipped assets and synthetic loopback HTTP."""
import mimetypes
import os
from pathlib import Path
import re
import unittest
from urllib.parse import parse_qs, unquote, urlsplit
from uuid import UUID

from playwright.sync_api import expect

from b4_browser import ControlledBrowser, Handler, ROOT

STAMP = "2026-12-11T12:00:00Z"
ADMIN = "operator@example.invalid"
MEMBER = "member@example.invalid"
CSP = ("default-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'; "
       "script-src 'self'; style-src 'self'; img-src 'self' data: blob:; font-src 'self'; "
       "connect-src 'self'; frame-src 'self' blob:; form-action 'self'; worker-src 'self' blob:")


class WorkspaceHandler(Handler):
    def end_headers(self):
        self.send_header("Content-Security-Policy", CSP)
        super().end_headers()

    def do_GET(self):
        path = urlsplit(self.path).path
        web = ROOT / "internal/web"
        if path.startswith("/static/"):
            asset = (web / unquote(path.lstrip("/"))).resolve()
            if asset.is_relative_to(web / "static") and asset.is_file():
                return self.send(asset.read_bytes(), mimetypes.guess_type(asset.name)[0] or "application/octet-stream")
        if path in ("/", "/files", "/shares", "/starred", "/trash") or re.fullmatch(r"/(files|folders)/[\w-]+", path):
            return self.send((web / "templates/index.html").read_bytes(), "text/html")
        if path == "/login":
            return self.send((web / "templates/login.html").read_bytes().replace(b"{{.Email}}", b""), "text/html")
        if re.fullmatch(r"/dl/[\w-]+/[A-Za-z0-9_-]{43}", path):
            fixture = b"synthetic download"
            self.send_response(200)
            self.send_header("Content-Type", "application/octet-stream")
            self.send_header("Content-Disposition", 'attachment; filename="workspace-fixture.txt"')
            self.send_header("Content-Length", str(len(fixture)))
            self.end_headers()
            self.wfile.write(fixture)
            return
        return self.send(b"{}", status=404)


def fixture_item(number, name, kind):
    item = {"id": str(UUID(int=number)), "name": name, "created_at": STAMP}
    if kind == "folder":
        return {**item, "parent_id": None}
    return {**item, "folder_id": None, "mime": "text/plain", "size": 20}


class WorkspaceBrowser(ControlledBrowser):
    handler = WorkspaceHandler
    context_options = {"viewport": {"width": 1440, "height": 900}, "color_scheme": "dark", "reduced_motion": "reduce"}

    @classmethod
    def launch_browser(cls):
        engine = os.environ.get("GCE_WORKSPACE_BROWSER", "chromium")
        if engine == "firefox":
            return cls.playwright.firefox.launch()
        if engine != "chromium":
            raise ValueError("GCE_WORKSPACE_BROWSER must be chromium or firefox")
        return super().launch_browser()

    def setUp(self):
        super().setUp()
        self.errors = []
        self.addCleanup(lambda: self.assertEqual(self.errors, []))
        self.page = self.workspace_page(self.context)
        self.folders = [fixture_item(i, name, "folder") for i, name in enumerate(
            ("Archive", "Design notes", "Field reports", "Illustrations", "Studio", "資料とスケッチ"), 1)]
        self.files = [fixture_item(i, name, "file") for i, name in enumerate(
            ("Survey notes.txt", "Workshop notes.txt", "Field log.txt", "Reading list.txt", "Inventory.txt"), 20)]
        self.trash = [
            {**fixture_item(40, "Old notes.txt", "file"), "kind": "file", "original_path": "/Old notes.txt",
             "deleted_at": STAMP, "independent": True, "expires_at": STAMP, "restorable": True, "purging": False},
            {**fixture_item(41, "Discarded folder", "folder"), "kind": "folder", "original_path": "/Discarded folder",
             "deleted_at": STAMP, "expires_at": STAMP, "restorable": False, "purging": False},
        ]
        self.shares = [{"id": str(UUID(int=50)), "file_name": "Published report.txt", "created_at": STAMP, "expires_at": STAMP}]
        self.uploads = [{"id": str(UUID(int=60)), "name": "Field archive.zip", "size": 4096, "confirmed_bytes": 2048,
                         "folder_id": None, "chunk_bytes": 2048, "prefix_sha256": "0"*64, "state": "open"}]
        self.star_error = False
        self.lost_star_reply = False
        self.new_file_mode = None
        self.latest_mode = "ready"
        self.latest_pending = None
        self.writes = []
        self.parents = []
        self.folder_page_size = 200
        self.file_page_size = 3

    def workspace_page(self, context):
        page = context.new_page()
        page.on("pageerror", lambda error: self.errors.append(error.message))
        page.on("console", lambda msg: self.errors.append(msg.text)
                if "Content Security Policy" in msg.text or "Content-Security-Policy" in msg.text else None)
        page.route("**/api/v1/**", self.api)
        return page

    def api(self, route):
        request = route.request
        url = urlsplit(request.url)
        path, method = url.path.removeprefix("/api/v1/"), request.method
        params = parse_qs(url.query)
        is_admin = request.headers.get("authorization") == f"Bearer {ADMIN}"
        body = request.post_data_json if request.post_data else None

        def respond(data, status=200):
            route.fulfill(status=status, json=data)

        if path == "auth/login" and method == "POST":
            return respond({"access_token": body["email"], "refresh_token": "fixture-refresh"})
        if path == "auth/logout":
            return route.fulfill(status=204)
        if "if-source-parent" in request.headers:
            self.parents.append(request.headers["if-source-parent"])
        if method != "GET":
            self.writes.append((method, path, body))
        if path == "archives/download-ticket" and method == "POST":
            return respond(*getattr(self, "archive_response", ({"url": "/dl/archives/" + "a"*43,
                           "filename": "GoCloudEngine.zip", "entry_count": 3, "size_exact": "20"}, 201)))
        if path == "me":
            return respond({"id": str(UUID(int=90)), "email": ADMIN if is_admin else MEMBER,
                            "role": "admin" if is_admin else "user", "used_bytes": 2147483648, "quota_bytes": 10737418240})
        if path == "starred":
            records = {(kind, item["id"]): item for kind, group in (("folder", self.folders), ("file", self.files))
                       for item in group}
            if method == "PATCH":
                for target in body["items"]:
                    records[target["kind"], target["id"]]["starred"] = body["starred"]
                if self.lost_star_reply:
                    return respond({"error": {"code": "starred_outcome_unknown"}}, 503)
                return route.fulfill(status=204)
            if self.star_error:
                return respond({"error": {"message": "Unavailable"}}, 503)
            items = [{**item, "kind": kind, "parent_id": item.get("parent_id", item.get("folder_id"))}
                     for (kind, _), item in records.items() if item.get("starred")]
            start = int(params.get("cursor", ["0"])[0])
            end = start + 4
            return respond({"items": items[start:end], "next_cursor": str(end) if end < len(items) else None})
        if self.new_file_mode and path.startswith("upload-sessions"):
            if path == "upload-sessions" and method == "POST":
                if self.new_file_mode == "rejected":
                    return respond({"error": {"code": "resource_disk"}}, 503)
                self.empty_session = {**body, "id": str(UUID(int=501)), "confirmed_bytes": 0, "chunk_bytes": 1024,
                                      "prefix_sha256": "0"*64, "state": "ready"}
                if self.new_file_mode == "lost-create":
                    return respond({}, 502)
                return respond(self.empty_session, 201)
            if path.startswith("upload-sessions/requests/"):
                self.assertEqual(path.split("/")[-1], self.empty_session["request_id"])
                return respond(self.empty_session)
            if path.endswith("/finalize"):
                if self.new_file_mode == "failed":
                    return respond({"error": {"code": "upload_integrity"}}, 409)
                if self.new_file_mode != "unknown":
                    self.empty_session["state"] = "committed"
                    self.files.insert(0, {**fixture_item(502 + len(self.files), self.empty_session["name"], "file"),
                                          "folder_id": self.empty_session["folder_id"], "size": 0})
                if self.new_file_mode == "success":
                    return respond({**self.empty_session, "state": "verifying"}, 202)
                if self.new_file_mode in ("lost-finalize", "unknown"):
                    return respond({}, 502)
                return respond(self.empty_session)
            if path == "upload-sessions/" + str(UUID(int=501)):
                return respond(self.empty_session)
        if path == "upload-sessions":
            if method == "POST":
                # Exercise external drop admission only. Do not emulate storage.
                return respond({"error": {"code": "quota_exceeded"}}, 413)
            return respond(self.uploads if is_admin else [])
        if path == "search":
            if params.get("type") == ["folder"]:
                return respond({"items": [{**item, "kind": "folder", "path": "/" + item["name"]} for item in self.folders]})
            term = params.get("q", [""])[0].lower()
            return respond({"items": [{**item, "kind": "file", "parent_id": item["folder_id"],
                                       "path": "/" + item["name"]} for item in self.files if term in item["name"].lower()]})
        if path == "files":
            if params.get("limit") == ["5"]:
                if self.latest_mode == "hold":
                    self.latest_pending = route
                    return
                if self.latest_mode == "error":
                    return respond({"error": {"message": "Fixture unavailable"}}, 503)
                return respond({"items": self.files[:5] if is_admin else []})
            parent = params.get("folder_id", [None])[0]
            items = [item for item in self.files if item["folder_id"] == parent]
            offset = int(params.get("cursor", ["0"])[0])
            end = offset + self.file_page_size
            return respond({"items": items[offset:end], "next_cursor": str(end) if len(items) > end else None})
        if path == "folders":
            if method == "POST":
                item = fixture_item(80, body["name"], "folder")
                self.folders.append({**item, "parent_id": body["parent_id"]})
                return respond(item, 201)
            parent = params.get("parent_id", [None])[0]
            items = [item for item in self.folders if item["parent_id"] == parent]
            offset = int(params.get("cursor", ["0"])[0])
            end = offset + self.folder_page_size
            return respond({"items": sorted(items, key=lambda item: item["name"].lower())[offset:end],
                            "next_cursor": str(end) if len(items) > end else None})
        if path == "trash/purge-status":
            return respond({"pending": False})
        if path == "trash/purge" and method == "POST":
            purged = {item["id"] for item in body["items"]}
            self.trash[:] = [item for item in self.trash if item["id"] not in purged]
            return respond({"queued": 1})
        if path == "trash":
            return respond({"items": self.trash})
        if path == "shares":
            return respond({"items": self.shares})
        match = re.fullmatch(r"(folders|files|shares)/([\w-]+)(?:/(path|shares|download-ticket|copy))?", path)
        if match:
            collection, item_id, subpath = match.groups()
            records = {"folders": self.folders, "files": self.files, "shares": self.shares}[collection]
            item = next((entry for entry in records if entry["id"] == item_id), None)
            if item:
                if subpath == "path":
                    return respond([item])
                if subpath == "download-ticket":
                    return respond({"url": f"/dl/{item_id}/" + "f" * 43})
                if subpath == "copy" and collection == "files" and method == "POST":
                    name = item["name"]
                    if any(f["folder_id"] == body["destination_id"] and f["name"] == name for f in self.files):
                        stem, ext = os.path.splitext(name)
                        name = f"{stem} (1){ext}"
                    copy = {**item, "id": str(UUID(int=1000 + len(self.files))), "folder_id": body["destination_id"],
                            "name": name, "starred": False}
                    self.files.insert(0, copy)
                    return respond(copy, 201)
                if subpath == "shares":
                    return respond({"url": self.base + "/s/synthetic-link", "expires_at": STAMP}, 201)
                if method == "PATCH":
                    item.update(body)
                if method == "DELETE":
                    records.remove(item)
                    return route.fulfill(status=204)
                return respond(item)
        if method == "POST" and re.fullmatch(r"trash/file/[\w-]+/restore", path):
            self.trash[:] = [item for item in self.trash if path.split("/")[2] != item["id"]]
            return respond({})
        return respond({"error": {"message": "Unknown fixture operation"}}, 404)

    def login(self, path, email=ADMIN):
        page = self.page
        page.goto(self.base + path)
        if path == "/":
            expect(page.locator("#login-submit")).to_be_visible()
            self.assertEqual(parse_qs(urlsplit(page.url).query), {"return": ["/"]})
        # Session bootstrap keeps the visible form inert until sign-in is ready.
        expect(page.locator("#login-form:not([inert])")).to_be_visible()
        page.locator("#email").fill(email)
        expect(page.locator("#email")).to_have_value(email)
        page.locator("#password").fill("synthetic-login")
        page.locator("#login-submit").click()
        expect(page).to_have_url(self.base + path)
        expect(page.locator("#profile-email")).to_have_text(email)
        if email == ADMIN:
            expect(page.locator("#admin-link")).to_have_attribute("href", "/admin")
            expect(page.locator("#admin-link")).not_to_have_attribute("hidden", "")
            if page.viewport_size["width"] >= 1024:
                expect(page.locator("#admin-link")).to_be_visible()
        else:
            expect(page.locator("#admin-link")).to_have_attribute("hidden", "")
            expect(page.locator("#admin-link")).to_be_hidden()

    def screenshot(self, name):
        if directory := os.environ.get("GCE_WORKSPACE_SCREENSHOTS"):
            self.page.evaluate("document.fonts.ready")
            self.page.screenshot(path=Path(directory) / f"{name}.png", animations="disabled")

    def actions(self, name):
        return self.page.get_by_role("button", name=f"Actions for {name}", exact=True)

    def item(self, name):
        # Previewable drive cards include the action in their accessible name.
        # The same entry in search is labelled with its filename.
        exact = self.page.get_by_role("button", name=name, exact=True)
        preview = self.page.get_by_role("button", name="Preview " + name, exact=True)
        return exact.or_(preview.and_(self.page.locator(".card-open")))

    def selected(self, *names):
        expect(self.page.locator(".is-selected :is(.card-open, .catalog-row-name)")).to_have_text(list(names))

    def marquee_corners(self, first, last):
        zone = self.page.locator("#drop-zone").bounding_box()
        start = first.bounding_box()
        end = last.bounding_box()
        return (zone["x"] + 3, start["y"] - 3), (end["x"] + end["width"] - 5, end["y"] + end["height"] - 3)

    def begin_marquee(self, start, end):
        self.page.mouse.move(*start)
        self.page.mouse.down()
        self.page.mouse.move(*end, steps=4)
        expect(self.page.locator("#selection-marquee")).to_be_visible()
        self.marquee_pointer_id = self.page.evaluate("marquee.pointerId")
        self.assertEqual(self.page.evaluate("getSelection().toString()"), "")

    def marquee_finished(self):
        page = self.page
        expect(page.locator("#selection-marquee")).to_be_hidden()
        self.assertTrue(page.evaluate("""() => marquee === null &&
            !document.getElementById('selection-bar').inert"""))
        if hasattr(self, "marquee_pointer_id"):
            self.assertFalse(page.locator("#drop-zone").evaluate("(zone, id) => zone.hasPointerCapture(id)", self.marquee_pointer_id))

    def test_archive_selection(self):
        self.uploads = []
        page = self.page
        self.folders[0]["starred"] = self.files[0]["starred"] = True
        self.login("/files")

        def download(button, kinds):
            with page.expect_download(timeout=5000) as pending:
                button.click()
            self.assertEqual(urlsplit(pending.value.url).path, "/dl/archives/" + "a"*43)
            method, path, body = self.writes[-1]
            self.assertEqual((method, path), ("POST", "archives/download-ticket"))
            self.assertCountEqual([row["kind"] for row in body["items"]], kinds)
            self.assertTrue(all(set(row) == {"kind", "id"} for row in body["items"]))

        folder, file = self.item("Archive"), self.item("Survey notes.txt")
        folder.click()
        action = page.locator("#selection-download")
        expect(action).to_be_visible()
        self.screenshot("zip-folder")
        download(action, ["folder"])
        file.click(modifiers=["Control"])
        self.screenshot("zip-mixed")
        file.click(button="right")
        menu = page.get_by_role("menuitem", name="Download", exact=True)
        expect(menu).to_be_visible()
        self.screenshot("zip-menu")
        download(menu, ["folder", "file"])
        page.goto(self.base + "/starred")
        page.locator("#theme-toggle").click()
        folder.click()
        file.click(modifiers=["Control"])
        self.screenshot("zip-starred")
        download(action, ["folder", "file"])
        page.locator("#global-search").fill("notes")
        expect(page.locator("#search-count")).to_have_text("2 results")
        file.click()
        self.item("Workshop notes.txt").click(modifiers=["Control"])
        download(page.locator("#search-download"), ["file", "file"])
        page.goto(self.base + "/trash")
        expect(page.locator("#search-download")).to_be_hidden()
        expect(action).to_be_hidden()

    def test_archive_validation(self):
        self.uploads = []
        page = self.page
        self.login("/files")
        self.item("Archive").click()
        action = page.locator("#selection-download")
        requested = []
        page.on("request", lambda r: requested.append(r.url) if "/dl/" in r.url else None)
        for url in ["https://example.invalid/dl/archives/" + "a"*43, "/dl/archives/" + "a"*43 + "?x=1",
                    "/dl/archives/short", "/dl/other/" + "a"*43]:
            self.archive_response = ({"url": url}, 201)
            with page.expect_response("**/archives/download-ticket"):
                action.click()
            expect(page.locator("#status")).to_have_text("Invalid archive download response.")
        for code, message in [(429, "<b>Busy</b>"), (413, "Archive exceeds selection, size or path limits. Download smaller groups.")]:
            self.archive_response = ({"error": {"message": message}}, code)
            action.click()
            expect(page.locator("#status")).to_have_text(message)
            expect(page.locator("#status b")).to_have_count(0)
        self.screenshot("zip-limit")
        self.assertFalse(requested)

    def test_archive_mobile(self):
        self.uploads = []
        context = self.browser.new_context(**{**self.context_options, "viewport": {"width": 390, "height": 844}}, has_touch=True)
        self.addCleanup(context.close)
        self.page = page = self.workspace_page(context)
        self.login("/files")
        page.locator("#selection-toggle").tap()
        self.item("Archive").tap()
        self.item("Survey notes.txt").tap()
        page.locator("#selection-overflow summary").tap()
        action = page.locator("#selection-download")
        expect(action).to_be_in_viewport()
        self.screenshot("zip-mobile")
        with page.expect_download(timeout=5000):
            action.tap()

    def test_batch_copy_and_group_drag(self):
        self.uploads = []
        page = self.page
        self.login("/files")
        self.actions("Survey notes.txt").click()
        copy = page.get_by_role("menuitem", name="Copy", exact=True)
        expect(copy).to_be_visible()
        self.screenshot("single-copy")
        copy.click()
        expect(page.locator("#item-title")).to_have_text("Copy file")
        page.get_by_role("button", name="Copy here").click()
        expect(page.locator("#status")).to_have_text("1 of 1 copied")
        expect(self.item("Survey notes (1).txt")).to_be_visible()
        self.item("Survey notes.txt").click()
        self.item("Workshop notes.txt").click(modifiers=["Control"])
        expect(page.locator("#selection-copy")).to_be_visible()
        self.screenshot("group-copy")
        page.locator("#selection-copy").click()
        expect(page.locator("#move-list")).to_contain_text("Archive")
        self.screenshot("destination")
        page.locator("#move-list button").first.click()
        page.locator("#item-submit").click()
        expect(page.locator("#status")).to_have_text("2 of 2 copied")
        self.assertEqual([body["destination_id"] for _, _, body in self.writes], [None] + [self.folders[0]["id"]] * 2)
        self.item("Design notes").click()
        self.item("Survey notes.txt").click(modifiers=["Control"])
        expect(page.locator("#selection-copy")).to_be_hidden()
        page.locator("#file-list .file-card").nth(1).drag_to(page.locator("#folder-list .file-card").first)
        expect(page.locator("#move-path")).to_have_text("My Drive / Archive")
        self.assertEqual(len(self.writes), 3)
        page.locator("#item-submit").click()
        expect(page.locator("#status")).to_have_text("2 of 2 moved")
        self.assertEqual([method for method, *_ in self.writes[-2:]], ["PATCH", "PATCH"])
        self.assertEqual(self.parents, ["root", "root"])

    def test_marquee_folder_group_drag(self):
        self.uploads = []
        page = self.page
        self.login("/files")
        cards = page.locator("#folder-list .file-card")
        expect(cards).to_have_count(6)
        self.begin_marquee(*self.marquee_corners(cards.first, cards.nth(1)))
        page.mouse.up()
        self.marquee_finished()
        self.selected("Archive", "Design notes")
        for action in ("copy", "share", "rename"):
            expect(page.locator("#selection-" + action)).to_be_hidden()
        expect(page.locator("#selection-download")).to_be_visible()
        cards.first.drag_to(cards.nth(2))
        expect(page.locator("#move-path")).to_have_text("My Drive / Field reports")
        page.locator("#item-cancel").click()
        self.selected("Archive", "Design notes")
        self.assertFalse(self.writes)

    def test_batch_virtual_sources(self):
        self.uploads = []
        page = self.page
        self.files[1]["folder_id"] = self.folders[0]["id"]
        for item in self.files[:2]:
            item["starred"] = True
        self.login("/starred")
        self.item("Survey notes.txt").click()
        self.item("Workshop notes.txt").click(modifiers=["Control"])
        self.item("Survey notes.txt").click(button="right")
        expect(page.get_by_role("menuitem")).to_have_text(["Download", "Copy", "Unstar"])
        page.get_by_role("menuitem", name="Copy", exact=True).click()
        page.locator("#item-submit").click()
        expect(page.locator("#status")).to_have_text("2 of 2 copied")
        expect(page.locator(".star-indicator")).to_have_count(2)
        page.locator("#global-search").fill("notes")
        expect(page.locator("#search-count")).to_have_text("4 results")
        self.item("Survey notes.txt").click()
        self.item("Workshop notes.txt").first.click(modifiers=["Control"])
        page.locator("#search-copy").click()
        expect(page.locator("#item-title")).to_have_text("Copy 2 items")
        page.keyboard.press("Escape")
        self.assertEqual(len(self.writes), 2)

    def test_batch_restore(self):
        self.uploads = []
        self.trash[0]["expires_at"] = "2026-12-18T12:00:00Z"
        self.trash.insert(1, {**self.trash[0], "name": "Sketch.txt", "original_path": "/Sketch.txt", "id": str(UUID(int=52))})
        self.trash.append({**self.trash[0], "name": "Nested.txt", "original_path": "/Archive/Nested.txt",
                           "independent": False, "id": str(UUID(int=53))})
        page = self.page
        self.login("/trash")
        page.locator("#theme-toggle").click()
        page.get_by_role("checkbox", name="Select Old notes.txt").check()
        page.get_by_role("checkbox", name="Select Nested.txt").check()
        restore = page.locator("#trash-restore-selected")
        expect(restore).to_be_hidden()
        page.get_by_role("checkbox", name="Select Nested.txt").uncheck()
        page.get_by_role("checkbox", name="Select Sketch.txt").check()
        expect(restore).to_have_text("Restore (2)")
        self.screenshot("group-restore")
        restore.click()
        page.locator("#restore-location").click()
        page.locator("#move-list button").first.click()
        page.locator("#item-submit").click()
        expect(page.locator("#status")).to_have_text("2 of 2 restored")
        self.assertEqual([body for _, _, body in self.writes],
                         [{"expected_deleted_at": STAMP, "destination_id": self.folders[0]["id"]}] * 2)
        expect(restore).to_be_hidden()

    def test_batch_partial_unknown_and_admission(self):
        self.uploads = []
        page = self.page
        self.login("/files")
        calls, reads = [], []
        page.on("request", lambda req: reads.append(req.url) if "files?folder_id=" + self.folders[0]["id"] in req.url else None)

        def copy(route):
            calls.append(route.request.url)
            if len(calls) == 1:
                return route.fallback()
            errors = {2: (409, "source_changed", "Source changed."),
                      3: (503, "resource_disk", "Not enough available disk space.")}
            if len(calls) == 4:
                return route.abort()
            status, code, message = errors[len(calls)]
            route.fulfill(status=status, json={"error": {"code": code, "message": message}})

        page.route("**/api/v1/files/*/copy", copy)
        page.locator("#file-more").click()
        self.item("Survey notes.txt").click()
        self.item("Inventory.txt").click(modifiers=["Shift"])
        for expected in ("1 of 5 copied · 2 failed · 2 not started", "0 of 5 copied · 1 unknown · 4 not started"):
            page.locator("#selection-copy").click()
            page.locator("#move-list button").first.click()
            page.locator("#item-submit").click()
            expect(page.locator("#item-error")).to_contain_text(expected)
            expect(page.locator("#item-submit")).to_be_disabled()
            if len(calls) == 3:
                expect(page.locator("#item-error")).to_contain_text("Not started · Reading list.txt, Inventory.txt")
                self.screenshot("partial-success")
            page.locator("#item-cancel").click()
        self.assertEqual(len(calls), 4)
        self.assertEqual(len(reads), 1)

    def test_batch_stop_and_navigation(self):
        self.uploads = []
        page = self.page
        self.login("/files")
        pending = []
        page.route("**/api/v1/files/*/copy", lambda route: pending.append(route))
        self.item("Survey notes.txt").click()
        self.item("Field log.txt").click(modifiers=["Shift"])
        for leave in (False, True):
            page.locator("#selection-copy").click()
            with page.expect_request("**/api/v1/files/*/copy"):
                page.locator("#item-submit").click()
            expect(page.locator("#batch-progress")).to_contain_text("1 of 3")
            if leave:
                page.evaluate("navigateTo('/')")
                expect(page.locator("#item-dialog")).to_be_hidden()
            else:
                page.locator("#item-cancel").click()
                expect(page.locator("#item-cancel")).to_contain_text("Stopping")
            self.assertEqual(len(pending), 1)
            pending.pop().fulfill(status=201, json=fixture_item(800, "copy", "file"))
            expect(page.locator("#status" if leave else "#item-error")).to_contain_text("1 of 3 copied · 2 not started")
            if not leave:
                page.locator("#item-cancel").click()
        self.assertFalse(pending)

    def test_batch_stale_picker_and_logout(self):
        page = self.page
        self.login("/files")
        self.item("Survey notes.txt").click()
        self.item("Workshop notes.txt").click(modifiers=["Control"])
        pending = []
        folders = "**/api/v1/folders?*"
        page.route(folders, lambda route: pending.append(route))
        with page.expect_request(folders):
            page.locator("#selection-copy").click()
        page.locator("#item-cancel").click()
        page.unroute(folders)
        page.locator("#selection-copy").click()
        expect(page.locator("#move-list")).to_contain_text("Archive")
        pending.pop().fulfill(json={"items": [fixture_item(900, "Stale", "folder")]})
        expect(page.locator("#move-list")).not_to_contain_text("Stale")
        other = self.workspace_page(self.context)
        other.goto(self.base + "/files")
        expect(other.locator("#profile-email")).to_have_text(ADMIN)
        copy = "**/api/v1/files/*/copy"
        page.route(copy, lambda route: pending.append(route))
        with page.expect_request(copy):
            page.locator("#item-submit").click()
        expect(page.locator("#batch-progress")).to_contain_text("1 of 2")
        other.locator("#sign-out").click()
        expect(page.locator("#login-submit")).to_be_visible()
        pending.pop().fulfill(status=201, json=fixture_item(901, "copy", "file"))
        self.login("/files", MEMBER)
        self.selected()
        expect(page.locator("#status")).not_to_contain_text("copied")
        self.assertFalse(pending)

    def test_batch_epoch_change(self):
        page = self.page
        self.login("/files")
        pending = []
        page.route("**/api/v1/files/*/copy", lambda route: pending.append(route))
        self.item("Survey notes.txt").click()
        self.item("Workshop notes.txt").click(modifiers=["Control"])
        page.locator("#selection-copy").click()
        with page.expect_request("**/api/v1/files/*/copy"):
            page.locator("#item-submit").click()
        expect(page.locator("#batch-progress")).to_contain_text("1 of 2")
        page.evaluate("localStorage.setItem('gce.session.epoch', 'fixture-new-owner')")
        pending.pop().fulfill(status=201, json=fixture_item(800, "copy", "file"))
        page.wait_for_function("() => activeBatch === null")
        self.assertFalse(pending)
        expect(page.locator("#status")).not_to_contain_text("copied")

    def test_batch_mobile_and_limits(self):
        self.uploads = []
        self.files.extend(fixture_item(i, f"Extra {i}", "file") for i in range(200, 300))
        self.file_page_size = 100
        context = self.browser.new_context(**{**self.context_options, "viewport": {"width": 390, "height": 844}}, has_touch=True)
        self.addCleanup(context.close)
        self.page = page = self.workspace_page(context)
        self.login("/files")
        page.locator("#selection-toggle").tap()
        self.item("Survey notes.txt").tap()
        self.item("Workshop notes.txt").tap()
        page.locator("#selection-overflow summary").tap()
        expect(page.locator("#selection-overflow button:visible")).to_have_text(["Download", "Copy", "Star"])
        self.screenshot("mobile-batch")
        page.locator("#selection-copy").tap()
        expect(page.locator("#item-title")).to_have_text("Copy 2 items")
        page.keyboard.press("Escape")
        page.set_viewport_size({"width": 1440, "height": 900})
        self.item("Survey notes.txt").click(modifiers=["Shift"])
        self.item("Extra 228").click(modifiers=["Shift"])
        expect(page.locator("#selection-copy")).to_be_hidden()
        expect(page.locator("#selection-move")).to_be_visible()
        page.keyboard.press("Control+a")
        expect(page.locator("#selection-total")).to_have_text("106 selected")
        for action in ("move", "delete", "copy", "star", "download"):
            expect(page.locator("#selection-" + action)).to_be_hidden()
        page.keyboard.press("Delete")
        expect(page.locator("#item-dialog")).to_be_hidden()
        self.assertFalse(self.writes)

    def test_workspace_action_matrix(self):
        self.uploads = []
        page = self.page
        rows = []
        for kind, items in (("file", self.files[:2]), ("folder", self.folders[:2])):
            for item in items:
                item["starred"] = True
                rows.append({**item, "kind": kind, "parent_id": None, "path": "/" + item["name"]})
        page.route("**/api/v1/search?*", lambda r: r.fulfill(json={"items": rows}))
        self.login("/files")
        for view in ("files", "starred"):
            page.locator(f'[data-catalog-view="{view}"]').click()
            for search in (False, True):
                if search:
                    page.locator("#global-search").fill("fixture")
                    expect(page.locator("#search-count")).to_have_text("4 results")
                for indices in ((0,), (2,), (0, 1), (2, 3), (0, 2)):
                    targets = [self.item(rows[i]["name"]) for i in indices]
                    targets[0].click()
                    if len(targets) > 1:
                        targets[1].click(modifiers=["Control"])
                    self.assertEqual(page.locator(".is-selected").count(), len(indices))
                    actions = {"download"}
                    if max(indices) < 2:
                        actions.add("copy")
                    if search:
                        self.assertEqual(set(page.locator("#search-copy:visible, #search-download:visible")
                                             .evaluate_all("bs => bs.map(b => b.id.slice(7))")), actions)
                        page.keyboard.press("Delete")
                        expect(page.locator("#item-dialog")).to_be_hidden()
                        continue
                    actions.add("unstar")
                    if view == "files" or len(indices) == 1:
                        actions.update(("move", "delete"))
                    if len(indices) == 1:
                        actions.add("rename")
                        if indices[0] == 0:
                            actions.add("share")
                    buttons = page.locator("[data-selection-action]:visible")
                    self.assertCountEqual(buttons.evaluate_all("bs => bs.map(b => b.dataset.selectionAction)"), actions)
                    targets[0].click(button="right")
                    menu = page.locator("#file-menu")
                    expect(menu).to_be_in_viewport(ratio=1)
                    visible = menu.locator("[data-menu-action]:visible").evaluate_all("bs => bs.map(b => b.dataset.menuAction)")
                    menu_actions = actions | ({"replace", "versions"} if indices == (0,) else set())
                    self.assertCountEqual([a for a in visible if a not in ("preview", "details", "open-folder")], menu_actions)
                    page.keyboard.press("Escape")
                    expect(menu).to_be_hidden()
                self.assertTrue(page.evaluate("document.documentElement.scrollWidth <= innerWidth"))
        self.assertFalse(self.writes)

    def test_starred_sidebar_actions(self):
        self.uploads = []
        self.folders[0]["starred"] = True
        page = self.page
        legacy = page.locator("#sidebar-actions")
        upload = page.locator('[data-directory-action="upload"]')
        create = page.locator("#directory-create summary")
        search = page.locator("#global-search")
        self.login("/starred")

        def check_starred():
            expect(page.locator('[data-catalog-view="starred"]')).to_have_attribute("aria-current", "page")
            expect(legacy).to_be_hidden()
            expect(upload).to_be_hidden()
            expect(create).to_be_hidden()

        expect(page.locator("html")).to_have_class("dark")
        check_starred()
        page.locator("#theme-toggle").click()
        expect(page.locator("html")).not_to_have_class("dark")
        check_starred()
        search.fill("notes")
        expect(page.locator("#catalog-heading")).to_have_text("Search results")
        check_starred()
        search.fill("")
        expect(self.item("Archive")).to_be_visible()

        page.locator('[data-catalog-view="files"]').click()
        expect(legacy).to_be_hidden()
        with page.expect_file_chooser():
            upload.click()
        create.click()
        page.locator('[data-directory-action="new-folder"]').click()
        expect(page.locator("#new-folder-name")).to_be_focused()
        page.locator("#new-folder-cancel").click()
        search.fill("notes")
        expect(page.locator("#search-count")).to_have_text("2 results")
        for view, title in (("search", "Search results"), ("shares", "Public links"), ("trash", "Trash")):
            if view != "search":
                page.locator(f'[data-catalog-view="{view}"]').click()
            expect(page.locator("#catalog-heading")).to_have_text(title)
            expect(page.locator("#catalog-results")).to_have_attribute("aria-busy", "false")
            expect(legacy).to_be_hidden()
            expect(upload).to_be_hidden()
            expect(create).to_be_hidden()
            self.screenshot("virtual-" + view)
        page.locator('[data-catalog-view="home"]').click()
        expect(legacy).to_be_hidden()
        expect(page.locator("#home-upload")).to_be_visible()
        expect(page.locator("#home-new-folder")).to_be_visible()

        page.set_viewport_size({"width": 390, "height": 844})
        page.locator("#sidebar-toggle").click()
        page.locator('[data-catalog-view="starred"]').click()
        for dark in (False, True):
            page.locator("#sidebar-toggle").click()
            expect(page.locator("#sidebar")).to_have_class(re.compile(r"\bis-open\b"))
            self.assertEqual(page.locator("html").evaluate("el => el.classList.contains('dark')"), dark)
            check_starred()
            page.locator("#sidebar-close").click()
            if not dark:
                page.locator("#theme-toggle").click()
        self.item("Archive").evaluate("""target => {
            const transfer = new DataTransfer();
            transfer.items.add(new File(['fixture'], 'external.txt'));
            target.dispatchEvent(new DragEvent('drop', {bubbles: true, cancelable: true, dataTransfer: transfer}));
        }""")
        expect(page.locator("#status")).to_have_text("The destination folder is unavailable.")
        self.assertFalse(self.writes)

    def test_starred_workspace(self):
        self.uploads = []
        page = self.page
        self.folders[0]["starred"] = self.files[0]["starred"] = True
        self.login("/files")
        expect(page.locator(".star-indicator")).to_have_count(2)
        self.screenshot("drive-stars")
        self.item("Archive").click()
        self.item("Workshop notes.txt").click(modifiers=["Control"])
        expect(page.locator("#selection-star")).to_be_visible()
        expect(page.locator("#selection-unstar")).to_be_visible()
        self.screenshot("mixed-stars")
        page.locator("#selection-star").click()
        expect(page.locator(".star-indicator")).to_have_count(3)
        expect(page.locator("#selection-star")).to_be_hidden()
        page.locator("#selection-unstar").click()
        expect(page.locator(".star-indicator")).to_have_count(1)
        self.actions("Design notes").click()
        page.get_by_role("menuitem", name="Star", exact=True).click()
        expect(page.locator(".star-indicator")).to_have_count(2)
        self.item("Survey notes.txt").click(button="right")
        page.get_by_role("menuitem", name="Unstar", exact=True).click()
        expect(page.locator(".star-indicator")).to_have_count(1)
        page.keyboard.press("Control+a")
        page.locator("#selection-star").click()
        expect(page.locator(".star-indicator")).to_have_count(9)
        page.locator('[data-catalog-view="starred"]').click()
        expect(page).to_have_url(self.base + "/starred")
        expect(page.locator("#directory-heading")).to_have_text("Starred")
        expect(page.locator(".file-card")).to_have_count(4)
        expect(page.locator(".file-card img")).to_have_count(0)
        page.keyboard.press("Control+a")
        expect(page.locator("#selection-scope")).to_have_text("Loaded items only")
        page.locator("#starred-more").click()
        expect(page.locator(".file-card")).to_have_count(8)
        expect(page.locator(".is-selected")).to_have_count(4)
        page.locator("#starred-more").click()
        expect(page.locator(".file-card")).to_have_count(9)
        page.locator("#clear-selection").click()
        self.screenshot("starred-dark")
        page.locator("#theme-toggle").click()
        self.screenshot("starred-light")
        page.locator("#view-toggle").click()
        cards = page.locator(".file-card")
        self.begin_marquee(*self.marquee_corners(cards.first, cards.nth(6)))
        page.mouse.up()
        self.marquee_finished()
        expect(page.locator(".is-selected")).to_have_count(7)
        for action in ("move", "delete", "star"):
            expect(page.locator("#selection-" + action)).to_be_hidden()
        page.keyboard.press("Delete")
        expect(page.locator("#item-dialog")).to_be_hidden()
        self.item("Archive").click(button="right")
        expect(page.get_by_role("menuitem")).to_have_text(["Download", "Unstar"])
        page.get_by_role("menuitem", name="Unstar").click()
        expect(page.locator(".file-card")).to_have_count(2)
        page.go_back()
        expect(page.locator("#directory-heading")).to_have_text("My Drive")
        expect(page.locator(".star-indicator")).to_have_count(2)
        page.go_forward()
        expect(page.locator("#directory-heading")).to_have_text("Starred")
        page.reload()
        expect(page.locator(".file-card")).to_have_count(2)
        self.item("Workshop notes.txt").click()
        page.keyboard.press("Control+a")
        page.locator("#selection-unstar").click()
        expect(page.locator("#starred-feedback")).to_contain_text("Star files")
        self.star_error = True
        page.reload()
        expect(page.locator("#starred-feedback")).to_contain_text("Could not load")
        self.star_error = False
        self.folders[-1].update(name="<img onerror=alert(1)>", starred=True)
        page.locator("#starred-more").click()
        expect(self.item("<img onerror=alert(1)>")).to_be_visible()
        expect(page.locator(".file-card img")).to_have_count(0)

    def test_starred_limits_and_lost_reply(self):
        self.uploads = []
        self.lost_star_reply = True
        self.folders.extend(fixture_item(i, f"Sample {i}", "folder") for i in range(500, 600))
        page = self.page
        self.login("/files")
        self.item("Archive").click()
        page.keyboard.press("Control+a")
        expect(page.locator("#selection-star")).to_be_hidden()
        expect(page.locator("#selection-scope")).to_contain_text("up to 100")
        self.item("Archive").click()
        page.locator("#selection-star").click()
        expect(page.locator("#status")).to_contain_text("unconfirmed")
        expect(page.locator(".star-indicator")).to_have_count(1)
        self.assertEqual(len(self.writes), 1)
        expect(page.locator("#selection-unstar")).to_be_visible()

    def test_starred_mobile_and_tabs(self):
        self.uploads = []
        for item in [*self.folders[:2], *self.files[:2]]:
            item["starred"] = True
        context = self.browser.new_context(**{**self.context_options, "viewport": {"width": 390, "height": 844}}, has_touch=True)
        self.addCleanup(context.close)
        self.page = page = self.workspace_page(context)
        self.login("/starred")
        expect(page.locator(".star-indicator")).to_have_count(4)
        self.screenshot("starred-mobile")
        other = self.workspace_page(context)
        other.goto(self.base + "/files")
        expect(other.locator(".star-indicator")).to_have_count(4)
        page.locator("#selection-toggle").tap()
        self.item("Archive").tap()
        self.item("Survey notes.txt").tap()
        page.locator("#selection-overflow summary").tap()
        expect(page.locator("#selection-overflow button:visible")).to_have_text(["Download", "Unstar"])
        page.locator("#selection-unstar").tap()
        expect(page.locator(".file-card")).to_have_count(2)
        expect(other.locator(".star-indicator")).to_have_count(2)
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth <= innerWidth"))

    def test_new_file(self):
        self.uploads = []
        page = self.page
        self.login("/files")
        self.item("Archive").dblclick()
        expect(page.locator("#directory-heading")).to_have_text("Archive")
        for mode in ("success", "lost-create", "lost-finalize", "failed", "unknown", "rejected"):
            self.new_file_mode = mode
            self.writes.clear()
            name = "Studio brief.txt" if mode == "success" else mode + ".txt"
            page.locator("#directory-create summary").click()
            if mode == "success":
                self.screenshot("create-dropdown")
            page.locator('[data-directory-action="new-file"]').click()
            field = page.locator("#rename-name")
            expect(field).to_be_focused()
            if mode == "success":
                field.fill(name)
                self.screenshot("new-file")
            field.fill("../invalid")
            page.locator("#item-submit").click()
            expect(page.locator("#item-error")).to_be_visible()
            self.assertFalse(self.writes)
            field.fill(name)
            page.locator("#item-form").evaluate("(form) => {form.requestSubmit(); form.requestSubmit()}")
            if mode == "rejected":
                expect(page.locator(".upload-result").last).to_contain_text("free disk space")
                self.assertEqual(len(self.writes), 1)
                continue
            if mode in ("failed", "unknown"):
                expected = "unconfirmed" if mode == "unknown" else "could not verify"
                expect(page.locator(".upload-result").last).to_contain_text(expected)
                expect(self.actions(name)).to_have_count(0)
            else:
                expect(self.item("Preview " + name)).to_be_visible()
            self.assertEqual([(m, p) for m, p, _ in self.writes],
                             [("POST", "upload-sessions"), ("POST", f"upload-sessions/{UUID(int=501)}/finalize")])
            self.assertEqual(self.writes[0][2]["size"], 0)
            self.assertEqual(self.writes[0][2]["folder_id"], self.folders[0]["id"])

    def test_marquee_grid_list_and_visuals(self):
        self.uploads = []
        video_dir = os.environ.get("GCE_MARQUEE_VIDEO")
        if video_dir:
            context = self.browser.new_context(**self.context_options, record_video_dir=video_dir,
                                               record_video_size=self.context_options["viewport"])
            self.addCleanup(context.close)
            self.page = self.workspace_page(context)
        page = self.page
        self.login("/files")
        folders = page.locator("#folder-list .file-card")
        files = page.locator("#file-list .file-card")
        expect(folders).to_have_count(6)
        expect(files).to_have_count(3)
        tl, br = self.marquee_corners(folders.first, folders.nth(1))
        first_y = folders.first.bounding_box()["y"]
        self.begin_marquee(tl, br)
        self.selected("Archive", "Design notes")
        self.assertAlmostEqual(folders.first.bounding_box()["y"], first_y, delta=0.5)
        expect(page.locator("#selection-bar")).to_be_hidden()
        self.screenshot("marquee-grid-dark")
        page.mouse.up()
        self.marquee_finished()
        expect(page.locator("#selection-total")).to_have_text("2 selected")
        expect(page.locator("#selection-scope")).to_have_text("Loaded items only")
        self.screenshot("marquee-committed")
        # A separate click on the same background must still clear selection.
        page.mouse.click(*tl)
        self.selected()

        page.locator("#theme-toggle").click()
        expect(page.locator("html")).not_to_have_class("dark")
        tl, br = self.marquee_corners(folders.first, folders.nth(1))
        # Start from gaps so all four diagonal directions begin on free space.
        tr = (folders.nth(2).bounding_box()["x"] - 3, tl[1])
        bl = (tl[0], folders.first.bounding_box()["y"] + folders.first.bounding_box()["height"] + 3)
        for start, end in [(tr, bl), ((tr[0], bl[1]), tl), (bl, tr), (tl, br)]:
            self.begin_marquee(start, end)
            self.selected("Archive", "Design notes")
            if start == tr:
                self.screenshot("marquee-grid-light")
            page.mouse.up()
            self.marquee_finished()

        self.click_marquee_background()
        tl, br = self.marquee_corners(folders.first, files.first)
        self.begin_marquee(tl, (folders.first.bounding_box()["x"] + 20, br[1]))
        self.selected("Archive", "資料とスケッチ", "Survey notes.txt")
        self.screenshot("marquee-mixed")
        page.mouse.up()
        expect(page.locator(".is-active .card-open")).to_have_text("Survey notes.txt")
        self.item("Field log.txt").click(modifiers=["Shift"])
        self.selected("Survey notes.txt", "Workshop notes.txt", "Field log.txt")
        page.locator("#view-toggle").click()
        tl, br = self.marquee_corners(folders.nth(4), files.first)
        self.begin_marquee((tl[0], tl[1] + 8), br)
        self.selected("Studio", "資料とスケッチ", "Survey notes.txt")
        self.screenshot("marquee-list")
        page.mouse.up()
        self.marquee_finished()

    def click_marquee_background(self):
        zone = self.page.locator("#drop-zone").bounding_box()
        self.page.mouse.click(zone["x"] + 3, zone["y"] + 8)

    def test_marquee_modifiers_shrink_threshold_and_escape(self):
        self.uploads = []
        page = self.page
        self.login("/files")
        folders = page.locator("#folder-list .file-card")
        self.item("Archive").click()
        self.item("Studio").click(modifiers=["Control"])
        tl, br = self.marquee_corners(folders.first, folders.nth(1))
        page.mouse.move(*tl)
        page.mouse.down()
        page.mouse.move(tl[0] + 4, tl[1])
        expect(page.locator("#selection-marquee")).to_be_hidden()
        self.selected("Archive", "Studio")
        page.mouse.up()
        self.selected()
        self.begin_marquee(tl, (tl[0] + 4, tl[1] + 3))
        page.mouse.up()
        self.marquee_finished()
        for modifiers in [("Control",), ("Meta",), ("Shift",), ("Control", "Shift")]:
            self.item("Archive").click()
            self.item("Studio").click(modifiers=["Control"])
            for key in modifiers:
                page.keyboard.down(key)
            self.begin_marquee(tl, br)
            for key in reversed(modifiers):
                page.keyboard.up(key)
            names = ("Archive", "Design notes", "Studio") if "Shift" in modifiers else ("Design notes", "Studio")
            self.selected(*names)
            expect(page.locator("#selection-total")).to_have_text("2 selected")
            self.assertTrue(page.locator("#selection-bar").evaluate("(bar) => bar.inert"))
            page.keyboard.press("Delete")
            expect(page.locator("#item-dialog")).to_be_hidden()
            page.mouse.move(folders.first.bounding_box()["x"] + 4, br[1])
            self.selected(*(("Archive", "Studio") if "Shift" in modifiers else ("Studio",)))
            page.mouse.move(*br)
            self.selected(*names)
            page.keyboard.press("Escape")
            self.marquee_finished()
            self.selected("Archive", "Studio")
            expect(page.locator(".is-active .card-open")).to_have_text("Studio")
            page.mouse.up()
            self.selected("Archive", "Studio")
        # Cards and their menu controls keep their own gesture handling.
        menu = self.actions("Archive")
        menu.hover()
        page.mouse.down()
        page.mouse.move(*br)
        expect(page.locator("#selection-marquee")).to_be_hidden()
        page.mouse.up()
        self.assertFalse(self.writes)

    def test_marquee_capture_layout_and_navigation_cancellation(self):
        self.uploads = []
        self.folder_page_size = 3
        page = self.page
        self.login("/files")
        folders = page.locator("#folder-list .file-card")
        self.item("Field reports").click()

        def begin():
            tl, br = self.marquee_corners(folders.first, folders.nth(1))
            self.begin_marquee(tl, br)
            self.selected("Archive", "Design notes")

        for cancel in [
            """() => dispatchEvent(new PointerEvent('pointercancel', {pointerId: marquee.pointerId}))""",
            "() => marquee.zone.releasePointerCapture(marquee.pointerId)",
            "() => window.dispatchEvent(new Event('blur'))",
            "() => document.getElementById('view-toggle').click()",
        ]:
            begin()
            page.evaluate(cancel)
            # Firefox delivers lostpointercapture at the next pointer event.
            point = folders.first.bounding_box()
            page.mouse.move(point["x"] - 3, point["y"] + 4)
            self.marquee_finished()
            page.mouse.up()
            self.selected("Field reports")
        begin()
        page.set_viewport_size({"width": 1200, "height": 850})
        self.marquee_finished()
        page.mouse.up()
        self.selected("Field reports")

        begin()
        page.evaluate("loadCatalogPage('folder')")
        self.marquee_finished()
        page.mouse.up()
        expect(folders).to_have_count(6)
        self.selected("Field reports")
        begin()
        page.evaluate("reloadListing('folder', null)")
        self.marquee_finished()
        page.mouse.up()
        expect(folders).to_have_count(3)
        self.selected("Field reports")
        begin()
        page.evaluate("navigateTo('/')")
        self.marquee_finished()
        page.mouse.up()
        expect(page.locator("#home-heading")).to_be_visible()
        self.selected()
        page.go_back()
        self.item("Field reports").click()
        begin()
        other = self.workspace_page(self.context)
        other.goto(self.base + "/files")
        expect(other.locator("#profile-email")).to_have_text(ADMIN)
        other.locator("#sign-out").click()
        expect(page.locator("#login-submit")).to_be_visible()
        page.mouse.up()
        self.login("/files", MEMBER)
        self.marquee_finished()
        self.selected()

    def test_marquee_autoscroll_loaded_only(self):
        self.uploads = []
        self.folders = []
        self.files = [fixture_item(2000 + i, f"Sample {i:03}.txt", "file") for i in range(120)]
        self.file_page_size = 100
        page = self.page
        self.login("/files")
        zone = page.locator("#drop-zone")
        cards = page.locator("#file-list .file-card")
        expect(cards).to_have_count(100)
        page.locator("#view-toggle").click()
        rect = zone.bounding_box()
        x = rect["x"] + 3
        start = (x, cards.first.bounding_box()["y"] - 3)
        end = (x + 160, rect["y"] + rect["height"] - 3)
        self.begin_marquee(start, end)
        page.wait_for_function("() => document.getElementById('drop-zone').scrollTop > 150")
        self.screenshot("marquee-autoscroll")
        expect(cards).to_have_count(100)
        page.mouse.up()
        self.marquee_finished()
        expect(page.locator("#selection-scope")).to_have_text("Loaded items only")
        zone.evaluate("(zone) => { zone.scrollTop = 850; }")
        self.begin_marquee((x, rect["y"] + 220), (x + 160, rect["y"] + 2))
        page.wait_for_function("() => document.getElementById('drop-zone').scrollTop < 700")
        page.keyboard.press("Escape")
        self.marquee_finished()
        page.mouse.up()

    def test_marquee_touch_scroll_and_keyboard_isolation(self):
        self.uploads = []
        self.folders = [fixture_item(1000 + i, f"Folder {i:03}", "folder") for i in range(70)]
        context = self.browser.new_context(**{**self.context_options, "viewport": {"width": 390, "height": 844}}, has_touch=True)
        self.addCleanup(context.close)
        self.page = page = self.workspace_page(context)
        self.login("/files")
        expect(page.locator("#folder-list .file-card")).to_have_count(70)
        if self.browser.browser_type.name == "chromium":
            cdp = context.new_cdp_session(page)
            cdp.send("Input.dispatchTouchEvent", {"type": "touchStart", "touchPoints": [{"x": 4, "y": 550}]})
            for y in range(525, 174, -25):
                cdp.send("Input.dispatchTouchEvent", {"type": "touchMove", "touchPoints": [{"x": 4, "y": y}]})
            cdp.send("Input.dispatchTouchEvent", {"type": "touchEnd", "touchPoints": []})
        else:
            # Playwright Firefox exposes taps but no native touch-move API.
            page.evaluate("""() => {
                const zone = document.getElementById('drop-zone');
                for (const [type, y] of [['pointerdown', 550], ['pointermove', 200], ['pointerup', 200]]) {
                    zone.dispatchEvent(new PointerEvent(type, {bubbles:true, pointerType:'touch',
                        isPrimary:true, buttons:type === 'pointerup' ? 0 : 1, clientX:4, clientY:y}));
                }
            }""")
            page.mouse.move(4, 540)
            page.mouse.wheel(0, 360)
        page.wait_for_function("() => document.getElementById('drop-zone').scrollTop > 100")
        self.marquee_finished()
        self.selected()
        page.locator("#global-search").fill("draft")
        page.locator("#global-search").press("Control+a")
        page.locator("#global-search").press("Backspace")
        expect(page.locator("#global-search")).to_have_value("")
        self.selected()

    def test_explorer_click_ranges_context_and_open(self):
        self.uploads = []
        # A file and folder may share a UUID. They must remain independent.
        self.files[0]["id"] = self.folders[0]["id"]
        page = self.page
        self.login("/files")
        first, last = self.item("Archive"), self.item("資料とスケッチ")
        survey, log = self.item("Survey notes.txt"), self.item("Field log.txt")
        first.click()
        self.selected("Archive")
        expect(page).to_have_url(self.base + "/files")
        survey.click()
        self.selected("Survey notes.txt")
        for modifier in ["Meta", "Control"]:
            first.click(modifiers=[modifier])
            self.selected("Archive", "Survey notes.txt")
            first.click(modifiers=[modifier])
            self.selected("Survey notes.txt")
        last.click()
        log.click(modifiers=["Shift"])
        self.selected("資料とスケッチ", "Survey notes.txt", "Workshop notes.txt", "Field log.txt")
        log.click()
        last.click(modifiers=["Shift"])
        self.selected("資料とスケッチ", "Survey notes.txt", "Workshop notes.txt", "Field log.txt")
        first.click()
        last.click(modifiers=["Control"])
        survey.click(modifiers=["Control", "Shift"])
        self.selected("Archive", "資料とスケッチ", "Survey notes.txt")
        log.click(modifiers=["Meta", "Shift"])
        self.selected("Archive", "資料とスケッチ", "Survey notes.txt", "Workshop notes.txt", "Field log.txt")
        first.click()
        last.click(modifiers=["Meta"])
        survey.click(modifiers=["Meta", "Shift"])
        self.selected("Archive", "資料とスケッチ", "Survey notes.txt")
        page.mouse.move(1100, 76)
        self.screenshot("grid-mixed")
        survey.click(button="right")
        self.selected("Archive", "資料とスケッチ", "Survey notes.txt")
        menu = page.locator("#file-menu")
        expect(menu.get_by_role("menuitem")).to_have_text(["Download", "Move selected", "Star", "Move selected to Trash"])
        self.screenshot("group-menu")
        page.keyboard.press("Escape")
        expect(survey).to_be_focused()
        self.selected("Archive", "資料とスケッチ", "Survey notes.txt")
        log.click(button="right")
        self.selected("Field log.txt")
        expect(menu.get_by_role("menuitem", name="Rename")).to_be_visible()
        page.keyboard.press("Escape")
        self.actions("Archive").click(modifiers=["Control"])
        self.selected("Field log.txt")
        page.keyboard.press("Escape")
        page.locator("#folders-heading").click()
        self.selected()
        history = page.evaluate("history.length")
        first.dblclick()
        expect(page.locator("#directory-heading")).to_have_text("Archive")
        self.assertEqual(page.evaluate("history.length"), history + 1)
        page.go_back()
        expect(first).to_be_visible()
        self.selected()
        page.go_forward()
        expect(page.locator("#directory-heading")).to_have_text("Archive")
        page.go_back()
        survey.dblclick()
        expect(page.locator("#preview-modal")).to_be_visible()
        expect(page.locator("#preview-file-name")).to_have_text("Survey notes.txt")
        page.keyboard.press("Escape")
        expect(page).to_have_url(self.base + "/files")
        self.assertFalse(self.writes)

    def test_explorer_keyboard_layout_and_isolation(self):
        self.uploads = []
        page = self.page
        self.login("/files")
        first, second = self.item("Archive"), self.item("Design notes")
        last = self.item("資料とスケッチ")
        first.click()
        page.keyboard.press("Meta+ArrowRight")
        expect(second).to_be_focused()
        self.selected("Archive")
        page.keyboard.press("Control+ArrowLeft")
        page.keyboard.press("Control+ArrowRight")
        expect(second).to_be_focused()
        expect(page.locator(".is-active .card-open")).to_have_text("Design notes")
        self.selected("Archive")
        self.screenshot("keyboard-focus")
        page.keyboard.press("ArrowLeft")
        page.keyboard.press("ArrowDown")
        expect(last).to_be_focused()
        page.keyboard.press("ArrowDown")
        expect(self.item("Survey notes.txt")).to_be_focused()
        page.keyboard.press("ArrowUp")
        expect(last).to_be_focused()
        page.keyboard.press("Shift+End")
        self.selected("資料とスケッチ", "Survey notes.txt", "Workshop notes.txt", "Field log.txt")
        page.locator("#view-toggle").click()
        expect(page.locator(".is-active .card-open")).to_have_text("Field log.txt")
        self.item("Field log.txt").press("Shift+ArrowUp")
        self.selected("資料とスケッチ", "Survey notes.txt", "Workshop notes.txt")
        page.mouse.move(1100, 76)
        self.screenshot("list-shift")
        page.keyboard.press("Shift+ArrowDown")
        page.keyboard.press("Home")
        expect(first).to_be_focused()
        page.keyboard.press("ArrowDown")
        page.keyboard.press("Shift+Home")
        self.selected("Archive", "Design notes")
        page.keyboard.press("Space")
        self.selected("Design notes")
        page.keyboard.press("Escape")
        self.selected()
        second.press("Space")
        page.keyboard.press("F2")
        field = page.locator("#rename-name")
        expect(field).to_be_focused()
        field.press("Control+a")
        field.press("Delete")
        expect(field).to_have_value("")
        self.selected("Design notes")
        page.keyboard.press("Escape")
        second.press("Delete")
        expect(page.locator("#item-cancel")).to_be_focused()
        page.keyboard.press("Escape")
        self.selected("Design notes")
        page.locator("#global-search").press("Control+a")
        page.locator("#view-grid").press("Space")
        self.selected("Design notes")
        second.press("Enter")
        expect(page.locator("#directory-heading")).to_have_text("Design notes")
        self.selected()
        self.assertFalse(self.writes)

    def test_explorer_partial_and_unknown_result(self):
        page = self.page
        self.login("/files")
        requests = []

        def trash(route):
            requests.append(route.request.url)
            if len(requests) == 1:
                return route.fallback()
            status = 409 if len(requests) == 2 else 503
            route.fulfill(status=status, json={"error": {"message": "Fixture failure"}})

        page.route("**/api/v1/folders/*", trash)
        self.item("Archive").click()
        self.item("Illustrations").click(modifiers=["Shift"])
        page.keyboard.press("Delete")
        expect(page.locator("#item-cancel")).to_be_focused()
        page.locator("#item-submit").click()
        expect(page.locator("#item-error")).to_contain_text("1 of 4 sent to Trash · 1 failed · 1 unknown · 1 not started")
        expect(page.locator("#item-submit")).to_be_disabled()
        page.locator("#item-cancel").click()
        self.selected("Design notes", "Illustrations")
        self.assertEqual(len(requests), 3)

    def test_explorer_pagination_replacement_and_stale_response(self):
        self.uploads = []
        self.folder_page_size = 3
        page = self.page
        self.login("/files")
        expect(page.locator(".file-card")).to_have_count(6)
        self.item("Field reports").click()
        page.keyboard.press("Control+a")
        expect(page.locator("#selection-count")).to_contain_text("6 selected")
        expect(page.locator("#selection-scope")).to_have_text("Loaded items only")
        page.locator("#folder-more").click()
        expect(page.locator(".file-card")).to_have_count(9)
        expect(page.locator(".is-selected")).to_have_count(6)
        expect(page.locator(".is-active .card-open")).to_have_text("Field reports")
        self.item("Survey notes.txt").click(modifiers=["Shift"])
        self.selected("Field reports", "Illustrations", "Studio", "資料とスケッチ", "Survey notes.txt")
        page.locator("#file-more").click()
        expect(self.item("Inventory.txt")).to_have_attribute("aria-pressed", "false")
        expect(page.locator("#selection-scope")).to_be_empty()
        self.item("Inventory.txt").press("Meta+a")
        expect(page.locator(".is-selected")).to_have_count(11)
        self.files.pop(0)
        page.evaluate("reloadListing('file', null)")
        expect(page.locator(".is-selected")).to_have_count(9)
        expect(page.locator("#selection-total")).to_have_text("9 selected")
        page.locator("#selection-toggle").click()
        page.locator("#select-loaded").click()
        expect(page.locator("#selection-total")).to_have_text("9 selected")
        expect(page.locator("#selection-scope")).to_have_text("Loaded items only")
        page.locator("#clear-selection").click()
        self.item("Archive").press("Control+a")
        # A late response deliberately ignores AbortSignal.
        page.evaluate("""() => {
            const original = window.fetch;
            window.fetch = (...args) => {
                if (!String(args[0].url || args[0]).includes('/api/v1/files?')) return original(...args);
                window.fetch = original;
                return new Promise(resolve => window.finishPage = () => resolve(Response.json({items: []})));
            };
            window.pendingPage = reloadListing('file', null);
        }""")
        page.wait_for_function("() => !!window.finishPage")
        expect(page.locator("#selection-total")).to_have_text("6 selected")
        self.item("Archive").dblclick()
        expect(page.locator("#directory-heading")).to_have_text("Archive")
        page.go_back()
        self.item("Workshop notes.txt").click()
        page.evaluate("() => { finishPage(); return pendingPage; }")
        self.selected("Workshop notes.txt")
        page.reload()
        expect(self.item("Archive")).to_be_visible()
        self.selected()

    def test_advanced_search_reset_and_late_page(self):
        page = self.page
        self.login("/files")
        page.evaluate("""() => {
            const read = api;
            api = async (path, options) => {
                const response = await read(path, options);
                if (path.includes("q=notes") && !window.releaseSearch) {
                    window.oldSearch = options.signal;
                    await new Promise(resolve => window.releaseSearch = resolve);
                }
                return response;
            };
        }""")
        bar = page.locator("#global-search")
        bar.fill("notes")
        page.wait_for_function("() => !!window.releaseSearch")
        toggle = page.locator("#filter-toggle")
        toggle.press("Enter")
        page.locator("#filter-form [name=q]").fill("")
        page.locator("#filter-form [name=type]").select_option("folder")
        page.locator("#filter-form [type=submit]").click()
        expect(toggle).to_be_focused()
        expect(page.locator("#search-count")).to_have_text("6 results")
        self.assertTrue(page.evaluate("oldSearch.aborted"))
        page.evaluate("releaseSearch()")
        expect(page.locator("#catalog-results .catalog-row")).to_have_count(6)
        expect(page.locator("#filter-summary")).to_contain_text("Folders")
        page.locator("#filter-summary button").click()
        expect(page.locator("#file-browser")).to_be_visible()
        expect(page.locator("#filter-summary")).to_be_hidden()
        expect(page.locator("#catalog-results .catalog-row")).to_have_count(0)
        expect(bar).to_have_value("")

    def test_explorer_search_epoch_and_logout(self):
        page = self.page
        self.login("/files")
        self.item("Archive").click()
        search = page.locator("#global-search")
        search.fill("notes")
        expect(page.locator("#search-count")).to_have_text("2 results")
        self.selected()
        self.item("Survey notes.txt").click()
        self.item("Workshop notes.txt").click(modifiers=["Control"])
        self.selected("Survey notes.txt", "Workshop notes.txt")
        page.keyboard.press("Delete")
        expect(page.locator("#item-dialog")).to_be_hidden()
        expect(page.locator("#selection-bar")).to_be_hidden()
        search.fill("log")
        expect(page.locator("#search-count")).to_have_text("1 result")
        self.selected()
        self.item("Field log.txt").press("Enter")
        expect(page.locator("#preview-modal")).to_be_visible()
        page.keyboard.press("Escape")
        expect(search).to_have_value("log")
        search.fill("")
        self.item("Archive").click()
        page.evaluate("window.dispatchEvent(new PageTransitionEvent('pageshow', {persisted:true}))")
        expect(self.item("Archive")).to_have_attribute("aria-pressed", "false")
        self.item("Archive").click()
        other = self.workspace_page(self.context)
        other.goto(self.base + "/files")
        expect(other.locator("#profile-email")).to_have_text(ADMIN)
        other.locator("#sign-out").click()
        expect(page.locator("#login-submit")).to_be_visible()
        self.login("/files", MEMBER)
        expect(self.item("Archive")).to_have_attribute("aria-pressed", "false")
        self.selected()

    def test_explorer_internal_and_external_drag(self):
        self.uploads = []
        page = self.page
        self.login("/files")
        source = page.locator("#file-list .file-card").first
        folder = page.locator("#folder-list .file-card").first
        self.item("Survey notes.txt").click()
        self.item("Design notes").click(modifiers=["Control"])
        source.drag_to(folder)
        expect(page.locator("#item-title")).to_have_text("Move 2 items")
        expect(page.locator("#move-path")).to_have_text("My Drive / Archive")
        page.keyboard.press("Escape")
        self.assertFalse(self.writes)
        self.selected("Design notes", "Survey notes.txt")
        folder.evaluate("""target => {
            const transfer = new DataTransfer();
            transfer.items.add(new File(['fixture'], 'external.txt'));
            for (const type of ['dragover', 'drop']) {
                target.dispatchEvent(new DragEvent(type, {bubbles:true, cancelable:true, dataTransfer:transfer}));
            }
        }""")
        expect(page.locator(".upload-result")).to_contain_text("quota")
        self.assertEqual(self.writes[0][2]["folder_id"], self.folders[0]["id"])
        self.item("Survey notes.txt").click()
        source.drag_to(folder)
        expect(page.locator("#status")).to_have_text("File moved.")
        expect(self.item("Survey notes.txt")).to_have_count(0)
        self.item("Archive").dblclick()
        expect(self.item("Survey notes.txt")).to_be_visible()
        source.drag_to(page.locator("#breadcrumbs button").first)
        expect(self.item("Survey notes.txt")).to_have_count(0)
        self.assertEqual([method for method, *_ in self.writes], ["POST", "PATCH", "PATCH"])

    def test_home_routes_and_quick_actions(self):
        page = self.page
        self.login("/")
        expect(page.locator("#home-storage-detail")).to_have_text("2 GiB used of 10 GiB")
        expect(page.locator("#home-storage-fill").locator("..")).to_have_attribute("aria-valuenow", "20")
        self.assertAlmostEqual(page.locator("#home-storage-text").bounding_box()["x"]
                               + page.locator("#home-storage-text").bounding_box()["width"],
                               page.locator("#home-storage-fill").locator("..").bounding_box()["x"]
                               + page.locator("#home-storage-fill").locator("..").bounding_box()["width"], delta=1)
        expect(page.locator("#home-transfers-status")).to_have_text("1 unfinished upload.")
        expect(page.locator("#home-files-list li")).to_have_count(5)
        self.screenshot("home-storage")
        page.locator("#home-transfers-open").click()
        expect(page.locator("#upload-results")).to_contain_text("Field archive.zip")
        page.locator("#upload-toggle").click()
        page.locator("#home-open-drive").click()
        expect(page).to_have_url(self.base + "/files")
        expect(page.locator("#directory-heading")).to_have_text("My Drive")
        page.go_back()
        expect(page.locator("#home-heading")).to_be_visible()
        page.go_forward()
        expect(page.locator("#file-list .file-card")).to_have_count(3)
        page.reload()
        expect(page.locator("#directory-heading")).to_have_text("My Drive")
        page.locator("#files-home").click()
        with page.expect_file_chooser():
            page.locator("#home-upload").click()
        expect(page).to_have_url(self.base + "/files")
        page.locator("#files-home").click()
        page.locator("#home-new-folder").click()
        expect(page.locator("#new-folder-name")).to_be_focused()
        page.locator("#new-folder-name").fill("Synthetic folder")
        page.locator("#new-folder-form button[type=submit]").click()
        expect(self.item("Synthetic folder")).to_be_visible()
        self.assertIn(("POST", "folders", {"name": "Synthetic folder", "parent_id": None}), self.writes)

    def test_home_loading_error_empty_and_member(self):
        page = self.page
        self.uploads = []
        self.latest_mode = "hold"
        self.login("/", MEMBER)
        expect(page.locator("#home-files-status")).to_have_text("Loading files…")
        self.assertIsNotNone(self.latest_pending)
        self.latest_pending.fulfill(status=503, json={"error": {"message": "Fixture unavailable"}})
        expect(page.locator("#home-files-status")).to_have_text("Could not load latest files.")
        self.latest_mode = "ready"
        page.locator("#home-files-retry").click()
        expect(page.locator("#home-files-status")).to_have_text("No files in My Drive root yet.")
        expect(page.locator("#home-transfers-status")).to_have_text("No unfinished uploads.")

    def test_selection_actions_grid_list_and_pagination(self):
        page = self.page
        self.uploads = []
        self.login("/files")
        toolbar = page.locator("#selection-bar")
        toggle = page.locator("#selection-toggle")
        toggle.click()
        expect(toolbar).to_be_hidden()
        expect(page.locator("#select-loaded")).to_be_visible()
        self.item("Design notes").click()
        expect(toolbar.get_by_role("button")).to_have_text(["", "Download", "Move", "Star", "Rename", "Move to Trash"])
        self.item("Field reports").click()
        expect(toolbar.get_by_role("button")).to_have_text(["", "Download", "Move", "Star", "Move to Trash"])
        page.locator("#file-more").click()
        self.item("Inventory.txt").click()
        expect(page.locator("#selection-count")).to_have_text("3 selected")
        expect(page.locator(".card-selection-mark:visible")).to_have_count(3)
        expect(toolbar.get_by_role("button")).to_have_text(["", "Download", "Move", "Star", "Move to Trash"])
        self.screenshot("grid-dark-selected")
        page.locator("#theme-toggle").click()
        expect(page.locator("html")).not_to_have_class("dark")
        page.mouse.move(1100, 76)
        self.screenshot("grid-light-selected")
        page.locator("#view-toggle").press("Enter")
        expect(self.item("Design notes")).to_have_attribute("aria-pressed", "true")
        expect(self.item("Inventory.txt")).to_have_attribute("aria-pressed", "true")
        expect(page.locator("#selection-count")).to_have_text("3 selected")
        self.screenshot("list-light-selected")
        page.locator("#theme-toggle").click()
        expect(page.locator("html")).to_have_class("dark")
        self.screenshot("list-dark-selected")

        toolbar.get_by_role("button", name="Move", exact=True).click()
        expect(page.locator("#item-title")).to_have_text("Move 3 items")
        expect(page.locator("#move-list")).to_contain_text("Archive")
        page.keyboard.press("Escape")
        expect(page.locator("#selection-move")).to_be_focused()
        toolbar.get_by_role("button", name="Clear selection").press("Enter")
        expect(toolbar).to_be_hidden()
        expect(toggle).to_be_focused()
        expect(page.locator(".is-selected")).to_have_count(0)

        toggle.click()
        self.item("Survey notes.txt").click()
        expect(toolbar.get_by_role("button")).to_have_text(["", "Share", "Download", "Move", "Copy", "Star", "Rename", "Move to Trash"])
        self.item("Workshop notes.txt").click()
        expect(toolbar.get_by_role("button")).to_have_text(["", "Download", "Move", "Copy", "Star", "Move to Trash"])
        self.item("Workshop notes.txt").click()
        with page.expect_download() as downloaded:
            page.locator("#selection-download").click()
        self.assertEqual(downloaded.value.suggested_filename, "workspace-fixture.txt")
        page.locator("#selection-share").click()
        expect(page.locator("#item-title")).to_have_text("Share file")
        page.locator("#item-submit").click()
        expect(page.locator("#share-link")).to_have_value(self.base + "/s/synthetic-link")
        page.locator("#share-done").click()
        expect(page.locator("#selection-share")).to_be_focused()
        page.locator("#selection-rename").click()
        expect(page.locator("#rename-name")).to_be_focused()
        page.wait_for_function("() => document.getElementById('item-dialog-icon').getBBox().width > 0")
        self.screenshot("rename-dialog")
        page.locator("#rename-name").fill("Survey revised.txt")
        page.locator("#item-submit").click()
        expect(self.item("Survey revised.txt")).to_have_attribute("aria-pressed", "true")
        page.locator("#selection-delete").click()
        expect(page.locator("#item-name")).to_have_text("Survey revised.txt")
        expect(page.locator("#delete-description")).to_contain_text("public links")
        expect(page.locator("#item-cancel")).to_be_focused()
        page.wait_for_function("() => document.getElementById('item-dialog-icon').getBBox().width > 0")
        self.screenshot("delete-confirmation")
        page.keyboard.press("Escape")
        self.assertFalse(any(method == "DELETE" for method, *_ in self.writes))
        expect(page.locator("#selection-delete")).to_be_focused()
        page.locator("#selection-delete").click()
        page.locator("#item-submit").click()
        expect(self.item("Survey revised.txt")).to_have_count(0)
        expect(toolbar).to_be_hidden()

        toggle.click()
        self.item("Field reports").click()
        self.item("Field log.txt").click()
        page.locator("#selection-move").click()
        page.locator("#move-list").get_by_role("button", name="Archive", exact=True).click()
        page.locator("#item-submit").click()
        expect(page.locator("#status")).to_have_text("2 of 2 moved")
        expect(self.item("Field reports")).to_have_count(0)
        expect(self.item("Field log.txt")).to_have_count(0)
        self.assertIn(("PATCH", f"folders/{UUID(int=3)}", {"parent_id": str(UUID(int=1))}), self.writes)
        self.assertIn(("PATCH", f"files/{UUID(int=22)}", {"folder_id": str(UUID(int=1))}), self.writes)

        toggle.click()
        self.item("Design notes").click()
        page.get_by_role("button", name="Home", exact=True).click()
        page.go_back()
        expect(page.locator("#file-browser")).to_be_visible()
        expect(toolbar).to_be_hidden()

    def menu_within_viewport(self):
        menu = self.page.locator("#file-menu")
        expect(menu).to_be_visible()
        bounds = menu.bounding_box()
        size = self.page.viewport_size
        self.assertGreaterEqual(bounds["x"], 7.5)
        self.assertGreaterEqual(bounds["y"], 7.5)
        self.assertLessEqual(bounds["x"] + bounds["width"], size["width"] - 7.5)
        self.assertLessEqual(bounds["y"] + bounds["height"], size["height"] - 7.5)

    def test_menus_trash_and_link(self):
        page = self.page
        self.uploads = []
        self.login("/files")
        menu = page.locator("#file-menu")
        folder = self.actions("Field reports")
        folder.click()
        self.menu_within_viewport()
        expect(menu.get_by_role("menuitem", name="Open folder")).to_be_focused()
        expect(menu.get_by_role("menuitem", name="Share")).to_have_count(0)
        self.screenshot("folder-context-menu")
        page.keyboard.press("End")
        expect(menu.get_by_role("menuitem", name="Move to Trash", exact=True)).to_be_focused()
        page.keyboard.press("ArrowDown")
        expect(menu.get_by_role("menuitem", name="Open folder")).to_be_focused()
        page.keyboard.press("Escape")
        expect(menu).to_be_hidden()
        expect(folder).to_be_focused()
        folder.click()
        menu.get_by_role("menuitem", name="Open folder").press("Enter")
        expect(page.locator("#directory-heading")).to_have_text("Field reports")
        page.go_back()
        expect(page.locator("#directory-heading")).to_have_text("My Drive")

        item = self.item("Survey notes.txt")
        item.press("Shift+F10")
        self.menu_within_viewport()
        self.screenshot("file-context-menu")
        expect(menu.get_by_role("menuitem", name="Preview")).to_be_focused()
        page.keyboard.press("ArrowDown")
        expect(menu.get_by_role("menuitem", name="Download")).to_be_focused()
        page.locator("#global-search").click()
        expect(menu).to_be_hidden()
        expect(page.locator("#global-search")).to_be_focused()
        item.click(button="right")
        self.menu_within_viewport()
        page.get_by_role("button", name="Link", exact=True).click()
        expect(menu).to_be_hidden()
        page.get_by_role("button", name="Revoke link for Published report.txt").click()
        expect(page.locator("#item-title")).to_have_text("Revoke public link")
        page.locator("#item-submit").click()
        expect(page.locator("#catalog-feedback")).to_have_text("No active public links.")

        page.get_by_role("button", name="Trash", exact=True).click()
        page.get_by_role("button", name="Empty Trash", exact=True).click()
        expect(page.locator("#trash-confirm")).to_have_text("Empty Trash")
        page.keyboard.press("Escape")
        page.get_by_role("button", name="Restore Old notes.txt").click()
        expect(page.locator("#item-title")).to_have_text("Restore file")
        expect(page.locator("#restore-description")).to_be_visible()
        page.locator("#item-cancel").click()
        page.get_by_role("checkbox", name="Select Discarded folder").check()
        page.get_by_role("button", name="Delete permanently (1)").click()
        expect(page.locator("#trash-dialog-description")).to_contain_text("can no longer be restored")
        expect(page.locator("#trash-cancel")).to_be_focused()
        page.keyboard.press("Escape")
        self.assertFalse(any(path == "trash/purge" for _, path, _ in self.writes))
        page.get_by_role("button", name="Delete permanently (1)").click()
        page.locator("#trash-confirm").click()
        expect(page.locator("#status")).to_have_text("Permanent cleanup scheduled.")
        self.assertIn(("POST", "trash/purge", {"items": [{"id": str(UUID(int=41)), "kind": "folder"}]}), self.writes)
        page.get_by_role("button", name="Restore Old notes.txt").click()
        page.locator("#item-submit").click()
        expect(page.locator("#catalog-feedback")).to_have_text("Trash is empty.")

    def test_mobile_contextual_ui(self):
        self.uploads = []
        context = self.browser.new_context(**{**self.context_options, "viewport": {"width": 390, "height": 844}}, has_touch=True)
        self.addCleanup(context.close)
        self.page = page = self.workspace_page(context)
        self.login("/files")
        self.item("Archive").click()
        self.selected("Archive")
        self.item("Archive").tap()
        expect(page.locator("#directory-heading")).to_have_text("Archive")
        page.go_back()
        expect(page.locator("#directory-heading")).to_have_text("My Drive")
        page.locator("#selection-toggle").tap()
        self.item("Workshop notes.txt").tap()
        self.item("Design notes").tap()
        self.selected("Design notes", "Workshop notes.txt")
        self.screenshot("mobile-selection")
        self.item("Design notes").tap()
        expect(page.get_by_role("button", name="Clear selection")).to_be_visible()
        toolbar = page.locator("#selection-bar")
        expect(toolbar).to_be_visible()
        page.set_viewport_size({"width": 320, "height": 700})
        self.assertLessEqual(toolbar.bounding_box()["height"], 58)
        page.set_viewport_size({"width": 390, "height": 844})
        self.assertLessEqual(toolbar.bounding_box()["height"], 58)
        overflow = page.locator("#selection-overflow")
        more = overflow.locator("summary")
        for target in (more, page.locator("#selection-move"), page.locator("#selection-delete"), page.locator("#clear-selection")):
            hit = target.bounding_box()
            self.assertGreaterEqual(min(hit["width"], hit["height"]), 44)
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth <= innerWidth"))
        self.screenshot("mobile-selection-toolbar")
        more.tap()
        expect(overflow.get_by_role("button")).to_have_text(["Share", "Download", "Copy", "Star", "Rename"])
        overflow.get_by_role("button", name="Rename").tap()
        expect(page.locator("#rename-name")).to_be_focused()
        page.keyboard.press("Escape")
        expect(more).to_be_focused()
        more.press("Enter")
        page.keyboard.press("Escape")
        self.assertFalse(overflow.evaluate("element => element.open"))
        expect(toolbar).to_be_visible()
        more.tap()
        page.locator("#global-search").tap()
        self.assertFalse(overflow.evaluate("element => element.open"))
        self.actions("Workshop notes.txt").tap()
        self.menu_within_viewport()
        self.screenshot("mobile-context-menu")
        page.keyboard.press("Escape")
        page.set_viewport_size({"width": 390, "height": 420})
        page.locator("#view-toggle").tap()
        self.actions("Archive").tap()
        self.menu_within_viewport()
        page.locator("#drop-zone").evaluate("(element) => { element.scrollTop = element.scrollHeight; }")
        expect(page.locator("#file-menu")).to_be_hidden()

    def test_responsive_names_marks_and_transfers(self):
        page = self.page
        long_name = "Экспедиционный отчёт — 調査記録 и дополнительные измерения.txt"
        self.files[0]["name"] = long_name
        self.files[1]["size_exact"] = "9223372036854775807"
        self.login("/files")
        expect(page.locator("#upload-details")).to_be_visible()
        page.locator("#selection-toggle").click()
        self.item("Design notes").press("Space")
        name = self.item("Preview " + long_name)
        expect(name).to_have_attribute("title", long_name)
        expect(name.locator(".file-extension")).to_have_text(".txt")
        card = name.locator("xpath=ancestor::div[contains(@class,'file-row')]")
        bounds = card.bounding_box()
        name.press("Space")
        expect(card.locator(".card-selection-mark")).to_be_visible()
        self.assertAlmostEqual(card.bounding_box()["height"], bounds["height"], delta=1)

        def verify_mark(card, file_layout):
            name, icon, mark, menu = (card.locator(selector).bounding_box() for selector in
                                      (".file-name", ".file-icon", ".card-selection-mark", ".file-card-actions"))
            if file_layout == "list":
                self.assertLessEqual(mark["x"] + mark["width"], icon["x"])
            else:
                self.assertLessEqual(name["x"] + name["width"], mark["x"])
                self.assertLessEqual(mark["x"] + mark["width"], menu["x"])
                if file_layout == "file":
                    self.assertLessEqual(icon["y"] + icon["height"], mark["y"])
                else:
                    self.assertLessEqual(icon["x"] + icon["width"], name["x"])

        folder = page.locator("#folder-list .file-card.is-selected")
        for width in (320, 390, 768, 1024, 1440):
            page.set_viewport_size({"width": width, "height": 700})
            page.locator("#view-grid").press("Enter")
            verify_mark(folder, "folder")
            verify_mark(card, "file")
            self.assertTrue(page.evaluate("() => [document.documentElement, document.getElementById('drop-zone')]"
                                          ".every(element => element.scrollWidth <= element.clientWidth)"))
            page.locator("#view-toggle").press("Enter")
            verify_mark(folder, "list")
            verify_mark(card, "list")
            self.assertTrue(page.evaluate("() => [document.documentElement, document.getElementById('drop-zone')]"
                                          ".every(element => element.scrollWidth <= element.clientWidth)"))
            if width >= 768:
                row_size = card.locator(".file-size").bounding_box()
                row_date = card.locator(".file-date").bounding_box()
                self.assertLessEqual(row_size["x"] + row_size["width"], row_date["x"])
                self.assertAlmostEqual(row_date["x"], page.locator("#file-list .file-date").nth(1).bounding_box()["x"], delta=1)
        page.set_viewport_size({"width": 390, "height": 844})
        page.locator("#clear-selection").click()
        page.get_by_role("button", name="Show more files").click()
        last = self.item("Preview Inventory.txt")
        last.scroll_into_view_if_needed()
        panel = page.locator("#upload-panel")
        workspace = page.locator("#drop-zone")
        for expanded in (True, False):
            alert = page.locator("#upload-toggle")
            expect(alert).to_have_attribute("aria-expanded", str(expanded).lower())
            last.scroll_into_view_if_needed()
            lower = last.bounding_box()
            self.assertLessEqual(lower["y"] + lower["height"], panel.bounding_box()["y"])
            self.assertGreaterEqual(lower["y"], workspace.bounding_box()["y"])
            self.actions("Inventory.txt").click()
            self.menu_within_viewport()
            page.keyboard.press("Escape")
            if expanded:
                self.screenshot("mobile-transfers-last-items")
                alert.click()


if __name__ == "__main__":
    unittest.main(verbosity=2)
