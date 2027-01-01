"""Exercise real Back/Forward navigation after account security changes."""

import argparse
import time
from urllib.parse import quote

from playwright.sync_api import expect, sync_playwright

from b7_e2e import totp
from password_change_browser import NEW, OLD, SECRET, sign_in

NO_FACTOR = "password@example.invalid"
WITH_FACTOR = "password-2fa@example.invalid"
TEMPORARY = "password-temporary@example.invalid"
SETTINGS = "/settings/2fa"
ERROR = "Code invalid, expired or already used. Try a fresh code."


def expect_settings(page, url, category, enabled, check_reauthentication=False):
    expect(page).to_have_url(url + SETTINGS + category)
    expect(page.locator("#setup-state")).to_have_text("Enabled" if enabled else "Disabled")
    expect(page.locator("#setup-success")).to_be_hidden()
    expect(page.locator("#password-change-result")).to_be_hidden()
    expect(page.locator("#setup-dialog")).to_be_hidden()
    expect(page.get_by_role("link", name="Sign in", exact=True)).to_have_count(0)
    if category == "#password-settings":
        expect(page.locator("#password-change-form")).to_be_visible()
        expect(page.locator("#change-current-password")).to_have_value("")
    elif category == "#two-factor":
        expect(page.locator("#setup-actions")).to_be_visible()
    else:
        expect(page.locator("#setup-account")).to_contain_text("@example.invalid")
    if check_reauthentication:
        assert page.evaluate("""async () => {
            const before = session.read();
            if (!before) return false;
            const response = await fetch('/api/v1/me', {headers: {Authorization: 'Bearer ' + before.access}});
            return response.ok && session.read()?.epoch === before.epoch;
        }""")


def back_and_forward(page, url, category, enabled, require_bfcache, destination="/"):
    expect(page.locator("#app")).to_be_visible()
    signed_in_epoch = page.evaluate("session.read()?.epoch")
    assert signed_in_epoch
    page.go_back(wait_until="commit")
    expect_settings(page, url, category, enabled, check_reauthentication=True)
    assert page.evaluate("session.read()?.epoch") == signed_in_epoch
    if require_bfcache:
        restores = page.evaluate("JSON.parse(sessionStorage.getItem('historyRestores') || '{}')")
        assert restores.get(SETTINGS + category), restores
    page.go_forward(wait_until="commit")
    expect(page).to_have_url(url + destination)
    expect(page.locator("#app")).to_be_visible()
    assert page.evaluate("session.read()?.epoch") == signed_in_epoch


