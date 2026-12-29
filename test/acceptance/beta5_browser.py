#!/usr/bin/env python3
"""Beta 5 UI and operator acceptance on an isolated PostgreSQL and Go server."""
import json
import os
import signal
import subprocess
import time
import unittest

from playwright.sync_api import expect

from b7_e2e import BackendFixture, totp
from beta4_browser import small_file


class Beta5(BackendFixture):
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

    def open_as_user(self):
        self.login()
        return self.page.evaluate("session.read().access")

    def navigate(self, label):
        toggle = self.page.locator("#sidebar-toggle")
        if toggle.is_visible() and toggle.get_attribute("aria-expanded") == "false":
            toggle.press("Enter")
        self.page.get_by_role("navigation", name="Workspace", exact=True).get_by_role(
            "button", name=label, exact=True
        ).press("Enter")

    def action(self, name, action):
        trigger = self.page.get_by_role("button", name=f"Actions for {name}", exact=True)
        trigger.press("Enter")
        self.page.get_by_role("menuitem", name=action, exact=True).press("Enter")
        return trigger

    def test_global_search_page_states_cancellation_and_navigation(self):
        page = self.page
        token = self.open_as_user()
        status, body = self.request("/api/v1/folders", token=token, data={"name": "Needle folder"}, method="POST")
        self.assertEqual(status, 201)
        folder = json.loads(body)["id"]
        self.sql(f"""
            INSERT INTO files (owner_id,folder_id,name,mime,size,sha256,storage_key,created_at)
            SELECT '{self.owner}','{folder}','needle-' || i || '.txt','text/plain',0,
                   decode(repeat('00',32),'hex'),gen_random_uuid()::text,
                   statement_timestamp()+i*interval '1 second'
            FROM generate_series(1,151) i;
        """)
        search = page.get_by_role("searchbox")
        rows = page.locator("#catalog-results > li")
        feedback = page.locator("#catalog-feedback")
        page.evaluate("""() => {
            const real = window.fetch;
            window.searchRequests = [];
            window.fetch = request => {
                const url = new URL(request.url);
                if (url.pathname !== '/api/v1/search') { return real(request); }
                const term = url.searchParams.get('q');
                window.searchRequests.push(term);
                if (term === 'old') {
                    window.oldSignal = request.signal;
                    return new Promise(resolve => {
                        window.releaseSearch = () => resolve(Response.json({items: [{id: 'late', kind: 'file', name: 'Late file', path: '/Late file'}]}));
                    });
                }
                if (term === 'fail' && !window.searchFailed) {
                    window.searchFailed = true;
                    return Promise.resolve(Response.json({error: {message: 'Fixture failure'}}, {status: 503}));
                }
                return real(request);
            };
        }""")
        search.fill("n")
        search.fill("ne")
        search.fill("needle")
        expect(rows).to_have_count(50)
        expect(page.locator("#search-count")).to_have_text("50 loaded · More results available")
        self.assertEqual(page.evaluate("window.searchRequests"), ["needle"])
        more = page.get_by_role("button", name="Show more", exact=True)
        more.press("Enter")
        expect(rows).to_have_count(100)
        expect(rows.nth(50).get_by_role("button").first).to_be_focused()
        more.press("Enter")
        expect(rows).to_have_count(150)
        more.press("Enter")
        expect(rows).to_have_count(152)
        expect(page.locator("#search-count")).to_have_text("152 results")
        expect(rows.filter(has_text="needle-1.txt")).to_contain_text("/Needle folder/needle-1.txt")
        page.get_by_role("button", name="needle-1.txt", exact=True).press("Enter")
        expect(page.get_by_role("dialog", name="Text Preview", exact=True)).to_be_visible()
        expect(page.locator("#preview-file-name")).to_have_text("needle-1.txt")
        page.keyboard.press("Escape")
        expect(page.get_by_role("button", name="needle-1.txt", exact=True)).to_be_focused()
        page.get_by_role("button", name="Needle folder", exact=True).press("Enter")
        expect(page.locator("#directory-heading")).to_have_text("Needle folder")
        expect(page.locator("#directory-heading")).to_be_focused()
        expect(page.locator("#file-count")).to_have_text("100")

        search.fill("old")
        page.wait_for_function("() => typeof window.releaseSearch === 'function'")
        expect(feedback).to_have_text("Loading…")
        search.fill("fail")
        expect(feedback).to_contain_text("Fixture failure")
        self.assertTrue(page.evaluate("window.oldSignal.aborted"))
        page.evaluate("window.releaseSearch()")
        page.get_by_role("button", name="Retry", exact=True).press("Enter")
        expect(feedback).to_have_text("No matching files or folders.")
        expect(rows).to_have_count(0)
        search.press("Escape")
        expect(page.locator("#directory-heading")).to_be_visible()

    def test_trash_restore_and_manage_links_on_mobile(self):
        page = self.page
        token = self.open_as_user()
        status, outer = self.request("/api/v1/folders", token=token, data={"name": "Parent"}, method="POST")
        self.assertEqual(status, 201)
        parent = json.loads(outer)["id"]
        status, inner = self.request("/api/v1/folders", token=token, data={"name": "Nested", "parent_id": parent}, method="POST")
        self.assertEqual(status, 201)
        nested = json.loads(inner)["id"]
        page.reload()
        page.set_viewport_size({"width": 390, "height": 844})
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth <= innerWidth"))
        page.locator("#folder-list").get_by_role("button", name="Parent", exact=True).press("Enter")
        page.locator("#folder-list").get_by_role("button", name="Nested", exact=True).press("Enter")
        expect(page.locator("#directory-heading")).to_have_text("Nested")
        page.locator("#file-input").set_input_files(small_file("document.txt"))
        expect(page.locator("#file-count")).to_have_text("1")
        self.action("document.txt", "Share")
        menu = page.get_by_label("Link expires after")
        expect(menu).to_be_focused()
        menu.select_option("3600")
        with page.expect_response(lambda r: r.request.method == "POST" and r.url.endswith("/shares")) as created:
            page.get_by_role("button", name="Create link", exact=True).press("Enter")
        self.assertEqual(created.value.request.post_data_json, {"expires_in_seconds": 3600})
        link = page.get_by_role("textbox", name="Public link").input_value()
        self.assertEqual(page.request.get(link).status, 200)
        expect(page.get_by_role("link", name="Open public download")).to_have_attribute("href", link)
        page.get_by_role("button", name="Copy link").click()
        expect(page.locator("#share-feedback")).to_have_text("Link copied.")
        page.keyboard.press("Escape")

        page.get_by_role("navigation", name="Breadcrumb").get_by_role("button", name="My Drive").press("Enter")
        trigger = self.action("Parent", "Move to Trash")
        expect(page.locator("#delete-description")).to_contain_text("everything inside it")
        page.keyboard.press("Escape")
        expect(trigger).to_be_focused()
        self.action("Parent", "Move to Trash")
        page.get_by_role("button", name="Move to Trash", exact=True).press("Enter")
        expect(page.locator("#folder-count")).to_have_text("0")
        self.assertEqual(page.request.get(link).status, 404)
        self.navigate("Trash")
        expect(page.locator("#catalog-heading")).to_be_focused()
        expect(page.locator("#trash-quota")).to_contain_text("count toward storage")
        expect(page.locator("#catalog-results")).to_contain_text("/Parent/Nested/document.txt")

        page.get_by_role("button", name="Restore Nested", exact=True).press("Enter")
        page.get_by_role("button", name="Restore", exact=True).press("Enter")
        expect(page.get_by_role("alert", name="")).to_contain_text("choose a destination")
        expect(page.locator("#move-path")).to_be_focused()
        page.get_by_role("button", name="Restore here", exact=True).press("Enter")
        expect(page.get_by_role("button", name="Restore Nested", exact=True)).to_have_count(0)
        self.assertEqual(self.request(f"/api/v1/folders/{nested}", token=token)[0], 200)
        self.assertEqual(page.request.get(link).status, 404)
        page.get_by_role("button", name="Restore Parent", exact=True).press("Enter")
        page.get_by_role("button", name="Restore", exact=True).press("Enter")
        expect(page.locator("#catalog-feedback")).to_have_text("Trash is empty.")

        self.navigate("My Drive")
        page.locator("#folder-list").get_by_role("button", name="Nested", exact=True).press("Enter")
        self.action("document.txt", "Share")
        page.get_by_role("button", name="Create link", exact=True).press("Enter")
        active_link = page.get_by_role("textbox", name="Public link").input_value()
        page.keyboard.press("Escape")
        self.navigate("Link")
        revoke = page.get_by_role("button", name="Revoke link for document.txt", exact=True)
        revoke.press("Enter")
        page.keyboard.press("Escape")
        expect(revoke).to_be_focused()
        self.assertEqual(page.request.get(active_link).status, 200)
        revoke.press("Enter")
        page.get_by_role("button", name="Revoke", exact=True).press("Enter")
        expect(page.locator("#catalog-feedback")).to_have_text("No active public links.")
        self.assertEqual(page.request.get(active_link).status, 404)

    def test_operator_password_reset_revokes_sessions_and_keeps_totp(self):
        secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
        self.sql(f"UPDATE users SET otp_secret='{secret}' WHERE id='{self.owner}'")
        endpoint = "/api/v1/auth/login"

        def login(password, code=""):
            return self.request(endpoint, method="POST", data={
                "email": self.email, "password": password, "totp_code": code,
            })

        step = int(time.time()) // 30
        # The current step is retained in replay state across the password reset.
        old_code = totp(secret, step)
        status, body = login(self.password, old_code)
        self.assertEqual(status, 200)
        old = json.loads(body)
        replacement = "replacement password fixture"
        args = [str(self.binary), "user", "reset-password", "--email"]
        reset = subprocess.run(args + [self.email.upper(), "--password-stdin"], input=replacement+"\n",
                               text=True, capture_output=True, timeout=30, cwd=self.temp, env=self.environment)
        self.assertEqual(reset.returncode, 0, reset.stderr)
        self.assertNotIn(replacement, reset.stdout+reset.stderr)
        self.assertNotIn(secret, reset.stdout+reset.stderr)
        self.assertEqual(self.request("/api/v1/me", token=old["access_token"])[0], 401)
        self.assertEqual(self.request("/api/v1/auth/refresh", method="POST", data={"refresh_token": old["refresh_token"]})[0], 401)
        self.assertEqual(login(self.password)[0], 401)
        status, body = login(replacement, old_code)
        self.assertEqual(status, 403)
        self.assertIn(b"password_change_required", body)
        self.assertNotIn("access_token", json.loads(body))
        permanent = "permanent password fixture"

        def complete(code=""):
            return self.request("/api/v1/auth/password/complete", method="POST", data={
                "email": self.email, "temporary_password": replacement, "new_password": permanent,
                "totp_code": code,
            })

        # Start the completion checks with a fresh process-local login bucket.
        # The account's replay counter must survive the restart.
        self.restart_server()
        status, body = complete()
        self.assertEqual(status, 401)
        self.assertIn(b"invalid_otp", body)
        self.assertEqual(complete(old_code)[0], 401)
        current_code = totp(secret, max(step+1, int(time.time())//30))
        self.assertEqual(complete(current_code)[0], 200)
        self.assertEqual(login(replacement)[0], 401)
        missing = subprocess.run(args + ["missing@example.invalid", "--password-stdin"], input=replacement+"\n",
                                 text=True, capture_output=True, timeout=30, cwd=self.temp, env=self.environment)
        self.assertEqual(missing.returncode, 1)
        self.assertIn("user not found", missing.stderr)
        self.assertNotIn(replacement, missing.stdout+missing.stderr)


if __name__ == "__main__":
    def interrupted(_signal, _frame):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, interrupted)
    try:
        completed = unittest.main(verbosity=2, exit=False)
    finally:
        if hasattr(Beta5, "cleanup"):
            Beta5.cleanup.close()
    raise SystemExit(not completed.result.wasSuccessful())
