#!/usr/bin/env python3
"""History, direct links and public 404s on the shipped app."""
import json
import os
import signal
import unittest
import uuid
from urllib.parse import parse_qs, urlencode, urlsplit

from playwright.sync_api import expect

from b7_e2e import BackendFixture, fill_login_email, small_pdf
from beta4_browser import small_file


class Navigation(BackendFixture):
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
        errors = []
        self.page.on("pageerror", lambda error: errors.append(str(error)))
        self.addCleanup(lambda: self.assertEqual(errors, []))

    def folder(self, name, parent=None):
        token = self.page.evaluate("session.read().access")
        status, data = self.request("/api/v1/folders", token=token, data={"name": name, "parent_id": parent}, method="POST")
        self.assertEqual(status, 201)
        return json.loads(data)["id"]

    def upload(self, file):
        self.page.locator("#file-input").set_input_files(file)
        expect(self.page.locator(".upload-result")).to_have_text("Uploaded")
        return self.sql(f"SELECT id FROM files WHERE owner_id='{self.owner}' ORDER BY created_at DESC LIMIT 1")

    def verify_route(self, path, heading, page=None):
        page = page or self.page
        expect(page).to_have_url(self.url + path)
        expect(page.get_by_role("heading", name=heading, exact=True)).to_be_visible()

    def test_folder_history_bookmark_and_auth_return(self):
        p = self.page
        self.login()
        parent = self.folder("Parent")
        child = self.folder("Child", parent)
        leaf = self.folder("Leaf", child)
        parent_path, child_path, leaf_path = (f"/folders/{item}" for item in (parent, child, leaf))
        p.reload()
        p.evaluate("window.documentMarker = true")
        original_count = p.evaluate("history.length")
        for label, path in (("Parent", parent_path), ("Child", child_path), ("Leaf", leaf_path)):
            p.locator("#folder-list").get_by_role("button", name=label, exact=True).press("Enter")
            self.verify_route(path, label)
        self.assertEqual(p.evaluate("history.length"), original_count + 3)
        self.assertTrue(p.evaluate("window.documentMarker"))
        p.go_back()
        self.verify_route(child_path, "Child")
        p.go_back()
        self.verify_route(parent_path, "Parent")
        p.go_forward()
        self.verify_route(child_path, "Child")
        p.go_forward()
        self.verify_route(leaf_path, "Leaf")
        self.assertEqual(p.evaluate("history.length"), original_count + 3)
        p.reload()
        self.verify_route(leaf_path, "Leaf")
        expect(p.get_by_role("navigation", name="Breadcrumb").get_by_role("button", name="Parent")).to_be_visible()
        # A document restored from the browser cache must respect a new login
        # epoch and rebuild the active route under the current credentials.
        p.evaluate("window.beforeCachedRestore = true")
        self.assertTrue(p.evaluate("credentials => session.login(credentials).then(res => res.ok)",
                                   {"email": self.email, "password": self.password}))
        with p.expect_event("load"):
            p.evaluate("window.dispatchEvent(new PageTransitionEvent('pageshow', {persisted:true}))")
        self.verify_route(leaf_path, "Leaf")
        self.assertTrue(p.evaluate("typeof window.beforeCachedRestore === 'undefined'"))
        direct = self.context.new_page()
        direct.goto(self.url + child_path)
        self.verify_route(child_path, "Child", direct)

        signed_out = self.browser.new_context()
        self.addCleanup(signed_out.close)
        bookmark = signed_out.new_page()
        bookmark.goto(self.url + leaf_path)
        expect(bookmark.get_by_role("button", name="Sign in")).to_be_visible()
        self.assertEqual(parse_qs(urlsplit(bookmark.url).query), {"return": [leaf_path]})
        fill_login_email(bookmark, self.email)
        bookmark.locator("#password").fill(self.password)
        bookmark.locator("#login-submit").press("Enter")
        self.verify_route(leaf_path, "Leaf", bookmark)
        self.assertNotIn("/login", bookmark.url)

        for link in ("//example.invalid", "https://example.invalid", "/files?token=bogus"):
            self.assertEqual(p.evaluate("link => loginReturnPath(link)", link), "/files")
        unsafe_return = self.url + "/login?" + urlencode({"return": "//example.invalid"})
        epoch = p.evaluate("session.read().epoch")
        p.goto(unsafe_return)
        self.verify_route("/files", "My Drive")
        self.assertEqual(p.evaluate("session.read().epoch"), epoch)

        fresh = self.browser.new_context()
        self.addCleanup(fresh.close)
        login = fresh.new_page()
        login.goto(unsafe_return)
        fill_login_email(login, self.email)
        login.locator("#password").fill(self.password)
        login.locator("#login-submit").press("Enter")
        self.verify_route("/files", "My Drive", login)

    def test_search_and_preview_follow_history(self):
        p = self.page
        self.login()
        parent = self.folder("Private Match")
        p.reload()
        parent_path = f"/folders/{parent}"
        p.locator("#folder-list").get_by_role("button", name="Private Match", exact=True).press("Enter")
        self.verify_route(parent_path, "Private Match")
        file_id = self.upload({"name": "Private Match.pdf", "mimeType": "application/pdf", "buffer": small_pdf()})
        file_path = f"/files/{file_id}"
        preview = p.get_by_role("button", name="Preview Private Match.pdf")
        p.evaluate("""id => {
            const real = window.fetch;
            window.fetch = request => {
                if (new URL(request.url).pathname !== '/api/v1/files/' + id || window.releasePreview) {
                    return real(request);
                }
                window.previewSignal = request.signal;
                return new Promise(resolve => {
                    window.releasePreview = async () => resolve(await real(request.url, { headers: request.headers }));
                });
            };
        }""", file_id)
        preview.press("Enter")
        p.wait_for_function("() => typeof window.releasePreview === 'function'")
        p.go_back()
        self.verify_route(parent_path, "Private Match")
        self.assertTrue(p.evaluate("window.previewSignal.aborted"))
        p.evaluate("window.releasePreview()")
        expect(p.get_by_role("dialog", name="Preview")).to_have_count(0)
        preview.press("Enter")
        expect(p).to_have_url(self.url + file_path)
        expect(p.get_by_role("dialog", name="Preview")).to_be_visible()
        p.go_back()
        self.verify_route(parent_path, "Private Match")
        expect(preview).to_be_focused()
        p.go_forward()
        expect(p).to_have_url(self.url + file_path)
        expect(p.locator("#pdf-page-info")).to_have_text("Page 1 of 2")
        p.keyboard.press("Escape")
        self.verify_route(parent_path, "Private Match")

        p.get_by_role("navigation", name="Breadcrumb").get_by_role("button", name="My Drive").press("Enter")
        self.verify_route("/files", "My Drive")
        count = p.evaluate("history.length")
        box = p.get_by_role("searchbox")
        for text in ("Pr", "Priv", "Private Match"):
            box.fill(text)
        expect(p.get_by_role("heading", name="Search results")).to_be_visible()
        self.assertEqual(p.url, self.url + "/files")
        self.assertEqual(p.evaluate("history.length"), count)
        self.assertNotIn("Private Match", p.evaluate("JSON.stringify(history.state)"))
        result = p.locator("#catalog-results").get_by_role("button", name="Private Match.pdf", exact=True)
        result.press("Enter")
        expect(p).to_have_url(self.url + file_path)
        expect(p.get_by_role("dialog", name="Preview")).to_be_visible()
        p.get_by_role("button", name="Close preview", exact=True).press("Enter")
        expect(p).to_have_url(self.url + "/files")
        expect(result).to_be_focused()
        p.locator("#catalog-results").get_by_role("button", name="Private Match", exact=True).press("Enter")
        self.verify_route(parent_path, "Private Match")
        p.go_back()
        expect(box).to_have_value("Private Match")
        expect(result).to_be_visible()

        direct = self.context.new_page()
        direct.goto(self.url + file_path)
        expect(direct.get_by_role("dialog", name="Preview")).to_be_visible()
        direct.get_by_role("button", name="Close preview", exact=True).press("Enter")
        self.verify_route(parent_path, "Private Match", direct)

    def test_missing_private_and_late_routes(self):
        p = self.page
        self.login()
        folder = self.folder("Delayed Folder")
        token = p.evaluate("session.read().access")
        p.reload()
        p.evaluate("""id => {
            const real = window.fetch;
            window.fetch = request => {
                if (new URL(request.url).pathname !== '/api/v1/folders/' + id + '/path') { return real(request); }
                window.delayedSignal = request.signal;
                return new Promise(resolve => {
                    window.replyToRoute = () => resolve(Response.json([{ id, name: 'Stale response' }]));
                });
            };
        }""", folder)
        p.locator("#folder-list").get_by_role("button", name="Delayed Folder", exact=True).press("Enter")
        p.wait_for_function("() => typeof window.replyToRoute === 'function'")
        p.get_by_role("button", name="Trash", exact=True).press("Enter")
        self.verify_route("/trash", "Trash")
        self.assertTrue(p.evaluate("window.delayedSignal.aborted"))
        p.evaluate("window.replyToRoute()")
        expect(p.get_by_text("Stale response", exact=True)).to_have_count(0)
        p.get_by_role("button", name="Link", exact=True).press("Enter")
        self.verify_route("/shares", "Public links")
        p.go_back()
        self.verify_route("/trash", "Trash")
        p.go_forward()
        self.verify_route("/shares", "Public links")

        foreign = str(uuid.uuid4())
        foreign_file = str(uuid.uuid4())
        self.sql(f"""
            INSERT INTO users (id,email,password_hash) VALUES ('{foreign}','fixture@example.invalid','not-a-login');
            INSERT INTO folders (id,owner_id,name) VALUES ('{foreign}','{foreign}','Foreign Folder');
            INSERT INTO files (id,owner_id,name,size,mime,sha256,storage_key)
                VALUES ('{foreign_file}','{foreign}','Foreign File',0,'text/plain',decode(repeat('00',32),'hex'),gen_random_uuid()::text);
        """)
        status, _ = self.request(f"/api/v1/folders/{folder}", token=token, method="DELETE")
        self.assertEqual(status, 204)
        for route, item in ((f"/folders/{folder}", "folder"), (f"/folders/{foreign}", "folder"),
                            (f"/folders/{uuid.uuid4()}", "folder"), (f"/files/{foreign_file}", "file")):
            p.goto(self.url + route)
            expect(p.locator("#route-message")).to_have_text(f"This {item} is unavailable.")
            expect(p.get_by_text("Foreign Folder", exact=True)).to_have_count(0)
            expect(p.get_by_text("Foreign File", exact=True)).to_have_count(0)
        p.get_by_role("button", name="Back to files", exact=True).press("Enter")
        self.verify_route("/files", "My Drive")
        response = p.request.get(self.url + f"/api/v1/folders/{foreign}/path",
                                 headers={"Authorization": "Bearer " + token, "Accept": "text/html"})
        self.assertEqual(response.status, 404)
        self.assertIn("application/json", response.headers["content-type"])

    def test_public_download_and_unavailable_page(self):
        p = self.page
        self.login()
        token = p.evaluate("session.read().access")
        file = {**small_file("shared.txt"), "buffer": b"share data".ljust(2048, b" ")}
        file_id = self.upload(file)
        status, data = self.request(f"/api/v1/files/{file_id}/shares", token=token, data={}, method="POST")
        self.assertEqual(status, 201)
        share = json.loads(data)
        link = share["url"]
        headers = {"Accept": "text/html"}
        response = p.request.get(link, headers=headers)
        self.assertEqual(response.status, 200)
        self.assertEqual(response.body(), file["buffer"])
        self.assertIn("attachment", response.headers["content-disposition"])
        self.assertEqual(p.request.head(link, headers=headers).status, 200)
        partial = p.request.get(link, headers={**headers, "Range": "bytes=0-1"})
        self.assertEqual(partial.status, 206)
        self.assertEqual(partial.body(), file["buffer"][:2])

        landing = p.goto(link)
        self.assertEqual(landing.status, 200)
        self.assertIn("text/html", landing.headers["content-type"])
        self.assertIn("no-store", landing.headers["cache-control"])
        self.assertNotIn(share["token"], landing.text())
        expect(p.get_by_role("heading", name=file["name"], exact=True)).to_be_visible()
        expect(p.locator("#public-file-size")).to_have_text("2 KiB")
        expect(p.locator("#public-size-exact")).to_have_text("2,048 B")
        expect(p.locator(".public-file-meta")).to_contain_text("text/plain")
        self.assertNotIn(self.email, landing.text())
        self.assertNotIn(file_id, landing.text())
        with p.expect_download() as downloading:
            p.get_by_role("link", name="Download file", exact=True).click()
        self.assertEqual(downloading.value.path().read_bytes(), file["buffer"])

        status, _ = self.request(f"/api/v1/shares/{share['id']}", token=token, method="DELETE")
        self.assertEqual(status, 204)
        self.assertEqual(p.request.head(link, headers=headers).status, 404)
        self.assertEqual(p.request.get(link, headers={"Accept": "application/json, text/html;q=0"}).json()["error"]["code"], "not_found")
        for dark in (False, True):
            p.evaluate("dark => localStorage.setItem('theme', dark ? 'dark' : 'light')", dark)
            response = p.goto(link)
            self.assertEqual(response.status, 404)
            self.assertIn("no-store", response.headers["cache-control"])
            self.assertIn("no-referrer", response.headers["referrer-policy"])
            expect(p.get_by_role("heading", name="This link is unavailable", exact=True)).to_be_visible()
            self.assertEqual(p.locator("html").evaluate("el => el.classList.contains('dark')"), dark)
            self.assertNotIn(share["token"], response.text())
        revoked_body = response.body()
        status, data = self.request(f"/api/v1/files/{file_id}/shares", token=token, data={}, method="POST")
        self.assertEqual(status, 201)
        expired = json.loads(data)
        self.sql(f"UPDATE shares SET expires_at=clock_timestamp()-interval '1 second' WHERE id='{expired['id']}'")
        p.set_viewport_size({"width": 320, "height": 640})
        expired_page = p.goto(expired["url"])
        self.assertEqual(expired_page.status, 404)
        self.assertEqual(expired_page.body(), revoked_body)
        expect(p.get_by_role("heading", name="This link is unavailable", exact=True)).to_be_visible()
        expect(p.get_by_role("link", name="Download file", exact=True)).to_have_count(0)
        self.assertTrue(p.evaluate("document.documentElement.scrollWidth <= innerWidth"))
        unknown = p.request.get(self.url + "/s/" + "A" * 43, headers=headers)
        self.assertEqual(unknown.status, 404)
        self.assertEqual(unknown.body(), revoked_body)


if __name__ == "__main__":
    def interrupted(_signal, _frame):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, interrupted)
    try:
        completed = unittest.main(verbosity=2, exit=False)
    finally:
        if hasattr(Navigation, "cleanup"):
            Navigation.cleanup.close()
    raise SystemExit(not completed.result.wasSuccessful())
