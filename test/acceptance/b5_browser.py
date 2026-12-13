#!/usr/bin/env python3
"""B5 folder UI regressions plus inherited B4 browser/session regressions.
Fresh Chromium contexts, controlled localhost HTTP only. Requires playwright and
system Chromium as described in b4_browser.py; no real data/services are used.
"""
from urllib.parse import parse_qs, urlsplit
import json
import uuid
import unittest

import b4_browser as b4
from workspace_browser import WorkspaceBrowser


class Handler(b4.Handler):
    def do_GET(self):
        parsed = urlsplit(self.path)
        backend = self.server.backend
        if parsed.path == "/api/v1/files":
            self.send(b'{"items":[]}')
        elif parsed.path == "/api/v1/folders":
            query = parse_qs(parsed.query)
            parent = query.get("parent_id", [""])[0]
            cursor = query.get("cursor", [""])[0]
            offset, limit = int(cursor or 0), int(query.get("limit", [1000])[0])
            backend.folder_calls.append((parent, offset, limit))
            if parent == backend.gate_parent and cursor == backend.gate_cursor:
                backend.entered.set()
                backend.release.wait(10)
            if backend.fail_page and offset:
                backend.fail_page = False
                self.send(b'{"error":{"message":"test page failure"}}', status=503)
                return
            total = backend.folder_count
            items = [{"id": str(uuid.UUID(int=i + 1)), "name": f"{parent or 'root'}-{i:06d}",
                      "created_at": "2026-11-07T00:00:00Z"} for i in range(offset, min(offset + limit, total))]
            next_cursor = str(offset + limit) if offset + limit < total else None
            self.send(json.dumps({"items": items, "next_cursor": next_cursor, "has_more": next_cursor is not None}).encode())
        else:
            super().do_GET()


class B5Browser(b4.B4Browser):
    def setUp(self):
        super().setUp()
        self.backend.folder_count = 5001
        self.backend.folder_calls = []
        self.backend.gate_parent = None
        self.backend.gate_cursor = None
        self.backend.fail_page = False
        self.server.RequestHandlerClass = Handler

    def prepare(self):
        self.a.evaluate("""document.body.innerHTML=`<div id="breadcrumbs"></div>
            <span id="folder-count"></span><div id="folder-list"></div>
            <button id="folder-more" hidden>Show more folders</button>
            <div id="file-count"></div><div id="file-list"></div><div id="status" hidden></div>`;""")
        self.a.add_script_tag(url=f"http://127.0.0.1:{self.server.server_port}/app.js")
        # Use the shipped card renderer's star indicator and navigation state.
        for script in ("starred.js", "navigation.js"):
            self.a.add_script_tag(path=b4.ROOT / "internal/web/static/js" / script)
        self.a.evaluate("document.getElementById('folder-more').addEventListener('click', () => loadCatalogPage('folder'))")

    def test_all_5001_folders_accessible_on_demand(self):
        self.prepare()
        self.a.evaluate("loadFolder(null)")
        self.assertEqual(len(self.backend.folder_calls), 1, "first page must not eagerly fetch the tree")
        self.assertEqual(self.a.locator(".folder-card").count(), 200)
        while not self.a.locator("#folder-more").is_hidden():
            before = len(self.backend.folder_calls)
            self.a.evaluate("Promise.all([loadCatalogPage('folder'), loadCatalogPage('folder')])")
            self.assertEqual(len(self.backend.folder_calls), before + 1, "double click must not duplicate requests")
        self.assertEqual(self.a.locator(".folder-card").count(), 5001)
        self.assertEqual(self.a.locator("#folder-count").inner_text(), "5001")
        self.assertEqual(len(self.backend.folder_calls), 26)
        self.assertTrue(all(limit == 200 for _, _, limit in self.backend.folder_calls))
        self.assertEqual(self.a.locator(".folder-card").last.locator(".file-name").inner_text(), "root-005000")

    def test_stale_initial_page_does_not_replace_navigation(self):
        self.prepare()
        self.backend.folder_count = 1001
        self.backend.gate_parent, self.backend.gate_cursor = "old", ""
        self.a.evaluate("window.oldDone=false;void loadFolder('old').finally(()=>oldDone=true)")
        self.assertTrue(self.backend.entered.wait(3))
        self.a.evaluate("loadFolder('new')")
        self.backend.release.set()
        self.a.wait_for_function("oldDone")
        self.assertTrue(self.a.locator(".file-name").first.inner_text().startswith("new-"))
        self.assertEqual(self.a.locator("#folder-count").inner_text(), "200")
        self.a.evaluate("loadCatalogPage('folder')")
        self.assertEqual(self.backend.folder_calls[-1], ("new", 200, 200))

    def test_stale_continuation_does_not_append_to_other_folder(self):
        self.prepare()
        self.a.evaluate("loadFolder('old')")
        self.backend.gate_parent, self.backend.gate_cursor = "old", "200"
        self.a.evaluate("window.oldDone=false;void loadCatalogPage('folder').finally(()=>oldDone=true)")
        self.assertTrue(self.backend.entered.wait(3))
        self.a.evaluate("loadFolder('new')")
        self.backend.release.set()
        self.a.wait_for_function("oldDone")
        self.assertEqual(self.a.locator(".folder-card").count(), 200)
        self.assertTrue(self.a.locator(".file-name").last.inner_text().startswith("new-"))

    def test_failed_continuation_is_retryable(self):
        self.prepare()
        self.a.evaluate("loadFolder(null)")
        self.backend.fail_page = True
        self.a.evaluate("loadCatalogPage('folder')")
        self.assertEqual(self.a.locator(".folder-card").count(), 200)
        self.assertTrue(self.a.locator("#folder-more").is_enabled())
        self.assertFalse(self.a.locator("#folder-more").is_hidden())
        self.a.evaluate("loadCatalogPage('folder')")
        self.assertEqual(self.a.locator(".folder-card").count(), 400)
        self.assertEqual(self.backend.folder_calls[-1], self.backend.folder_calls[-2])


if __name__ == "__main__":
    unittest.main(verbosity=2)
