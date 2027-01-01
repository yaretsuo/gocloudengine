"""Personal API keys on a fresh run_password_change_stand.sh per browser."""

import argparse
import time
from pathlib import Path

from playwright.sync_api import expect, sync_playwright

from password_change_browser import OLD, SECRET, sign_in, totp

SETTINGS = "/settings/2fa#api-keys"


def run(browser, url, output):
    errors = []

    def open_keys(locale, theme, mobile, account, code=None):
        viewport = dict(width=390, height=844) if mobile else dict(width=1366, height=800)
        page = browser.new_page(locale=locale, color_scheme=theme, viewport=viewport)
        page.on("pageerror", lambda error: errors.append(str(error)))
        page.set_default_timeout(10000)
        page.goto(url + "/login")
        sign_in(page, url, account, OLD, code)
        page.goto(url + SETTINGS)
        expect(page.locator("#key-new")).to_be_enabled()
        return page

    def capture(page, name):
        page.evaluate("document.fonts.ready")
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        assert page.locator("#key-value").text_content() == ""
        assert page.locator("#key-password").input_value() == ""
        page.screenshot(path=output / (name + ".png"), animations="disabled")

    def create(page, name, code=None):
        page.evaluate("""() => {
            window.copies = 0;
            Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {
                writeText: async value => {
                    if (value && value === document.querySelector('#key-value').textContent) window.copies++;
                }
            }});
        }""")
        page.locator("#key-new").click()
        page.locator("#key-name").fill(name)
        page.locator("#key-days").select_option("30")
        for perm in ("read", "upload"):
            page.locator(f'.key-options input[value="{perm}"]').check()
        capture(page, "ru-create" if code else "en-create")
        page.locator("#key-password").fill(OLD)
        if code:
            page.locator("#key-otp").fill(code)
        else:
            expect(page.locator("#key-otp")).to_be_hidden()
        with page.expect_response("**/api/v1/me/api-keys") as response:
            page.locator("#key-submit").click()
        assert response.value.status == 201, response.value.status
        assert response.value.headers["cache-control"] == "no-store"
        expect(page.locator("#key-value")).to_be_visible()
        raw = page.locator("#key-value").text_content()
        assert raw.startswith("gce_pat_v1_")
        assert page.evaluate("""() => ![JSON.stringify(localStorage), JSON.stringify(sessionStorage),
            location.href, JSON.stringify(history.state)].some(v => v.includes("gce_pat_"))""")
        assert page.locator("#key-password").input_value() == ""
        assert page.evaluate("window.copies") == 0
        page.locator("#key-copy").click()
        assert page.evaluate("window.copies") == 1
        page.keyboard.press("Escape")
        assert page.locator("#key-value").text_content() == ""
        return {"Authorization": "Bearer " + raw}

    page = open_keys("en-US", "light", False, "password@example.invalid")
    key = create(page, "Photo archive")
    assert page.request.get(url + "/api/v1/files", headers=key).status == 200
    assert page.request.get(url + "/api/v1/me/api-keys", headers=key).status == 403
    page.reload()
    expect(page.locator(".key-entry")).to_contain_text("Photo archive")
    assert "gce_pat_" not in page.content()
    capture(page, "en-light")
    page.locator("#theme-toggle").click()
    capture(page, "en-dark")

    step = int(time.time()) // 30
    mobile = open_keys("ru-RU", "dark", True, "password-2fa@example.invalid", totp(SECRET, step))
    expect(mobile.locator("#keys-status")).to_contain_text("Пока нет")
    assert "Photo archive" not in mobile.content()
    create(mobile, "Архив документов", totp(SECRET, int(time.time()) // 30 + 1))
    expect(mobile.locator(".key-entry")).to_contain_text("Архив документов")
    capture(mobile, "ru-dark")
    mobile.locator("#theme-toggle").click()
    capture(mobile, "ru-light")
    mobile.set_viewport_size(dict(width=320, height=640))
    assert mobile.evaluate("document.documentElement.scrollWidth <= innerWidth")
    page.locator(".key-entry button").click()
    capture(page, "en-revoke")
    page.locator("#key-revoke").click()
    expect(page.locator(".key-entry small")).to_have_text("Revoked")
    assert page.request.get(url + "/api/v1/files", headers=key).status == 401
    # A rejected password must never trigger automatic token refresh and replay.
    page.locator("#key-new").click()
    page.locator("#key-name").fill("Rejected")
    page.locator('.key-options input[value="read"]').check()
    page.locator("#key-password").fill("incorrect")
    posts = []
    page.on("request", lambda r: posts.append(r.method) if r.url.endswith("/me/api-keys") and r.method == "POST" else None)
    page.locator("#key-submit").click()
    expect(page.locator("#key-notice")).to_contain_text("Check your password")
    assert posts == ["POST"]
    assert page.locator("#key-password").input_value() == ""
    page.locator("#key-password").fill(OLD)
    page.goto(url + "/files")
    page.go_back()
    expect(page.locator("#key-dialog")).to_be_hidden()
    assert page.locator("#key-password").input_value() == ""
    assert not errors, errors


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", required=True)
    parser.add_argument("--engine", choices=("chromium", "firefox"), required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    with sync_playwright() as playwright:
        browser = getattr(playwright, args.engine).launch()
        run(browser, args.url, args.output / args.engine)
        print(args.engine, browser.version, "API Keys PASS")
        browser.close()
