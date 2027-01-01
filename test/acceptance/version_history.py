"""Loopback-only real backend. Run with the Playwright interpreter and engine argument."""
import os
import secrets
import sys
import unittest
from pathlib import Path
from b7_e2e import BackendFixture, expect, command

engine = sys.argv.pop(1)
assert engine in ("chromium", "firefox")


class Versions(BackendFixture):
    access_token_ttl = "20m"
    chunk_bytes = str(1 << 20)
    max_upload_bytes = str(16 << 20)

    @classmethod
    def launch_browser(cls):
        if engine == "chromium":
            return cls.playwright.chromium.launch(channel="chromium", ignore_default_args=["--disable-back-forward-cache"])
        return cls.playwright.firefox.launch(firefox_user_prefs={
            "fission.bfcacheInParent": True, "browser.sessionhistory.max_total_viewers": 5})

    def test_transfer_search(self):
        self.login()
        p = self.page
        photo = Path("/usr/share/doc/ImageMagick-7/www/image/mountains.jpg").read_bytes()
        p.locator("#file-input").set_input_files(dict(name="Lake.jpg", mimeType="image/jpeg", buffer=photo))
        expect(p.locator(".upload-result")).to_have_text("Uploaded", timeout=20000)
        p.locator("#upload-dismiss").click()
        expect(p.locator("#file-list .file-thumbnail").first).to_be_visible()
        p.locator("#file-list [data-action=menu]").first.click()
        p.locator('[data-menu-action="replace"]').click()
        held = []
        p.route("**/parts/1048576", lambda r: held.append(r), times=1)
        p.locator("#versions input").set_input_files(dict(name="New.txt", mimeType="text/plain", buffer=b"x"*(2<<20)))
        p.locator("#versions-actions").get_by_text("Replace", exact=True).click()
        for _ in range(150):
            if held:
                break
            p.wait_for_timeout(40)
        self.assertTrue(held)
        p.locator("#global-search").fill("Lake")
        expect(p.locator("#catalog-results .file-thumbnail").first).to_be_visible()
        p.locator("#search-list").click()
        self.assertTrue(p.evaluate("!!runningTransfer"))
        held.pop().continue_()
        expect(p.locator(".upload-result")).to_contain_text("Lake.jpg", timeout=20000)
        p.wait_for_function("()=>catalog?.loaded && catalog.entries[0]?.item?.size===2097152")
        p.locator("#search-grid").click()
        expect(p.locator("#catalog-results .file-thumbnail")).to_have_count(0)
        expect(p.locator("#catalog-results .catalog-row")).to_have_count(1)
        print("PASS active replacement, search refresh, list/grid and thumbnail invalidation")

    def test_cache_switch(self):
        self.login()
        p = self.page
        p.locator("#file-input").set_input_files(dict(name="Private.txt", mimeType="text/plain", buffer=b"private"))
        expect(p.locator(".upload-result")).to_have_text("Uploaded", timeout=20000)
        p.locator("#upload-dismiss").click()
        p.locator("#file-list [data-action=menu]").first.click()
        p.locator('[data-menu-action="versions"]').click()
        expect(p.locator("#versions-name")).to_have_text("Private.txt")
        p.evaluate("""()=>addEventListener("pageshow",e=>{
            if(e.isTrusted && e.persisted) localStorage.cacheReturn=String(!document.querySelector("#versions").open)
        })""")
        p.goto(self.url+"/")
        expect(p.locator("#home-heading")).to_be_visible()
        email = secrets.token_hex(8)+"@example.invalid"
        temp, password = secrets.token_hex(18), secrets.token_hex(18)
        command([str(self.binary),"user","create","--email",email,"--password-stdin"],input=temp+"\n",cwd=self.temp,env=self.environment)
        self.assertEqual(self.request("/api/v1/auth/password/complete",method="POST",
            data=dict(email=email,temporary_password=temp,new_password=password))[0],200)
        self.assertTrue(p.evaluate("async data=>(await session.login(data)).ok",dict(email=email,password=password)))
        probe = self.context.new_page()
        probe.goto(self.url+"/readyz")
        p.bring_to_front()
        p.evaluate("setTimeout(()=>history.back(),100);void 0")
        probe.wait_for_function("()=>!!localStorage.cacheReturn", timeout=16000, polling=100)
        self.assertEqual(probe.evaluate("localStorage.cacheReturn"), "true")
        expect(p).to_have_url(self.url+"/files", timeout=16000)
        expect(p.locator("#profile-email")).to_have_text(email,timeout=16000)
        expect(p.locator("#versions-name")).to_be_empty()
        expect(p.locator("body")).not_to_contain_text("Private.txt")
        print("PASS trusted BFCache return and account switch")

    def test_upload_conflict(self):
        self.login()
        p = self.page
        dialog = p.locator("#upload-conflict")
        result = p.locator(".upload-result")
        picker = p.locator("#file-input")

        def upload(data):
            picker.set_input_files(dict(name="Notes.txt", mimeType="text/plain", buffer=data))

        def choose(action, suggestion):
            expect(dialog).to_be_visible()
            expect(dialog.locator("#conflict-copy")).to_have_text(suggestion)
            dialog.get_by_role("button", name=action, exact=True).click()
            expect(dialog).to_be_hidden()

        upload(b"first")
        expect(result).to_have_text("Uploaded")
        original = self.sql(f"SELECT id FROM files WHERE owner_id='{self.owner}'")
        upload(b"cancel")
        choose("Cancel", "Notes (1).txt")
        expect(result).to_have_text("Cancelled")
        self.assertEqual(self.sql(f"SELECT count(*) FROM upload_operations WHERE owner_id='{self.owner}' AND state='pending'"), "0")
        upload(b"second")
        choose("Keep both", "Notes (1).txt")
        expect(result).to_have_text("Uploaded as Notes (1).txt")
        upload(b"third")
        choose("Replace", "Notes (2).txt")
        expect(result).to_have_text("Uploaded")
        self.assertEqual(self.sql(f"SELECT content_generation FROM files WHERE id='{original}'"), "2")
        self.assertEqual(self.sql(f"SELECT count(*) FROM files WHERE owner_id='{self.owner}'"), "2")
        self.assertEqual(self.sql(f"SELECT sum(size) FROM file_versions WHERE owner_id='{self.owner}'"), "16")
        token = p.evaluate("session.read().access")
        path = "/api/v1/files/" + original
        self.assertEqual(self.request(path + "/content", token=token), (200, b"third"))
        self.assertEqual(self.request(path + "/versions/" + original + "/content", token=token), (200, b"first"))

    def test_history(self):
        self.assertTrue(self.sql("show server_version").startswith("16.16"))
        p = self.page
        errors = []
        p.on("pageerror", lambda e: errors.append(str(e)))
        self.addCleanup(lambda: self.assertEqual(errors, []))
        p.set_viewport_size(dict(width=1366, height=850))
        p.emulate_media(color_scheme="dark" if engine == "chromium" else "light", reduced_motion="reduce")
        self.login()
        panel = p.locator("#versions")
        menu = p.locator("#file-list [data-action=menu]").first

        def open_action(action):
            menu.click()
            p.locator('[data-menu-action="'+action+'"]').click()
            expect(panel).to_be_visible()

        def click(label):
            panel.get_by_role("button", name=label, exact=True).click()

        def snap(label):
            self.assertTrue(panel.evaluate("e=>[e,e.firstElementChild].every(n=>n.scrollWidth<=n.clientWidth+1)"))
            if os.environ.get("out"):
                p.screenshot(path=Path(os.environ["out"])/(engine+"-"+label+".jpg"), quality=82, animations="disabled")

        p.locator("#file-input").set_input_files(dict(name="Notes.txt", mimeType="text/plain", buffer=b"First draft"))
        expect(p.locator(".upload-result")).to_have_text("Uploaded", timeout=20000)
        p.locator("#upload-dismiss").click()
        open_action("replace")
        with p.expect_file_chooser() as picker:
            click("Browse file")
        picker.value.set_files(dict(name="Edit.txt", mimeType="text/plain", buffer=b"Final draft"))
        expect(panel.locator(".version-picker")).to_contain_text("Edit.txt")
        if engine == "chromium":
            snap("replace")
        click("Replace")
        expect(p.locator(".upload-result")).to_contain_text("Notes.txt", timeout=20000)
        p.locator("#upload-dismiss").click()
        open_action("versions")
        expect(panel.locator(".version-row")).to_have_count(2)
        expect(panel).to_contain_text("11\u00a0B in previous versions")
        if engine == "firefox":
            p.set_viewport_size(dict(width=390, height=844))
        snap("history")
        with p.expect_download() as downloaded:
            click("Download")
        self.assertEqual(downloaded.value.path().read_bytes(), b"First draft")
        click("Preview")
        expect(p.locator("#text-content")).to_have_text("First draft")
        p.locator("#preview-close").click()
        expect(menu).to_be_focused()
        open_action("versions")
        click("Restore")
        click("Restore")
        expect(panel).not_to_be_visible()
        open_action("versions")
        click("Preview")
        expect(p.locator("#text-content")).to_have_text("Final draft")
        p.keyboard.press("Escape")
        expect(p.locator("#preview-modal")).not_to_be_visible()
        open_action("versions")
        click("Delete")
        click("Delete")
        expect(panel).not_to_be_visible()
        open_action("versions")
        expect(panel).to_contain_text("No previous versions")
        p.keyboard.press("Escape")
        expect(menu).to_be_focused()
        self.assertEqual(self.sql("SELECT content_generation FROM files WHERE owner_id='"+self.owner+"'"), "3")
        print("PASS replace, history, historical native download and text viewer, restore, delete, focus", flush=True)


if __name__ == "__main__":
    unittest.main()
