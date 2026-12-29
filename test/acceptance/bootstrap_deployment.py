#!/usr/bin/env python3
"""Exercise the token-only OCI setup on disposable local projects."""
import argparse
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import tempfile
import time
import urllib.parse

from compose_deployment import Stack


def local_case(stack):
    # Exercise the origin derived from a custom published port.
    stack.env.pop("GCE_PUBLIC_URL")
    stack.start()
    services = stack.compose("ps", "--services", "--status", "running", stdout=subprocess.PIPE).stdout.split()
    assert sorted(services) == [b"app", b"db"]
    model = json.loads(stack.compose("--profile", "ops", "config", "--format", "json", stdout=subprocess.PIPE).stdout)
    assert set(model["services"]) == {"app", "db", "secrets-init", "db-bootstrap", "db-grants", "migrate", "backup", "restore"}
    assert all(v.get("network_mode") != "host" for v in model["services"].values())
    assert [(k, port["target"]) for k,v in model["services"].items() for port in v.get("ports", [])] == [("app", 8080)]
    token = stack.setup_token()
    assert stack.setup_token() == token
    for path in ("/setup-token", "/api/v1/setup-token", "/bootstrap-status"):
        assert stack.request(path)[0] == 404
    status, page = stack.request("/setup")
    assert status == 200 and b'name="token"' in page and token.encode() not in page
    assert token.encode() not in Path(stack.command[stack.command.index("-f")+1]).read_bytes()
    ids = stack.compose("ps", "-aq", stdout=subprocess.PIPE).stdout.decode().split()
    assert token.encode() not in subprocess.check_output(["docker", "inspect", *ids])
    password = secrets.token_hex(24)
    fields = dict(email="owner@example.invalid", password=password, confirm_password=password)
    assert stack.request("/setup", data=urllib.parse.urlencode(fields).encode())[0] == 403
    assert stack.wizard("0"*64, fields["email"], password) == 403
    data = urllib.parse.urlencode(dict(token=token, **fields)).encode()
    for headers in ({"Origin":"https://other.invalid"}, {"Origin":"null"}, {"Sec-Fetch-Site":"cross-site"}):
        assert stack.request("/setup", headers=headers, data=data)[0] == 403
    assert stack.request("/setup", data=data)[0] == 429
    assert stack.sql("SELECT count(*) FROM users") == b"0"
    stack.compose("stop", "db")
    stack.setup_token(1)
    assert stack.request("/setup")[0] == 503
    stack.start("db")
    stack.compose("restart", "app")
    stack.start()
    assert stack.setup_token() == token
    assert stack.wizard(token, fields["email"], password) == 303
    stack.setup_token(2)
    assert stack.login(fields["email"], password)
    logs = stack.compose("logs", "--no-color", stdout=subprocess.PIPE).stdout
    assert all(v.encode() not in logs for v in (token, password))
    stack.sql("DELETE FROM users")
    stack.setup_token(2)
    assert stack.wizard(token, fields["email"], password) == 404
    print("PASS local setup, limits, no disclosure, outage, durable marker", flush=True)


def public_case(stack):
    stack.start("db")
    stack.compose("create", "--no-build", "--pull", "never", "app")
    ipam = json.loads(subprocess.check_output(["docker", "network", "inspect", stack.project + "_web",
                                             "--format", "{{json (index .IPAM.Config 0)}}"], text=True))
    origin = "https://cloud.example.invalid"
    stack.env.update(GCE_PUBLIC_URL=origin, GCE_TRUST_PROXY="true", GCE_TRUSTED_PROXY_CIDRS=ipam["Gateway"] + "/32")
    stack.start()
    host = {"Host": "cloud.example.invalid"}
    assert stack.request("/setup", headers=host)[0] == 403
    forwarded = {**host, "X-Forwarded-For": "127.0.0.1", "X-Forwarded-Proto": "https"}
    assert stack.request("/setup", headers={**forwarded, "X-Forwarded-Proto":"http"})[0] == 403
    status, message = stack.request("/setup", headers={
        **forwarded, "Host": "untrusted.invalid", "X-Forwarded-Host": host["Host"]})
    assert status == 421 and b"GCE_PORT" in message and b"GCE_PUBLIC_URL" in message
    assert b"untrusted.invalid" not in message
    status, page = stack.request("/setup", headers=forwarded)
    assert status == 200 and b'name="token"' in page
    token = stack.setup_token()
    password = secrets.token_hex(24)
    email = "remote@example.invalid"
    data = urllib.parse.urlencode(dict(email=email, password=password, confirm_password=password)).encode()
    assert stack.request("/setup", headers=forwarded, data=data)[0] == 403
    assert stack.request("/setup", headers={**forwarded, "Origin":origin}, data=data+b"&token="+token.encode())[0] == 303
    stack.setup_token(2)
    assert stack.request("/setup", headers=forwarded)[0] == 303
    print("PASS trusted proxy and HTTPS requirements", flush=True)