def login_with_fresh_code(page, url, email, password, secret, confirmed_step):
    expect(page.locator("#login-form:not([inert])")).to_be_visible()
    page.locator("#email").fill(email)
    page.locator("#password").fill(password)
    page.locator("#login-submit").press("Enter")
    # Keep the confirmation code inside the server's existing skew window.
    otp = page.locator("#totp")
    expect(otp).to_be_focused()
    assert abs(int(time.time()) // 30 - confirmed_step) <= 1
    otp.fill(totp(secret, confirmed_step))
    otp.press("Enter")
    expect(page.locator("#login-error")).to_have_text(ERROR)
    time.sleep(max(0, confirmed_step * 30 + .1 - time.time()))
    otp.fill(totp(secret, confirmed_step + 1))
    otp.press("Enter")
    expect(page).to_have_url(url + "/")


def run(page, url, scenario, require_bfcache):
    page.goto(url + "/login")
    if scenario == "temporary":
        # A protected Settings entry supplies a return path to the login form.
        page.goto(url + SETTINGS + "#general")
        login_url = url + "/login?return=" + quote(SETTINGS + "#general", safe="")
        expect(page).to_have_url(login_url)
        expect(page.locator("#login-form:not([inert])")).to_be_visible()
        page.locator("#email").fill(TEMPORARY)
        page.locator("#password").fill(OLD)
        page.locator("#login-submit").press("Enter")
        expect(page.locator("#login-title")).to_have_text("Change temporary password")
        assert page.evaluate("session.read() === null")
        assert page.request.get(url + "/api/v1/files").status == 401
        page.locator("#new-password").fill(OLD)
        page.locator("#login-submit").press("Enter")
        expect(page.locator("#login-error")).to_contain_text("new password must differ")
        expect(page).to_have_url(login_url)
        expect(page.locator("#login-title")).to_have_text("Change temporary password")
        assert page.evaluate("session.read() === null")
        page.locator("#new-password").fill(NEW)
        page.locator("#login-submit").press("Enter")
        expect_settings(page, url, "#general", False)
        expect(page.locator("#setup-account")).to_have_text(TEMPORARY)
        signed_in_epoch = page.evaluate("session.read()?.epoch")
        assert signed_in_epoch
        page.go_back(wait_until="commit")
        expect(page).to_have_url(url + "/")
        expect(page.locator("#app")).to_be_visible()
        page.go_forward(wait_until="commit")
        expect_settings(page, url, "#general", False)
        expect(page.locator("#setup-account")).to_have_text(TEMPORARY)
        assert page.evaluate("session.read()?.epoch") == signed_in_epoch

        # Normal sign-in after the mandatory change still honors the return path.
        page.get_by_role("link", name="Back to files").click()
        page.locator("#sign-out").click()
        expect(page).to_have_url(url + "/login")
        page.goto(url + SETTINGS + "#general")
        expect(page).to_have_url(login_url)
        expect(page.locator("#login-form:not([inert])")).to_be_visible()
        page.locator("#email").fill(TEMPORARY)
        page.locator("#password").fill(OLD)
        page.locator("#login-submit").press("Enter")
        expect(page.locator("#login-error")).to_have_text("Incorrect email or password.")
        sign_in(page, url, TEMPORARY, NEW, destination=SETTINGS + "#general")
        expect_settings(page, url, "#general", False, check_reauthentication=True)
        return

    step = int(time.time()) // 30
    # Leave enough time for a previous-step login followed by a current-step action.
    remaining = (step + 1) * 30 - time.time()
    if remaining < 6:
        time.sleep(remaining + .1)
        step = int(time.time()) // 30
    enabled = scenario in ("replace", "disable")
    email = WITH_FACTOR if enabled else NO_FACTOR
    sign_in(page, url, email, OLD, totp(SECRET, step - 1) if enabled else None)
    if scenario == "password":
        category = "#password-settings"
    elif scenario == "logout":
        category = "#general"
    else:
        category = "#two-factor"
    page.goto(url + SETTINGS + category)
    expect_settings(page, url, category, enabled)

    if scenario in ("enable", "replace"):
        page.locator("#setup-enroll").click()
        dialog = page.locator("#setup-dialog")
        dialog.locator("#password").fill(OLD)
        if enabled:
            dialog.locator("#current-totp").fill(totp(SECRET, step))
        dialog.locator("#setup-form button[type=submit]").click()
        dialog.locator("#setup-manual summary").click()
        secret = dialog.locator("#secret-value").inner_text()
        confirmed_step = int(time.time()) // 30
        dialog.locator("#setup-code").fill(totp(secret, confirmed_step))
        dialog.locator("#setup-confirm button[type=submit]").click()
        expect(page.locator("#setup-success")).to_be_visible()
        page.locator("#setup-sign-in").click()
        login_with_fresh_code(page, url, email, OLD, secret, confirmed_step)
        back_and_forward(page, url, category, True, require_bfcache)
    elif scenario == "password":
        page.locator("#change-current-password").fill(OLD)
        page.locator("#change-new-password").fill(NEW)
        page.locator("#change-confirm-password").fill(NEW)
        page.get_by_role("button", name="Change password").click()
        expect(page.locator("#password-change-result")).to_be_visible()
        page.locator("#password-change-sign-in").click()
        sign_in(page, url, email, NEW)
        back_and_forward(page, url, category, False, require_bfcache)
    elif scenario == "disable":
        # Retain another document for the old enabled Settings state.
        page.get_by_role("link", name="Back to files").click()
        expect(page.locator("#app")).to_be_visible()
        page.goto(url + SETTINGS + category)
        page.locator("#disable-otp").click()
        page.locator("#setup-dialog #password").fill(OLD)
        page.locator("#current-totp").fill(totp(SECRET, step))
        page.locator("#setup-form button[type=submit]").click()
        expect(page).to_have_url(url + "/login")
        sign_in(page, url, email, OLD)
        page.go_back(wait_until="commit")
        expect(page).to_have_url(url + "/files")
        expect(page.locator("#app")).to_be_visible()
        back_and_forward(page, url, category, False, require_bfcache, destination="/files")
        page.go_forward(wait_until="commit")
        expect(page).to_have_url(url + "/")
    else:
        # Keep older Settings and Files entries to exercise both signed-out
        # and reauthenticated history traversals.
        page.get_by_role("link", name="Back to files").click()
        expect(page.locator("#app")).to_be_visible()
        page.goto(url + SETTINGS + "#two-factor")
        page.get_by_role("link", name="Back to files").click()
        expect(page.locator("#app")).to_be_visible()
        page.locator("#sign-out").click()
        expect(page).to_have_url(url + "/login")
        page.go_back(wait_until="commit")
        expect(page).to_have_url(url + "/login?return=%2Fsettings%2F2fa%23two-factor")
        expect(page.locator("#login-form")).to_be_visible()
        assert page.evaluate("session.read() === null")
        sign_in(page, url, email, OLD, destination=SETTINGS + "#two-factor")
        page.go_back(wait_until="commit")
        expect(page).to_have_url(url + "/files")
        expect(page.locator("#app")).to_be_visible()
        back_and_forward(page, url, category, False, require_bfcache, destination="/files")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", required=True)
    parser.add_argument("--engine", choices=("chromium", "firefox"), required=True)
    parser.add_argument("--scenario", choices=("enable", "disable", "replace", "password", "temporary", "logout"), required=True)
    parser.add_argument("--require-bfcache", action="store_true")
    args = parser.parse_args()
    with sync_playwright() as playwright:
        if args.engine == "chromium":
            options = {"channel": "chromium", "ignore_default_args": ["--disable-back-forward-cache"]}
        else:
            options = {"firefox_user_prefs": {"browser.sessionhistory.max_total_viewers": 8}}
        browser = getattr(playwright, args.engine).launch(**options)
        page = browser.new_page()
        page.set_default_timeout(12000)
        page.add_init_script("""addEventListener('pageshow', event => {
            if (!event.persisted) return;
            const restores = JSON.parse(sessionStorage.getItem('historyRestores') || '{}');
            const path = location.pathname + location.hash;
            restores[path] = (restores[path] || 0) + 1;
            sessionStorage.setItem('historyRestores', JSON.stringify(restores));
        });""")
        bfcache_misses = []
        if args.engine == "chromium" and args.require_bfcache:
            cdp = page.context.new_cdp_session(page)
            cdp.send("Page.enable")
            cdp.on("Page.backForwardCacheNotUsed", lambda event: bfcache_misses.append(event["notRestoredExplanations"]))
        try:
            run(page, args.url, args.scenario, args.require_bfcache)
        except AssertionError:
            if bfcache_misses:
                print(f"Chromium BFCache diagnostics: {bfcache_misses}", flush=True)
            raise
        restores = page.evaluate("JSON.parse(sessionStorage.getItem('historyRestores') || '{}')")
        print(f"{args.engine} {browser.version} {args.scenario}: PASS (BFCache {restores})", flush=True)
        browser.close()
