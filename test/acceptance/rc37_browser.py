#!/usr/bin/env python3
"""Exercise RC3.7 in Chromium or Firefox against the isolated backend fixture."""
import json
import os
from pathlib import Path
import time
import unittest
import uuid

from playwright.sync_api import expect

from b7_e2e import BackendFixture, fill_login_email, totp

ENGINE = os.environ.get("GCE_RC37_BROWSER", "chromium")
SECRET = "JBSWY3DPEHPK3PXP"
TEMPORARY = "fixture temporary password"
PERMANENT = "fixture replacement password"


class Administration(BackendFixture):
    access_token_ttl = "15m"

    @classmethod
    def launch_browser(cls):
        if ENGINE not in ("chromium", "firefox"):
            raise ValueError("GCE_RC37_BROWSER must select chromium or firefox")
        return getattr(cls.playwright, ENGINE).launch()

    def setUp(self):
        super().setUp()
        self.context.add_init_script(path=str(Path(__file__).with_name("browser_fixture.js")))
        self.dialog = self.page.locator("#admin-dialog")

    def sign_in(self, page, email, password, code=None, new_password=None):
        fill_login_email(page, email)
        page.locator("#password").fill(password)
        page.locator("#login-submit").click()
        if new_password:
            expect(page.get_by_role("heading", name="Change temporary password")).to_be_visible()
            self.assertIsNone(page.evaluate("session.read()"))
            page.locator("#new-password").fill(new_password)
            page.locator("#login-submit").click()
        if code:
            expect(page.locator("#totp-group")).to_be_visible()
            page.locator("#totp").fill(code)
            page.locator("#login-submit").click()

    def admin(self, mfa=True, path="/files"):
        self.sql("UPDATE users SET role='user' WHERE role='admin';")
        factor = f",otp_secret='{SECRET}'" if mfa else ""
        self.sql(f"UPDATE users SET role='admin'{factor} WHERE id='{self.owner}';")
        self.page.goto(self.url + path)
        self.page.wait_for_url("**/login**")
        self.sign_in(self.page, self.email, self.password, self.code() if mfa else None)
        self.page.wait_for_url(self.url + path)

    def code(self, fresh=False):
        if fresh:
            # Release the used step within this disposable DB. Production
            # requests still consume real TOTP steps and enforce replay rules.
            self.sql(f"UPDATE users SET otp_last_step=NULL WHERE id='{self.owner}';")
        return totp(SECRET, int(time.time()) // 30)

    def open(self, path, title):
        self.page.goto(self.url + path)
        expect(self.page.get_by_role("heading", name=title, exact=True)).to_be_visible()

    def confirm(self, action, code):
        self.dialog.get_by_label("Current password").fill(self.password)
        self.dialog.get_by_label("Six-digit authenticator code").fill(code)
        self.dialog.get_by_role("button", name="Confirm " + action).click()

    def done(self):
        expect(self.dialog).to_be_hidden()
        expect(self.page.locator("#admin-status")).to_contain_text("Operation completed")

    def capture(self, name):
        destination = os.environ.get("GCE_RC37_SCREENSHOTS")
        if destination:
            output = Path(destination)
            output.mkdir(parents=True, exist_ok=True)
            self.page.screenshot(path=output / f"{ENGINE}-{name}.png", animations="disabled")

    def test_direct_urls_visuals_pagination_and_rendering(self):
        self.admin()
        markup = '<img src=x onerror=alert(1)>'
        event_id = str(uuid.uuid4())
        self.sql(f"""
            INSERT INTO users(email,password_hash,quota_bytes) VALUES ('{markup}','unused',9223372036854775807);
            INSERT INTO users(email,password_hash)
                SELECT 'fixture-'||i||'@example.invalid','unused' FROM generate_series(1,21) AS i;
            INSERT INTO admin_audit(id,source,actor_id,target_id,action,new_email,new_quota_bytes)
                VALUES ('{event_id}','web','{self.owner}','{self.owner}','update_user','{markup}',9223372036854775807);
        """)
        expect(self.page.get_by_role("link", name="Administration")).to_be_visible()
        self.page.set_viewport_size({"width": 1440, "height": 900})
        self.page.get_by_role("link", name="Administration").click()
        expect(self.page.get_by_text("Ready", exact=True)).to_be_visible()
        self.capture("overview-desktop-light")
        for path, title in [("/admin/users", "Users"), ("/admin/storage", "Storage"),
                            ("/admin/security", "Security"), ("/admin/audit", "Audit log")]:
            self.open(path, title)
            expect(self.page.get_by_role("navigation", name="Administration").get_by_role("link", name=title)).to_have_attribute("aria-current", "page")
        self.page.get_by_label("Operation ID", exact=True).fill(event_id)
        expect(self.page.get_by_text("Email · " + markup)).to_be_visible()
        self.page.get_by_text("Quota · 8 EiB", exact=True).click()
        expect(self.page.get_by_text("Quota · 9,223,372,036,854,775,807 B", exact=True)).to_be_visible()
        expect(self.page.locator("#admin-content img")).to_have_count(0)
        self.page.get_by_role("combobox", name="Action", exact=True).select_option("revoke_session")
        expect(self.page.get_by_text("No matching events.")).to_be_visible()
        self.open("/admin/users", "Users")
        expect(self.page.get_by_role("button", name="Next")).to_be_enabled()
        self.page.get_by_role("button", name="Next").click()
        expect(self.page.get_by_text("Page 2", exact=True)).to_be_visible()
        self.page.get_by_role("button", name="Previous").click()
        expect(self.page.get_by_text("Page 1", exact=True)).to_be_visible()
        self.page.get_by_label("Search by email").fill(markup)
        expect(self.page.get_by_text(markup, exact=True)).to_be_visible()
        expect(self.page.locator("#admin-content img")).to_have_count(0)
        self.page.get_by_label("Search by email").fill("fixture-")
        expect(self.page.locator("#admin-content tbody tr").first).to_contain_text("fixture-")
        self.page.locator("#theme-toggle").click()
        self.capture("users-desktop-dark")
        self.page.set_viewport_size({"width": 390, "height": 844})
        nav = self.page.get_by_role("navigation", name="Administration")
        self.page.locator("#admin-menu-toggle").click()
        nav.get_by_role("link", name="Storage").click()
        expect(self.page.get_by_text("Unknown", exact=True).first).to_be_visible()
        self.assertTrue(self.page.evaluate("document.documentElement.scrollWidth === innerWidth"))
        self.capture("storage-mobile-dark")
        self.page.locator("#theme-toggle").click()
        self.page.locator("#admin-menu-toggle").click()
        nav.get_by_role("link", name="Security").click()
        expect(self.page.get_by_text("Active admins without TOTP")).to_be_visible()
        self.capture("security-mobile-light")
        self.assertEqual(self.page.evaluate("__gceBrowserFixture.snapshot().exceptions"), [])

    def test_admin_history_motion_and_mobile_focus(self):
        self.admin(path="/admin")
        page = self.page
        expect(page.get_by_text("Ready", exact=True)).to_be_visible()
        self.assertTrue(page.evaluate("""() => {
            const nav = document.getElementById("admin-nav");
            const main = document.getElementById("admin-title");
            nav.querySelector('[href="/admin/storage"]').click();
            const first = main.getAnimations()[0];
            nav.querySelector('[href="/admin/users"]').click();
            const second = main.getAnimations()[0];
            return first.playState === "idle" && first !== second && second.effect.getTiming().duration === 280;
        }"""))
        expect(page.get_by_role("heading", name="Accounts")).to_be_visible()
        page.evaluate("""() => {
            window.adminHistoryMotion = [];
            addEventListener("popstate", () => {
                const [motion] = document.getElementById("admin-title").getAnimations();
                window.adminHistoryMotion.push([location.pathname, motion?.effect.getTiming().duration ?? 0]);
            });
        }""")
        page.evaluate("history.back()")
        expect(page.get_by_role("heading", name="Account usage")).to_be_visible()
        page.evaluate("history.forward()")
        expect(page.get_by_role("heading", name="Accounts")).to_be_visible()
        self.assertEqual(page.evaluate("window.adminHistoryMotion"), [["/admin/storage", 280], ["/admin/users", 280]])
        page.emulate_media(reduced_motion="reduce")
        page.evaluate("history.back()")
        expect(page.get_by_role("heading", name="Account usage")).to_be_visible()
        self.assertEqual(page.evaluate("window.adminHistoryMotion.at(-1)"), ["/admin/storage", 0])
        page.evaluate("history.forward()")
        expect(page.get_by_role("heading", name="Accounts")).to_be_visible()

        page.set_viewport_size({"width": 320, "height": 740})
        menu = page.locator("#admin-menu-toggle")
        menu.click()
        expect(page.locator("#admin-nav a[aria-current=page]")).to_be_focused()
        page.keyboard.press("Escape")
        expect(menu).to_be_focused()
        filters = page.locator(".admin-facets > summary")
        filters.click()
        page.get_by_role("combobox", name="Role").select_option("admin")
        expect(filters).to_contain_text("(1)")
        page.keyboard.press("Escape")
        expect(filters).to_be_focused()

        row = page.get_by_role("row").filter(has_text=self.email)
        expect(row).to_be_visible()
        self.assertTrue(page.evaluate("""() => {
            const scroller = document.querySelector(".admin-table-scroll");
            return scroller.scrollWidth === scroller.clientWidth && document.documentElement.scrollWidth === innerWidth;
        }"""))
        actions = row.get_by_label("Actions for " + self.email)
        self.assertGreaterEqual(actions.bounding_box()["height"], 44)
        actions.press("Enter")
        row.get_by_role("button", name="Edit").click()
        expect(self.dialog.get_by_label("Email")).to_be_focused()
        page.keyboard.press("Escape")
        expect(actions).to_be_focused()

    def test_create_edit_replay_and_temporary_login(self):
        self.admin(path="/admin/users")
        email = "operations-" + uuid.uuid4().hex[:8] + "@example.invalid"
        self.page.get_by_role("button", name="Create account").click()
        self.dialog.get_by_label("Email").fill(email)
        self.dialog.get_by_label("Temporary password").fill(TEMPORARY)
        self.dialog.get_by_label("Custom storage limit").check()
        self.dialog.get_by_label("Quota unit").select_option("Bytes")
        self.dialog.get_by_label("Quota in bytes").fill("9223372036854775807")
        self.dialog.get_by_role("button", name="Continue").click()
        expect(self.dialog.get_by_label("Current password")).to_be_focused()
        used = int(self.sql(f"SELECT otp_last_step FROM users WHERE id='{self.owner}';"))
        self.confirm("create account", totp(SECRET, used))
        expect(self.dialog.get_by_role("alert")).to_contain_text("already been used")
        expect(self.dialog.get_by_label("Six-digit authenticator code")).to_have_value("")
        self.confirm("create account", self.code(fresh=True))
        self.done()

        with self.browser.new_context() as context:
            other = context.new_page()
            other.goto(self.url + "/admin/audit")
            other.wait_for_url("**/login?return=%2Fadmin%2Faudit")
            self.sign_in(other, email, TEMPORARY, new_password=PERMANENT)
            other.wait_for_url(self.url + "/admin/audit")
            expect(other.get_by_role("heading", name="Access denied")).to_be_visible()
            expect(other.get_by_role("navigation", name="Administration")).to_be_hidden()
            other.get_by_role("link", name="GoCloudEngine files").click()
            expect(other.locator("#folder-count")).to_have_text("0")
            expect(other.locator("#admin-link")).to_be_hidden()
            other.locator("#file-input").set_input_files({"name": "regression.txt", "buffer": b"RC3.7", "mimeType": "text/plain"})
            expect(other.get_by_text("regression.txt", exact=True).last).to_be_visible()
            transfer = other.locator(".transfer-row").filter(has_text="regression.txt")
            expect(transfer.locator(".upload-result")).to_have_text("Uploaded")

        updated = "changed-" + email
        self.page.get_by_label("Search by email").fill(email)
        row = self.page.get_by_role("row").filter(has_text=email)
        row.get_by_text("8 EiB", exact=True).click()
        expect(row.get_by_text("9,223,372,036,854,775,807 B", exact=True)).to_be_visible()
        row.get_by_role("button", name="Edit").click()
        self.dialog.get_by_label("Email").fill(updated)
        self.dialog.get_by_label("Role").select_option("admin")
        self.dialog.get_by_label("Status").select_option("true")
        self.dialog.get_by_label("Custom storage limit").check()
        self.dialog.get_by_label("Quota unit").select_option("Bytes")
        self.dialog.get_by_label("Quota in bytes").fill("0")
        self.dialog.get_by_role("button", name="Continue").click()
        self.confirm("update account", self.code(fresh=True))
        expect(self.dialog.get_by_role("alert")).to_contain_text("quota must cover used bytes")
        self.dialog.get_by_role("button", name="Back", exact=True).click()
        expect(self.dialog.get_by_label("Quota in bytes")).to_have_value("0")
        self.dialog.get_by_label("Quota in bytes").fill("9")
        self.dialog.get_by_role("button", name="Continue").click()
        self.confirm("update account", self.code(fresh=True))
        self.done()
        self.page.get_by_label("Search by email").fill(updated)
        row = self.page.get_by_role("row").filter(has_text=updated)
        expect(row).to_contain_text("Administrator")
        expect(row).to_contain_text("Blocked")
        expect(row).to_contain_text("9 B")
        self.page.get_by_role("combobox", name="Status", exact=True).select_option("false")
        expect(self.page.get_by_text("No matching accounts.")).to_be_visible()

    def test_generated_passwords_copy_visibility_and_cleanup(self):
        self.admin(path="/admin/users")
        page = self.page
        page.set_viewport_size({"width": 390, "height": 844})
        if ENGINE == "chromium":
            self.context.grant_permissions(["clipboard-read", "clipboard-write"], origin=self.url)
        create = page.get_by_role("button", name="Create account")
        create.click()
        password = self.dialog.get_by_label("Temporary password", exact=True)
        generate = self.dialog.get_by_role("button", name="Generate password")
        copy = self.dialog.get_by_role("button", name="Copy password")
        reveal = self.dialog.get_by_role("button", name="Show password")
        expect(copy).to_be_disabled()
        generate.focus()
        page.keyboard.press("Enter")
        first = password.input_value()
        self.assertRegex(first, r"^[0-9a-f]{32}$")
        expect(password).to_have_attribute("type", "password")
        page.keyboard.press("Tab")
        expect(reveal).to_be_focused()
        page.keyboard.press("Enter")
        expect(password).to_have_attribute("type", "text")
        self.dialog.get_by_role("button", name="Hide password").click()
        expect(password).to_have_attribute("type", "password")
        copy.click()
        if ENGINE == "chromium":
            expect(self.dialog.get_by_role("status")).to_have_text("Password copied.")
            self.assertEqual(page.evaluate("navigator.clipboard.readText()"), first)
        generate.click()
        generated = password.input_value()
        self.assertNotEqual(first, generated)
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth <= innerWidth"))
        page.evaluate("window.testPasswordInput = document.querySelector('#admin-temporary-password')")
        self.dialog.get_by_role("button", name="Cancel").click()
        self.assertEqual(page.evaluate("testPasswordInput.value"), "")
        self.assertEqual(page.evaluate("testPasswordInput.type"), "password")
        page.locator("#theme-toggle").click()
        create.click()
        expect(password).to_have_value("")
        generate.click()
        generated = password.input_value()
        email = "generated-" + uuid.uuid4().hex[:8] + "@example.invalid"
        self.dialog.get_by_label("Email").fill(email)
        self.dialog.get_by_role("button", name="Show password").click()
        page.evaluate("window.testPasswordInput = document.querySelector('#admin-temporary-password')")
        self.dialog.get_by_role("button", name="Continue").click()
        self.assertEqual(page.evaluate("testPasswordInput.type"), "password")
        self.dialog.get_by_role("button", name="Back", exact=True).click()
        expect(password).to_have_value(generated)
        self.dialog.get_by_role("button", name="Continue").click()
        self.confirm("create account", self.code(fresh=True))
        self.done()
        self.assertEqual(page.evaluate("testPasswordInput.value"), "")
        page.get_by_label("Search by email").fill(email)
        row = page.get_by_role("row").filter(has_text=email)
        expect(row).to_contain_text("Password change required")
        user_id = self.sql(f"SELECT id FROM users WHERE email='{email}';")
        with self.browser.new_context() as context:
            other = context.new_page()
            other.goto(self.url + "/login")
            self.sign_in(other, email, generated, new_password=PERMANENT)
            other.wait_for_url(self.url + "/")
            self.open("/admin/security?account_id=" + user_id, "Security")
            expect(page.get_by_text("Active", exact=True)).to_be_visible()
            page.get_by_role("button", name="Reset password").click()
            generate.click()
            replacement = password.input_value()
            self.assertRegex(replacement, r"^[0-9a-f]{32}$")
            copy.click()
            if ENGINE == "chromium":
                expect(self.dialog.get_by_role("status")).to_have_text("Password copied.")
                self.assertEqual(page.evaluate("navigator.clipboard.readText()"), replacement)
            page.evaluate("window.testPasswordInput = document.querySelector('#admin-temporary-password')")
            self.dialog.get_by_role("button", name="Continue").click()
            self.confirm("reset password", self.code(fresh=True))
            self.done()
            self.assertEqual(page.evaluate("testPasswordInput.value"), "")
            expect(page.get_by_text("No active sessions.")).to_be_visible()
            expect(page.get_by_text("Password change required", exact=True)).to_be_visible()
            self.restart_server()
            other.goto(self.url + "/login?return=%2Fsettings%2F2fa%23general")
            self.sign_in(other, email, replacement, new_password=PERMANENT + " again")
            other.wait_for_url(self.url + "/settings/2fa#general")
        # Only the test temporarily retains the detached input to check clearing.
        page.evaluate("delete window.testPasswordInput")

    def test_secure_account_deletion(self):
        self.admin(path="/admin/users")
        email = "deletion-" + uuid.uuid4().hex[:8] + "@example.invalid"
        target = self.sql(f"""
            INSERT INTO users(email,password_hash)
            SELECT '{email}',password_hash FROM users WHERE id='{self.owner}' RETURNING id;
        """).splitlines()[0]
        # Hold the committed operation in Deleting until the UI has observed it.
        self.sql(f"""
            CREATE FUNCTION browser_hold_account_deletion() RETURNS trigger LANGUAGE plpgsql AS $$
            BEGIN
                IF NEW.id='{target}' AND OLD.deletion_started_at IS NULL AND NEW.deletion_started_at IS NOT NULL THEN
                    NEW.deletion_next_at=clock_timestamp()+interval '1 hour';
                END IF;
                RETURN NEW;
            END $$;
            CREATE TRIGGER browser_hold_account_deletion BEFORE UPDATE ON users
                FOR EACH ROW EXECUTE FUNCTION browser_hold_account_deletion();
        """)
        try:
            page = self.page
            page.get_by_label("Search by email").fill(email)
            row = page.get_by_role("row").filter(has_text=email)
            expect(row).to_be_visible()
            page.set_viewport_size({"width": 390, "height": 844})
            page.locator("#theme-toggle").click()
            row.get_by_label("Actions for " + email).press("Enter")
            row.get_by_role("button", name="Delete account").click()
            expect(self.dialog.get_by_role("heading", name="Delete account")).to_be_visible()
            expect(self.dialog.get_by_text(email, exact=True)).to_be_visible()
            expect(self.dialog.get_by_text("This permanently removes", exact=False)).to_be_visible()
            expect(self.dialog.get_by_label("Current password")).to_be_focused()
            self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))
            page.keyboard.press("Escape")
            expect(row.get_by_label("Actions for " + email)).to_be_focused()
            row.get_by_label("Actions for " + email).press("Enter")
            row.get_by_role("button", name="Delete account").click()
            self.confirm("delete account", self.code(fresh=True))
            expect(self.dialog).to_be_hidden()
            expect(page.locator("#admin-status")).to_contain_text("Account deletion accepted")
            expect(row.get_by_text("Deleting", exact=True)).to_be_visible()
            expect(row.get_by_text("Cleanup in progress", exact=True)).to_be_visible()
            expect(row.get_by_role("button", name="Edit")).to_have_count(0)
            expect(row.get_by_role("button", name="Delete account")).to_have_count(0)
            self.open("/admin/security?account_id=" + target, "Security")
            expect(page.get_by_text("Deleting", exact=True)).to_be_visible()
            expect(page.get_by_role("button", name="Reset password")).to_have_count(0)
            self.sql(f"UPDATE users SET deletion_next_at=clock_timestamp() WHERE id='{target}';")
            deadline = time.monotonic() + 15
            while time.monotonic() < deadline:
                if self.sql(f"SELECT deleted_at IS NOT NULL AND email IS NULL FROM users WHERE id='{target}';") == "t":
                    break
                time.sleep(.2)
            else:
                self.fail("account deletion did not complete")
            self.open("/admin/users", "Users")
            page.get_by_label("Search by email").fill(email)
            expect(page.get_by_text("No matching accounts.")).to_be_visible()
            self.open("/admin/security?account_id=" + target, "Security")
            expect(page.get_by_text("Deleted", exact=True)).to_be_visible()
        finally:
            self.sql("DROP TRIGGER browser_hold_account_deletion ON users; DROP FUNCTION browser_hold_account_deletion();")

    def test_expired_confirmation_last_admin_and_unknown_commit(self):
        # Exercise an actual transition to unlimited, independent of the instance default.
        self.sql(f"UPDATE users SET quota_bytes=1073741824 WHERE id='{self.owner}'")
        self.admin(path="/admin/users")
        self.page.get_by_label("Search by email").fill(self.email)
        row = self.page.get_by_role("row").filter(has_text=self.email)
        edit = row.get_by_role("button", name="Edit")
        edit.click()
        self.page.keyboard.press("Escape")
        expect(edit).to_be_focused()
        row.get_by_role("button", name="Edit").click()
        self.dialog.get_by_label("Status").select_option("true")
        self.dialog.get_by_role("button", name="Continue").click()
        endpoint = "**/api/v1/admin/users/" + self.owner

        def expire(route):
            self.sql(f"UPDATE admin_confirmations SET expires_at=now()-interval '1 second' WHERE admin_id='{self.owner}';")
            route.continue_()

        self.page.route(endpoint, expire, times=1)
        self.confirm("update account", self.code(fresh=True))
        expect(self.dialog.get_by_role("alert")).to_contain_text("confirmation expired")
        self.confirm("update account", self.code(fresh=True))
        expect(self.dialog.get_by_role("alert")).to_contain_text("at least one active administrator")
        self.dialog.get_by_role("button", name="Back", exact=True).click()
        expect(self.dialog.get_by_label("Status")).to_have_value("true")
        self.dialog.get_by_label("Status").select_option("false")
        self.dialog.get_by_label("Unlimited storage").check()
        self.dialog.get_by_role("button", name="Continue").click()
        operations = []

        def unknown(route):
            response = route.fetch()
            self.assertEqual(response.status, 200)
            operation = self.sql(f"SELECT id FROM admin_audit WHERE target_id='{self.owner}' AND action='update_user' ORDER BY occurred_at DESC LIMIT 1;")
            operations.append(operation)
            route.fulfill(status=500, json={"error": {"code": "commit_outcome_unknown"}, "operation_id": operation})

        self.page.route(endpoint, unknown)
        self.confirm("update account", self.code(fresh=True))
        expect(self.dialog.get_by_role("heading", name="Check operation outcome")).to_be_visible()
        self.assertEqual(len(operations), 1)
        expect(self.dialog.get_by_text(operations[0], exact=True)).to_be_visible()
        expect(self.dialog.get_by_role("button", name="Confirm update account")).to_have_count(0)
        self.dialog.get_by_role("link", name="Check Audit log").click()
        expect(self.page.get_by_role("cell", name=operations[0])).to_be_visible()
        self.assertEqual(len(operations), 1)

    def test_reset_totp_password_and_revoke_sessions(self):
        self.admin(path="/admin/security")
        email = "secured-" + uuid.uuid4().hex[:8] + "@example.invalid"
        user_id = self.sql(f"""
            WITH created AS (
                INSERT INTO users(email,password_hash,otp_secret)
                SELECT '{email}',password_hash,'{SECRET}' FROM users WHERE id='{self.owner}' RETURNING id
            ) SELECT id FROM created;
        """)
        with self.browser.new_context() as context:
            other = context.new_page()
            other.goto(self.url + "/login")
            self.sign_in(other, email, self.password, self.code())
            other.wait_for_url(self.url + "/")
            self.open("/admin/security?account_id=" + user_id, "Security")
            expect(self.page.get_by_text("TOTP enabled", exact=True)).to_be_visible()
            self.page.get_by_role("button", name="Revoke", exact=True).click()
            self.confirm("revoke session", self.code(fresh=True))
            self.done()
            expect(self.page.get_by_text("No active sessions.")).to_be_visible()
            self.page.get_by_role("button", name="Reset password").click()
            self.dialog.get_by_label("Temporary password").fill(TEMPORARY)
            self.dialog.get_by_role("button", name="Continue").click()
            self.confirm("reset password", self.code(fresh=True))
            self.done()
            self.restart_server()  # Give this sign-in its own standard rate-limit window.
            self.sql(f"UPDATE users SET otp_last_step=NULL WHERE id='{user_id}';")
            other.goto(self.url + "/login?return=%2Fsettings%2F2fa%23general")
            self.sign_in(other, email, TEMPORARY, self.code(), PERMANENT)
            other.wait_for_url(self.url + "/settings/2fa#general")
            other.get_by_role("link", name="Back to files").click()
            expect(other.locator("#folder-count")).to_have_text("0")

        self.open("/admin/security?account_id=" + self.owner, "Security")
        self.page.get_by_role("button", name="Revoke all sessions").click()
        self.confirm("revoke all sessions", self.code(fresh=True))
        self.page.wait_for_url("**/login?return=%2Fadmin%2Fsecurity")

    def test_password_only_creation_and_profile(self):
        self.admin(mfa=False, path="/admin/users")
        page = self.page
        profile = page.locator(".admin-profile")
        expect(profile).to_have_attribute("href", "/settings/2fa#general")
        profile.focus()
        self.capture("profile-desktop")
        profile.press("Enter")
        expect(page.locator("#general")).to_be_visible()
        page.goto(self.url + "/admin/users")
        page.set_viewport_size({"width": 360, "height": 800})
        page.locator("#theme-toggle").click()
        for choice, expected in (("unlimited", "-1"), ("limited", "5368709120")):
            email = choice + "@example.invalid"
            page.get_by_role("button", name="Create account").click()
            expect(self.dialog.get_by_label("Unlimited storage")).to_be_checked()
            if choice == "limited":
                self.dialog.get_by_label("Custom storage limit").check()
                limit = self.dialog.get_by_label("Storage limit in GiB")
                for invalid in ("-2", "0", "8589934592", "1.5"):
                    limit.fill(invalid)
                    self.assertFalse(limit.evaluate("el => el.checkValidity()"))
                limit.fill("5")
                self.assertTrue(self.dialog.evaluate("el => el.scrollWidth <= el.clientWidth"))
                self.capture("create-mobile-dark")
            self.dialog.get_by_label("Email").fill(email)
            self.dialog.get_by_label("Temporary password").fill(TEMPORARY)
            self.dialog.get_by_role("button", name="Continue").click()
            expect(self.dialog.locator('[name="totp_code"]')).to_have_count(0)
            expect(self.dialog.get_by_role("link", name="Set up two-factor authentication")).to_have_count(0)
            self.capture("password-only-" + choice)
            self.dialog.get_by_label("Current password").fill(self.password)
            self.dialog.get_by_role("button", name="Confirm create account").click()
            self.done()
            self.assertEqual(self.sql(f"SELECT quota_bytes FROM users WHERE email='{email}' AND role='user'"), expected)
        page.locator("#admin-menu-toggle").click()
        self.assertTrue(profile.evaluate("el => el.scrollWidth <= el.clientWidth"))
        self.capture("profile-mobile-dark")
        page.locator(".admin-avatar").click()
        expect(page.locator("#general")).to_be_visible()
        page.goto(self.url + "/files")
        page.locator("#sidebar-toggle").click()
        page.locator("#profile-email").click()
        expect(page.locator("#general")).to_be_visible()
        page.goto(self.url + "/files")
        page.locator("#sidebar-toggle").click()
        page.get_by_role("button", name="Sign out").click()
        page.wait_for_url(self.url + "/login")
        self.assertIsNone(page.evaluate("session.read()"))

    def test_totp_required_and_role_loss(self):
        self.admin(mfa=False, path="/admin/users")
        self.page.get_by_role("button", name="Create account").click()
        self.dialog.get_by_label("Role").select_option("admin")
        self.dialog.get_by_label("Email").fill("needs-totp@example.invalid")
        self.dialog.get_by_label("Temporary password").fill(TEMPORARY)
        self.dialog.get_by_role("button", name="Continue").click()
        self.confirm("create account", "000000")
        expect(self.dialog.get_by_role("alert")).to_contain_text("Enable two-factor authentication")
        self.dialog.get_by_role("link", name="Set up two-factor authentication").click()
        self.page.wait_for_url("**/settings/2fa?return=%2Fadmin%2Fusers")
        self.open("/admin", "Overview")
        self.sql(f"UPDATE users SET role='user' WHERE id='{self.owner}';")
        self.page.get_by_role("button", name="Refresh").click()
        self.page.wait_for_url("**/login?return=%2Fadmin")
        self.sign_in(self.page, self.email, self.password)
        expect(self.page.get_by_role("heading", name="Access denied")).to_be_visible()
        epoch = self.page.evaluate("session.read().epoch")
        self.page.goto(self.url + "/login?return=%2F%2Fexample.invalid")
        self.page.wait_for_url(self.url + "/files")
        expect(self.page.locator("#admin-link")).to_be_hidden()
        self.assertEqual(self.page.evaluate("session.read().epoch"), epoch)

    def test_ordinary_account_cannot_open_administration(self):
        self.login()
        expect(self.page.locator("#profile-email")).to_have_text(self.email)
        expect(self.page.locator("#admin-link")).to_be_hidden()
        admin_requests = []
        self.page.on("request", lambda request: admin_requests.append(request.method)
                     if "/api/v1/admin/" in request.url else None)
        self.page.goto(self.url + "/admin")
        expect(self.page.get_by_role("heading", name="Access denied")).to_be_visible()
        expect(self.page.locator("#admin-nav")).to_be_hidden()
        expect(self.page.locator("#admin-content")).to_be_empty()
        self.assertEqual(admin_requests, [])
        status = self.page.evaluate("fetchWithAuth('/api/v1/admin/overview').then(response => response.status)")
        self.assertEqual(status, 403)


if __name__ == "__main__":
    unittest.main()
