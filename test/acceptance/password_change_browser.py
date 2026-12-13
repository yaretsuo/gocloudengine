"""Targeted acceptance against the disposable run_password_change_stand.sh fixture."""

import argparse
import time

from playwright.sync_api import expect, sync_playwright

from b7_e2e import fill_login_email, totp

OLD = "RC46d1-Fixture!"
NEW = "RC46d1-Changed!"
SECRET = "JBSWY3DPEHPK3PXP"
CHANGE = "**/api/v1/auth/password/change"


def sign_in(page, url, email, password, code=None, destination="/files"):
    expect(page.locator("#login-form:not([inert])")).to_be_visible()
    page.locator("#email").fill(email)
    page.locator("#password").fill(password)
    page.locator("#login-submit").press("Enter")
    if code is not None:
        otp = page.locator("#totp")
        expect(otp).to_be_focused()
        otp.fill(code)
        otp.press("Enter")
    page.wait_for_url(url + destination)


def verify_account(browser, url, enabled, screenshot):
    context = browser.new_context(viewport={"width": 1440, "height": 800})
    try:
        page = context.new_page()
        page.set_default_timeout(10000)
        errors = []
        page.on("pageerror", lambda error: errors.append(str(error)))
        email = "password-2fa@example.invalid" if enabled else "password@example.invalid"
        settings = "/settings/2fa#password-settings"
        page.goto(url + "/settings/2fa#general")
        page.wait_for_url(url + "/login?**")
        sign_in(page, url, email, OLD, totp(SECRET, int(time.time()) // 30) if enabled else None,
                destination="/settings/2fa#general")
        nav = page.get_by_role("navigation", name="Account settings")
        password_nav = nav.get_by_role("link", name="Password")
        password_nav.press("Enter")
        expect(password_nav).to_have_attribute("aria-current", "page")
        heading = page.get_by_role("heading", name="Password", exact=True)
        expect(heading).to_be_focused()

        form = page.locator("#password-change-form")
        current = form.get_by_label("Current password")
        password = form.get_by_label("New password", exact=True)
        confirm = form.get_by_label("Confirm new password")
        otp = form.get_by_label("Authenticator code")
        submit = form.get_by_role("button", name="Change password", include_hidden=True)
        error = form.get_by_role("alert")
        expect(form).to_be_visible()
        expect(form).to_contain_text("Changing your password will sign out all active sessions.")
        expect(current).to_have_attribute("autocomplete", "current-password")
        expect(password).to_have_attribute("autocomplete", "new-password")
        expect(confirm).to_have_attribute("autocomplete", "new-password")
        expect(otp).to_have_attribute("autocomplete", "one-time-code")
        if enabled:
            expect(otp).to_be_visible()
            assert otp.evaluate("(input) => input.required")
        else:
            expect(otp).to_be_hidden()
            expect(otp).to_be_disabled()

        for width, dark in ((1440, "false"), (1440, "true"), (320, "true"), (320, "false")):
            page.set_viewport_size({"width": width, "height": 800})
            toggle = page.get_by_role("button", name="Dark theme")
            if toggle.get_attribute("aria-pressed") != dark:
                toggle.press("Enter")
            expect(toggle).to_have_attribute("aria-pressed", dark)
            expect(page.locator("html.theme-changing")).to_have_count(0)
            assert page.evaluate("document.documentElement.scrollWidth === innerWidth")
            assert nav.evaluate("(element) => element.scrollWidth === element.clientWidth")
            if screenshot and (width, dark) in ((1440, "false"), (320, "true")):
                page.screenshot(path=f"{screenshot}-{enabled}-{width}.png")

        if not enabled:
            page.route("**/api/v1/me", lambda route: route.fulfill(json={}))
            page.reload()
            expect(page.locator("#password-change-status")).to_have_text("Status unavailable. Reload to try again.")
            expect(form).to_be_hidden()
            expect(submit).to_be_disabled()
            page.unroute("**/api/v1/me")
            page.reload()
            expect(form).to_be_visible()

        nav.get_by_role("link", name="General").press("Enter")
        password_nav.press("Enter")
        page.keyboard.press("Tab")
        expect(current).to_be_focused()
        current.fill("incorrect fixture password")
        current.press("Tab")
        expect(password).to_be_focused()
        password.fill(NEW)
        password.press("Tab")
        expect(confirm).to_be_focused()
        confirm.fill("does not match")
        if enabled:
            confirm.press("Tab")
            expect(otp).to_be_focused()
            otp.fill("123456")
            otp.press("Tab")
        else:
            confirm.press("Tab")
        expect(submit).to_be_focused()
        requests = []
        page.on("request", lambda request: requests.append(request.url) if request.url.endswith("/password/change") else None)
        submit.press("Enter")
        expect(error).to_have_text("New passwords do not match.")
        expect(confirm).to_be_focused()
        expect(confirm).to_have_attribute("aria-invalid", "true")
        assert not requests

        confirm.fill(NEW)
        submit.press("Enter")
        expect(error).to_have_text("Incorrect current password.")
        expect(current).to_be_focused()
        current.fill(OLD)
        if enabled:
            step = int(time.time()) // 30
            invalid = next(f"{i:06d}" for i in range(10) if f"{i:06d}" not in
                           {totp(SECRET, step + offset) for offset in (-1, 0, 1, 2)})
            otp.fill(invalid)
            submit.press("Enter")
            expect(error).to_have_text("Code invalid, expired or already used. Try a fresh code.")
            expect(otp).to_be_focused()
        else:
            password.fill("short")
            confirm.fill("short")
            submit.press("Enter")
            expect(error).to_contain_text("password must be at least")
            expect(password).to_be_focused()
            password.fill(NEW)
            confirm.fill(NEW)
            # The browser must stop after a network failure and require user action.
            page.route(CHANGE, lambda route: route.abort())
            submit.press("Enter")
            message = page.locator("#password-change-message")
            expect(message).to_contain_text("We couldn’t confirm")
            expect(message).to_be_focused()
            expect(form).to_be_hidden()
            assert len(requests) == 3, requests
            page.unroute(CHANGE)
            page.reload()
            expect(form).to_be_visible()
            current.fill(OLD)
            password.fill(NEW)
            confirm.fill(NEW)

        # Hold the outbound fetch to check busy state and duplicate submission.
        page.evaluate("""() => {
            const send = window.fetch.bind(window);
            window.fetch = async (target, options) => {
                if (target === "/api/v1/auth/password/change") {
                    await new Promise(resolve => { window.releasePasswordSubmit = resolve; });
                }
                return send(target, options);
            };
        }""")
        if enabled:
            # Browser acceptance uses the next accepted step without waiting a full window.
            change_step = int(time.time()) // 30 + 1
            otp.fill(totp(SECRET, change_step))
        before_success = len(requests)
        submit.press("Enter")
        expect(form).to_have_attribute("aria-busy", "true")
        expect(form.get_by_role("button", name="Changing password…")).to_be_disabled()
        expect(current).to_have_attribute("readonly", "")
        form.evaluate("el => el.dispatchEvent(new Event('submit', {cancelable: true}))")
        page.evaluate("window.releasePasswordSubmit()")

        message = page.locator("#password-change-message")
        expect(message).to_have_text("Password changed. All sessions were signed out.")
        expect(message).to_be_focused()
        assert len(requests) == before_success + 1, requests
        expect(form).to_be_hidden()
        for field in (current, password, confirm, otp):
            expect(field).to_have_value("")
        assert page.evaluate("session.read() === null")
        assert not page.evaluate("(values) => values.some(value => [location.href, JSON.stringify(localStorage),"
                                 "JSON.stringify(sessionStorage)].some(text => text.includes(value)))", [OLD, NEW])
        fresh_hint = page.get_by_text("Wait for a fresh authenticator code before signing in.")
        if enabled:
            expect(fresh_hint).to_be_visible()
        else:
            expect(fresh_hint).to_be_hidden()

        page.get_by_role("link", name="Sign in").press("Enter")
        page.wait_for_url(url + "/login")
        if enabled:
            # The used step is inside the skew window and is explicitly rejected.
            fill_login_email(page, email)
            page.locator("#password").fill(NEW)
            page.locator("#login-submit").press("Enter")
            page.locator("#totp").fill(totp(SECRET, change_step))
            page.locator("#totp").press("Enter")
            expect(page.locator("#login-error")).to_have_text("Code invalid, expired or already used. Try a fresh code.")
            time.sleep(max(0, change_step * 30 + 0.1 - time.time()))
            page.locator("#totp").fill(totp(SECRET, change_step + 1))
            page.locator("#totp").press("Enter")
            page.wait_for_url(url + "/files")
        else:
            sign_in(page, url, email, NEW)
        assert not errors, errors
    finally:
        context.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", required=True)
    parser.add_argument("--engine", choices=("chromium", "firefox"), required=True)
    parser.add_argument("--two-factor", choices=("on", "off"), required=True)
    parser.add_argument("--screenshots")
    args = parser.parse_args()
    with sync_playwright() as playwright:
        browser = getattr(playwright, args.engine).launch()
        enabled = args.two_factor == "on"
        verify_account(browser, args.url, enabled, args.screenshots)
        print(f"{args.engine} {browser.version}, 2FA {args.two_factor}: PASS", flush=True)
        browser.close()
