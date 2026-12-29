"""Workspace integration with the real App, disposable PostgreSQL and Local storage."""

import hashlib
import json
import os
import unittest
from unittest.mock import patch
from zipfile import ZIP_STORED, ZipFile

from playwright.sync_api import expect

from b7_e2e import BackendFixture, ROOT


class WorkspaceE2E(BackendFixture):
    access_token_ttl = "10m"

    @classmethod
    def setUpClass(cls):
        image = json.loads((ROOT / "scripts/ci/images.lock.json").read_text())["postgres16"]
        with patch.dict(os.environ, GOCLOUD_TEST_POSTGRES_IMAGE=image):
            super().setUpClass()
        print("PostgreSQL", cls.sql("SHOW server_version"), flush=True)

    @classmethod
    def launch_browser(cls):
        engine = os.environ.get("GCE_WORKSPACE_BROWSER", "chromium")
        if engine not in ("chromium", "firefox"):
            raise ValueError("Choose chromium or firefox")
        return getattr(cls.playwright, engine).launch()

    def item(self, name):
        # Previewable drive cards include the action in their accessible name.
        exact = self.page.get_by_role("button", name=name, exact=True)
        preview = self.page.get_by_role("button", name="Preview " + name, exact=True)
        return exact.or_(preview.and_(self.page.locator(".card-open")))

    def upload(self, name, data):
        self.page.locator("#file-input").set_input_files(
            {"name": name, "mimeType": "text/plain", "buffer": data})
        expect(self.item(name)).to_be_visible()

    def download(self):
        with self.page.expect_download() as received:
            self.page.locator("#selection-download").click()
        return received.value.path()

    def test_public_download_isolated(self):
        self.login()
        name, content = "Открытый.txt", "T07 public ✓".encode()
        self.upload(name, content)
        self.upload("private.txt", b"private")
        self.page.reload()
        self.item(name).click()
        self.page.locator("#selection-share").click()
        self.page.locator("#item-submit").click()
        expect(self.page.locator("#share-link")).to_be_visible()
        link = self.page.locator("#share-link").input_value()
        self.assertTrue(link.startswith(self.url + "/"))
        public = self.browser.new_context(accept_downloads=True)
        self.addCleanup(public.close)
        guest = public.new_page()
        self.assertEqual(guest.goto(link).status, 200)
        expect(guest.locator("body")).not_to_contain_text("private.txt")
        self.assertFalse(public.cookies())
        self.assertEqual(public.request.get(self.url + "/api/v1/files").status, 401)
        with guest.expect_download() as received:
            guest.get_by_role("link", name="Download file").click()
        self.assertEqual(received.value.suggested_filename, name)
        self.assertEqual(hashlib.sha256(received.value.path().read_bytes()).digest(),
                         hashlib.sha256(content).digest())
        self.assertTrue(guest.url == link)
        self.page.locator("#share-done").click()
        self.page.locator('[data-catalog-view="shares"]').click()
        self.page.get_by_role("button", name="Revoke link for " + name).click()
        self.page.locator("#item-submit").click()
        expect(self.page.locator("#item-submit")).not_to_be_visible()
        self.assertEqual(guest.reload().status, 404)
        for path in (link, link + "bad"):
            self.assertEqual(public.request.get(path + "?download=1").status, 404)
        self.page.goto(self.url + "/files")
        self.item(name).click()
        self.page.locator("#selection-share").click()
        self.page.locator("#item-submit").click()
        expect(self.page.locator("#share-link")).to_be_visible()
        expired = self.page.locator("#share-link").input_value()
        self.sql(f"""UPDATE shares SET expires_at=now()-interval '1 second'
            WHERE file_id IN (SELECT id FROM files WHERE owner_id='{self.owner}')""")
        self.assertEqual(guest.goto(expired).status, 404)
        self.assertEqual(public.request.get(expired + "?download=1").status, 404)

    def test_native_folder_and_mixed(self):
        self.login()
        page = self.page
        folder = "Пустая"
        page.locator("#directory-create summary").click()
        page.locator('[data-directory-action="new-folder"]').click()
        page.locator("#new-folder-name").fill(folder)
        page.locator("#new-folder-name").press("Enter")
        expect(self.item(folder)).to_be_visible()
        self.upload("空.txt", b"")
        self.upload("Résumé.txt", b"native")
        self.item(folder).click()
        for mixed in (False, True):
            expected = {folder + "/": b""}
            if mixed:
                for name, content in (("空.txt", b""), ("Résumé.txt", b"native")):
                    self.item(name).click(modifiers=["Control"])
                    expected[name] = content
            with page.expect_download() as received:
                page.locator("#selection-download").click()
            dl = received.value
            self.assertTrue(dl.url.startswith(self.url + "/dl/archives/"))
            self.assertEqual(dl.suggested_filename, "GoCloudEngine.zip")
            with ZipFile(dl.path()) as archive:
                self.assertIsNone(archive.testzip())
                self.assertCountEqual(archive.namelist(), expected)
                for name, content in expected.items():
                    self.assertEqual(hashlib.sha256(archive.read(name)).digest(),
                                     hashlib.sha256(content).digest())
            self.assertEqual(self.context.request.get(dl.url).status, 404)
            self.assertEqual(page.url, self.url + "/files")


    def test_workspace_lifecycle(self):
        self.login()
        page = self.page
        submit = page.locator("#item-submit")
        blank, doc, empty = "Blank.txt", "Résumé.txt", "空"
        data = "Пример · example".encode()
        for folder in ("Destination", empty):
            page.locator("#directory-create summary").click()
            page.locator('[data-directory-action="new-folder"]').click()
            page.locator("#new-folder-name").fill(folder)
            page.locator("#new-folder-name").press("Enter")
            expect(self.item(folder)).to_be_visible()
        page.locator("#directory-create summary").click()
        page.locator('[data-directory-action="new-file"]').click()
        page.locator("#rename-name").fill(blank)
        submit.click()
        self.item(blank).click()
        page.locator("#selection-star").click()
        expect(page.locator(".star-indicator")).to_have_count(1)
        page.locator("#selection-copy").click()
        submit.click()
        expect(page.locator("#status")).to_have_text("1 of 1 copied")
        expect(page.locator("#file-list .file-card")).to_have_count(2)
        self.assertEqual(self.sql(f"""SELECT count(DISTINCT id),count(DISTINCT storage_key),
            count(starred_at),sum(size) FROM files WHERE owner_id='{self.owner}'"""), "2|2|1|0")
        self.upload(doc, data)
        self.item(doc).click()
        self.assertEqual(self.download().read_bytes(), data)
        self.item(blank).click(modifiers=["Control"])
        self.item(empty).click(modifiers=["Control"])
        expect(page.locator("#selection-total")).to_have_text("3 selected")
        with ZipFile(self.download()) as archive:
            self.assertCountEqual(archive.namelist(), [blank, doc, empty + "/"])
            self.assertIsNone(archive.testzip())
            self.assertTrue(all(i.compress_type == ZIP_STORED for i in archive.infolist()))
            self.assertTrue(archive.getinfo(empty + "/").is_dir())
            for name, content in ((doc, data), (blank, b"")):
                self.assertEqual(hashlib.sha256(archive.read(name)).digest(), hashlib.sha256(content).digest())

        parents = []
        page.on("request", lambda r: parents.append(r.headers.get("if-source-parent"))
                if r.method in ("PATCH", "DELETE") and "/api/v1/" in r.url else None)
        page.locator("#selection-move").click()
        page.locator("#move-list").get_by_role("button", name="Destination").click()
        submit.click()
        expect(page.locator("#status")).to_have_text("3 of 3 moved")
        self.assertEqual(parents, ["root"] * 3)
        expect(page.locator(".is-selected")).to_have_count(0)
        for name in (doc, blank, empty):
            expect(self.item(name)).to_have_count(0)
        self.item("Destination").dblclick()
        expect(page.locator("#directory-heading")).to_have_text("Destination")
        self.item(blank).click()
        self.item(doc).click(modifiers=["Control"])
        self.item(empty).click(modifiers=["Control"])
        page.locator("#selection-delete").click()
        submit.click()
        expect(page.locator("#status")).to_have_text("3 of 3 sent to Trash")
        self.assertEqual(parents[3:], [page.url.rsplit("/", 1)[1]] * 3)
        expect(page.locator(".file-card")).to_have_count(0)
        page.locator('[data-catalog-view="trash"]').click()
        for name in (doc, blank):
            page.get_by_role("checkbox", name="Select " + name, exact=True).check()
        page.locator("#trash-restore-selected").click()
        submit.click()
        expect(page.locator("#status")).to_have_text("2 of 2 restored")
        expect(page.locator("#catalog-results input:checked")).to_have_count(0)
        expect(page.get_by_role("checkbox", name="Select " + empty)).to_be_visible()
        page.locator('[data-catalog-view="starred"]').click()
        self.item(blank).click()
        self.assertEqual(self.download().read_bytes(), b"")
        page.locator("#global-search").fill("Blank.txt")
        expect(page.locator("#search-count")).to_have_text("1 result")
        self.item(blank).click()
        expect(page.locator("#search-copy")).to_be_visible()
        expect(page.locator("#selection-move")).to_be_hidden()
        expect(page.locator("#catalog-results .star-indicator")).to_have_count(1)
        # Search has no mutation button for stars. Change the mark in a second tab.
        other = self.context.new_page()
        other.goto(self.url + "/starred")
        other.get_by_role("button", name=blank, exact=True).click()
        other.locator("#selection-unstar").click()
        expect(page.locator("#catalog-results .star-indicator")).to_have_count(0)
        page.get_by_role("button", name="Open containing folder for " + blank).click()
        expect(page.locator("#directory-heading")).to_have_text("Destination")
        expect(self.item(blank)).to_have_attribute("aria-pressed", "false")
        expect(page.locator(".star-indicator")).to_have_count(0)
        self.item(doc).click()
        self.assertEqual(self.download().read_bytes(), data)

    def test_partial_group_copy(self):
        self.login()
        page = self.page
        for name in ("One.txt", "Two.txt"):
            self.upload(name, b"abc")
        self.sql(f"UPDATE users SET quota_bytes=9 WHERE id='{self.owner}'")
        self.item("One.txt").click()
        self.item("Two.txt").click(modifiers=["Control"])
        page.locator("#selection-copy").click()
        page.locator("#item-submit").click()
        expect(page.locator("#item-error")).to_contain_text("1 of 2 copied · 1 failed")
        page.locator("#item-cancel").click()
        expect(page.locator("#file-list .file-card")).to_have_count(3)
        self.assertEqual(self.sql(f"""SELECT count(*),count(DISTINCT storage_key),sum(size)
            FROM files WHERE owner_id='{self.owner}'"""), "3|3|9")


if __name__ == "__main__":
    unittest.main(verbosity=2)