def browser_case(stack):
    from playwright.sync_api import expect, sync_playwright
    from b7_e2e import totp

    stack.start()
    token = stack.setup_token()
    email, password = "browser@example.invalid", secrets.token_hex(24)
    with sync_playwright() as playwright:
        engine = os.environ.get("GCE_BOOTSTRAP_BROWSER", "chromium")
        browser = {"chromium": playwright.chromium, "firefox": playwright.firefox}[engine].launch()
        try:
            errors, opened, urls, posts = [], [], [], []
            stale = browser.new_page()
            stale.goto(stack.url + "/")
            expect(stale).to_have_url(stack.url + "/setup")
            page = browser.new_page(viewport={"width": 390, "height": 844}, color_scheme="dark", locale="en-US")
            page.on("pageerror", lambda error: errors.append(str(error)))
            page.on("request", lambda r: (urls.append(r.url), posts.append(r.url) if r.method == "POST" else None))
            page.context.on("page", lambda tab: opened.append(tab))

            def check_layout():
                assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
                expect(page.locator(".brand-art").first).to_be_visible()

            def capture(name):
                check_layout()
                if output := os.environ.get("GCE_RC37_SCREENSHOTS"):
                    Path(output).mkdir(parents=True, exist_ok=True)
                    page.evaluate("document.fonts.ready")
                    page.screenshot(path=Path(output) / (name + ".png"), full_page=True, animations="disabled")

            page.goto(stack.url + "/login")
            expect(page.locator("#initial-setup")).to_be_visible()
            capture("login-mobile-dark")
            page.locator("#initial-setup").press("Enter")
            expect(page).to_have_url(stack.url + "/setup")
            expect(page.locator("#welcome")).to_be_visible()
            capture("setup-dark")
            expect(page.locator("html")).to_have_class(re.compile(r"\bdark\b"))
            page.locator("#theme-toggle").click()
            expect(page.locator("html")).not_to_have_class(re.compile(r"\bdark\b"))
            assert token not in page.content()
            page.locator("#start").press("Enter")
            field = page.locator('input[name="token"]')
            expect(field).to_be_focused()
            field.fill("abc")
            field.press("Enter")
            expect(page.locator("#token-step")).to_be_visible()
            for item in page.locator(".command").all():
                item.locator("button").click()
                expect(page.locator("#copy-result")).to_have_text(re.compile("Copied|Copy the selected"))
            expect(page.locator(".command code").last).to_have_text(stack.url + "/setup")
            page.locator("#token-step .btn-ghost").press("Enter")
            expect(page.locator("#welcome h1")).to_be_focused()
            page.locator("#start").press("Enter")
            field.fill("0"*64)
            field.press("Enter")
            assert not posts
            expect(page.locator('input[name="email"]')).to_be_focused()
            expect(page.locator('input[name="name"]')).to_have_count(0)
            for name in ("password", "confirm_password", "quota_mode"):
                page.keyboard.press("Tab")
                expect(page.locator('input[name="'+name+'"]').first).to_be_focused()
            page.keyboard.press("ArrowRight")
            limit = page.get_by_label("Storage limit in GiB")
            expect(limit).to_be_visible()
            for invalid in ("", "0", "-1", "2.5", "1e2", "8589934592", "123456789012345"):
                limit.fill(invalid)
                assert not limit.evaluate("el => el.checkValidity()")
            limit.fill("8589934591")
            assert limit.evaluate("el => el.checkValidity()")
            capture("setup-light-custom")
            page.get_by_label("Unlimited storage").check()
            expect(limit).to_be_disabled()
            page.get_by_label("Email").fill(email)
            page.locator('input[name="password"]').fill(password)
            page.get_by_label("Confirm password").fill("different-password")
            page.get_by_role("button", name="Create account").click()
            expect(page.get_by_role("alert")).to_contain_text("Passwords do not match")
            assert not posts
            page.get_by_label("Confirm password").fill(password)
            with page.expect_response(lambda r: r.request.method == "POST") as submitted:
                page.get_by_role("button", name="Create account").click()
            assert submitted.value.status == 403, submitted.value.status
            assert submitted.value.request.header_value("origin") == stack.url
            expect(field).to_be_focused()
            expect(field).to_have_value("")
            assert stack.sql("SELECT count(*) FROM users") == b"0"
            field.fill(token)
            field.press("Enter")
            page.get_by_label("Custom storage limit").check()
            limit.fill("3")
            page.get_by_role("button", name="Create account").click()
            expect(page.locator("#finished")).to_be_visible(timeout=15000)
            assert posts == [stack.url + "/setup"] * 2
            assert page.evaluate("['token','password','confirm_password'].every(k => !document.forms.install.elements[k].value)")
            assert all(value not in page.evaluate("JSON.stringify([localStorage,sessionStorage])") for value in (password, token))
            assert stack.sql("SELECT quota_bytes FROM users") == b"3221225472"
            stack.setup_token(2)
            page.locator("#finished a").press("Enter")
            expect(page).to_have_url(stack.url + "/login")
            expect(page.locator("#initial-setup")).to_have_count(0)
            expect(page.get_by_label("Email")).to_be_visible()
            stale.evaluate("document.dispatchEvent(new Event('visibilitychange'))")
            expect(stale).to_have_url(stack.url + "/login")
            page.goto(stack.url + "/setup")
            expect(page).to_have_url(stack.url + "/login")
            stale.goto(stack.url + "/")
            expect(stale).to_have_url(stack.url + "/login?return=%2F")
            page.locator("#email").fill(email)
            page.locator("#show-password").click()
            expect(page.locator("#password")).to_have_attribute("type", "text")
            page.locator("#show-password").click()
            page.locator("#password").fill(password)
            page.locator("#login-submit").click()
            expect(page).to_have_url(stack.url + "/files")
            page.goto(stack.url + "/setup")
            expect(page).to_have_url(stack.url + "/files")
            expect(page.locator("#profile-email")).to_have_text(email)
            page.goto(stack.url + "/admin")
            expect(page.locator("#admin-title")).to_have_text("Overview")
            expect(page.locator("#admin-account")).to_have_text(email)
            expect(page.locator("#admin-content")).to_be_visible()
            expect(page).to_have_url(stack.url + "/admin")
            assert stack.wizard(token, "another@example.invalid", password) == 404
            assert stack.sql("SELECT count(*) FROM users") == b"1"

            def otp(action, **data):
                status, raw = stack.request("/api/v1/auth/otp/" + action, token=access,
                                            headers={"Content-Type": "application/json"}, data=json.dumps(data).encode())
                assert status == 200
                return json.loads(raw)

            access = page.evaluate("session.read().access")
            secret = otp("setup", password=password)["otp_secret"]
            step = int(time.time()) // 30
            otp("confirm", code=totp(secret, step))
            page.goto(stack.url + "/login")
            expect(page.locator("#login-form:not([inert])")).to_be_visible()
            page.locator("#email").fill(email)
            page.locator("#password").fill(password)
            page.locator("#login-submit").press("Enter")
            expect(page.locator("#totp")).to_be_focused()
            page.locator("#totp").fill(totp(secret, step))
            page.locator("#login-submit").press("Enter")
            expect(page.locator("#login-error")).to_contain_text("already used")
            page.locator("#totp").fill(totp(secret, step+1))
            page.locator("#login-submit").press("Enter")
            expect(page).to_have_url(stack.url + "/files")
            assert not errors and not opened and all(token not in url and url.startswith(stack.url + "/") for url in urls)
        finally:
            browser.close()
    print(f"PASS: {engine} wizard, validation, quota, same-origin login, one-time token and TOTP replay", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source")
    parser.add_argument("--case", choices=("all", "local", "public", "browser"), default="all")
    args = parser.parse_args()
    for name, run in (("local", local_case), ("public", public_case), ("browser", browser_case)):
        if name != args.case and not (args.case == "all" and name != "browser"):
            continue
        with tempfile.TemporaryDirectory(prefix="gce-setup-") as temp:
            path = Path(temp, "compose.yaml")
            path.write_bytes(Path(args.source).read_bytes())
            stack = Stack(["docker", "compose"], str(path), temp, offline=True)
            try:
                run(stack)
            finally:
                stack.close()


if __name__ == "__main__":
    main()
