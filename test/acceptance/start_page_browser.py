"""Start Page on a fresh local run_password_change_stand.sh fixture per engine."""

import argparse
from pathlib import Path

from playwright.sync_api import expect, sync_playwright

from password_change_browser import OLD, sign_in

MEMBER = "password@example.invalid"
ADMIN = "admin-password@example.invalid"
SETTINGS = "/settings/2fa#preferences"


def run(browser, url, output):
    errors = []

    def new_page(locale, scheme, width, height):
        page = browser.new_page(locale=locale, color_scheme=scheme, viewport=dict(width=width, height=height))
        page.on("pageerror", lambda error: errors.append(str(error)))
        page.set_default_timeout(10000)
        return page

    def capture(page, name):
        page.evaluate("document.fonts.ready")
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        page.screenshot(path=output / (name + ".png"), animations="disabled")

    def selection(page, value):
        control = page.locator(f'#start-page input[value="{value}"]')
        expect(control).to_be_enabled()
        expect(control).to_be_checked()

    page = new_page("en-US", "light", 1366, 768)
    page.goto(url + "/login")
    sign_in(page, url, MEMBER, OLD, destination="/")
    expect(page.locator("#home-heading")).to_be_visible()
    page.locator(".account-link").click()
    page.get_by_role("link", name="Preferences").press("Enter")
    expect(page.locator("#preferences-title")).to_be_focused()
    selection(page, "home")
    page.locator("#start-page-hint").click()
    capture(page, "en-light")
    page.route("**/api/v1/me/preferences", lambda route: route.fulfill(status=503), times=1)
    page.get_by_role("radio", name="My Drive").check()
    expect(page.locator("#start-page-status")).to_contain_text("Could not save")
    selection(page, "home")
    page.get_by_role("radio", name="Home").press("ArrowRight")
    expect(page.locator("#start-page-status")).to_have_text("Start page saved.")
    selection(page, "files")
    page.go_back()
    expect(page.locator("#general")).to_be_visible()
    page.go_forward()
    expect(page.locator("#preferences")).to_be_visible()
    page.reload()
    selection(page, "files")
    page.locator("#theme-toggle").click()
    capture(page, "en-dark")

    # Challenge the first profile read and exercise real refresh and replay.
    epoch = page.evaluate("session.read().epoch")
    page.route("**/api/v1/me", lambda route: route.fulfill(status=401), times=1)
    with page.expect_response("**/api/v1/auth/refresh") as refreshed:
        page.goto(url + "/")
    assert refreshed.value.status == 200
    expect(page.locator("#directory-heading")).to_be_visible()
    assert page.evaluate("session.read().epoch") == epoch
    expect(page).to_have_url(url + "/files")
    page.go_back()
    expect(page).to_have_url(url + SETTINGS)
    selection(page, "files")
    page.go_forward()
    expect(page).to_have_url(url + "/files")
    page.locator('[data-catalog-view="home"]').click()
    expect(page.locator("#home-heading")).to_be_visible()
    page.reload()
    expect(page.locator("#home-heading")).to_be_visible()
    page.locator('[data-catalog-view="starred"]').click()
    expect(page).to_have_url(url + "/starred")
    page.go_back()
    expect(page.locator("#home-heading")).to_be_visible()
    page.go_forward()
    expect(page).to_have_url(url + "/starred")
    page.reload()
    expect(page.locator("#profile-email")).to_have_text(MEMBER)
    expect(page).to_have_url(url + "/starred")

    folder = page.evaluate("""async () => (await api('/api/v1/folders', {
        method: 'POST', body: JSON.stringify({name: 'Bookmark'})
    })).data.id""")
    path = "/folders/" + folder
    page.locator("#sign-out").click()
    expect(page).to_have_url(url + "/login")
    page.goto(url + path)
    sign_in(page, url, MEMBER, OLD, destination=path)
    expect(page.locator(".crumb-current")).to_have_text("Bookmark")
    page.reload()
    expect(page.locator(".crumb-current")).to_have_text("Bookmark")

    file_id = page.evaluate("""async folder => {
        const body = new FormData();
        body.append("file", new Blob(["example"], {type: "text/plain"}), "Direct.txt");
        return (await api("/api/v1/files?folder_id=" + folder, {method: "POST", body})).data.id;
    }""", folder)
    page.goto(url + "/files/" + file_id)
    expect(page.locator("#preview-modal")).to_be_visible()
    expect(page.locator("#preview-file-name")).to_have_text("Direct.txt")
    page.keyboard.press("Escape")
    expect(page).to_have_url(url + path)
    expect(page.locator(".crumb-current")).to_have_text("Bookmark")

    mobile = new_page("ru-RU", "dark", 390, 844)
    mobile.goto(url + "/login")
    sign_in(mobile, url, MEMBER, OLD, destination="/files")
    expect(mobile.locator("#directory-heading")).to_be_visible()
    mobile.goto(url + "/login?return=%2Fsettings%2F2fa%23preferences")
    expect(mobile).to_have_url(url + SETTINGS)
    expect(mobile.get_by_role("group", name="Стартовая страница")).to_be_visible()
    selection(mobile, "files")
    capture(mobile, "ru-mobile-dark")

    # Change accounts in the same browser storage, keeping the member signed in elsewhere.
    page.locator("#sign-out").click()
    expect(page).to_have_url(url + "/login")
    sign_in(page, url, ADMIN, "RC46d1-Admin-Only!", destination="/")
    expect(page.locator("#home-heading")).to_be_visible()
    page.goto(url + SETTINGS)
    selection(page, "home")
    page.goto(url + "/")
    expect(page.locator("#home-heading")).to_be_visible()
    mobile.reload()
    selection(mobile, "files")
    # Drop a successful response. The UI should reconcile with the committed value.
    def drop_after_commit(route):
        assert route.fetch().status == 204
        route.abort()

    mobile.route("**/api/v1/me/preferences", drop_after_commit, times=1)
    mobile.get_by_role("radio", name="Главная").check()
    expect(mobile.locator("#start-page-status")).to_have_text("Стартовая страница сохранена.")
    mobile.locator("#theme-toggle").click()
    capture(mobile, "ru-mobile-light")
    mobile.set_viewport_size(dict(width=320, height=640))
    assert mobile.evaluate("document.documentElement.scrollWidth <= innerWidth")
    mobile.goto(url + "/")
    expect(mobile.locator("#home-heading")).to_be_visible()

    page.locator("#sign-out").click()
    expect(page).to_have_url(url + "/login")
    page.goto(url + "/files")
    expect(page).to_have_url(url + "/login?return=%2Ffiles")
    sign_in(page, url, MEMBER, OLD, destination="/files")
    expect(page.locator("#directory-heading")).to_be_visible()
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
        print(args.engine, browser.version, "Start Page PASS")
        browser.close()
