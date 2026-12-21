#!/usr/bin/env python3
"""Exercise the local bootstrap transport and the existing setup transaction.

Use only a rendered test Compose and its two locally available images.
Each case owns an isolated project and deletes only its own resources.
"""

import argparse
from concurrent.futures import ThreadPoolExecutor
import http.cookiejar
import http.client
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import select
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

from compose_deployment import NoRedirect, Stack


class Browser:
    def __init__(self, stack):
        self.origin = stack.bootstrap_url
        self.opener = urllib.request.build_opener(NoRedirect(),
                                                  urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def request(self, path, headers=None, data=None):
        req = urllib.request.Request(self.origin + path, headers=headers or {}, data=data)
        try:
            res = self.opener.open(req, timeout=15)
        except urllib.error.HTTPError as error:
            res = error
        with res:
            return res.status, res.read(), res.headers

    def form(self):
        status, page, _ = self.request("/setup")
        assert status == 200 and b"Create administrator" in page and b'name="token"' not in page
        return re.search(rb'name="csrf" value="([a-f0-9]{64})"', page)[1].decode()

    def submit(self, csrf, email, password, confirm=None, headers=None):
        data = urllib.parse.urlencode(dict(csrf=csrf, email=email, password=password,
                                           confirm_password=password if confirm is None else confirm)).encode()
        return self.request("/setup", {"Origin": self.origin, "Sec-Fetch-Site": "same-origin",
                                       "Content-Type": "application/x-www-form-urlencoded", **(headers or {})}, data)


def wait_port(stack, open_expected):
    stack.wait_bootstrap(open_expected)


def gateway_ready(stack):
    return stack.compose("exec", "-T", "bootstrap-gateway", "/app", "bootstrap-healthcheck",
                         check=False, stdout=subprocess.PIPE, stderr=subprocess.PIPE).returncode == 0


def token(stack):
    value = stack.operations("run", "--rm", "--no-deps", "-T", "setup-token", stdout=subprocess.PIPE).stdout
    return re.search(rb"([a-f0-9]{64})\s*\Z", value)[1].decode()


def check_networks(stack):
    model = json.loads(stack.compose("--profile", "ops", "config", "--format", "json", stdout=subprocess.PIPE).stdout)
    gateway = model["services"]["bootstrap-gateway"]
    assert gateway["network_mode"] == "host" and gateway["cap_drop"] == ["ALL"]
    assert gateway["volumes"][0]["source"] == "bootstrap-socket" and len(gateway["volumes"]) == 1
    assert gateway["volumes"][0]["read_only"]
    command = ["docker", "network", "inspect", stack.project + "_web", "--format", "{{(index .IPAM.Config 0).Gateway}}"]
    host_ip = subprocess.check_output(command, text=True).strip()
    assert host_ip and not host_ip.startswith("127.")
    with socket.socket() as connection:
        connection.settimeout(2)
        assert connection.connect_ex((host_ip, stack.bootstrap_port)) != 0
    address = urllib.parse.urlsplit(stack.url).netloc
    for network in ("web", "database"):
        # Use the same DB image only as a disposable unprivileged HTTP client.
        # First prove the container can reach the main App listener.
        script = '''set -eu
test ! -e /run/gce/bootstrap
wget -q -T 3 -O /dev/null http://app:8080/healthz
if wget -q -T 2 -O /dev/null --header="Host: 127.0.0.1:$1" "http://$2:$1/setup"; then exit 1; fi
if wget -q -T 2 -O /dev/null --header="Host: 127.0.0.1:$1" "http://app:$1/setup"; then exit 1; fi
response=$(wget -S -T 3 -O /dev/null --header="Host: $3" --header="X-Forwarded-For: 127.0.0.1" --post-data='email=probe%40example.invalid&password=never-used-password&confirm_password=never-used-password' http://app:8080/setup 2>&1 || true)
case "$response" in *'403 Forbidden'*) ;; *) exit 1;; esac
'''
        subprocess.run(["docker", "run", "--rm", "--pull", "never", "--network", stack.project + "_" + network,
                        "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
                        "--entrypoint", "sh", model["services"]["db"]["image"], "-ec", script,
                        "sh", str(stack.bootstrap_port), host_ip, address], check=True, stdout=subprocess.PIPE)
    print("PASS: host non-loopback, web/database namespace isolation, no socket mount, public listener token protection", flush=True)


def check_forwarded_connection(stack):
    # A controlled TCP forward makes a second connection from host loopback,
    # the same transport boundary as ssh -L. The HTTP origin is preserved.
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        listener.listen(1)
        def forward():
            incoming, _ = listener.accept()
            with incoming, socket.create_connection(("127.0.0.1", stack.bootstrap_port), timeout=5) as outgoing:
                peers = {incoming: outgoing, outgoing: incoming}
                while True:
                    ready, _, _ = select.select(list(peers), [], [], 5)
                    if not ready:
                        break
                    for peer in ready:
                        data = peer.recv(16384)
                        if not data:
                            return
                        peers[peer].sendall(data)
        with ThreadPoolExecutor(max_workers=1) as pool:
            pending = pool.submit(forward)
            conn = http.client.HTTPConnection("127.0.0.1", listener.getsockname()[1], timeout=10)
            try:
                conn.request("GET", "/setup", headers={"Host": urllib.parse.urlsplit(stack.bootstrap_url).netloc,
                                                        "Connection": "close"})
                response = conn.getresponse()
                assert response.status == 200 and b"Create administrator" in response.read()
            finally:
                conn.close()
            pending.result()
    print("PASS: controlled host-loopback TCP forwarding", flush=True)


def local_case(stack):
    stack.start()
    wait_port(stack, True)
    assert gateway_ready(stack)
    check_networks(stack)
    check_forwarded_connection(stack)
    stack.compose("stop", "db")
    wait_port(stack, False)
    assert not gateway_ready(stack)
    assert stack.request("/setup")[0] == 503
    stack.start("db")
    stack.start()
    wait_port(stack, True)
    assert gateway_ready(stack)
    print("PASS: PostgreSQL unavailable closes local ingress, recovery reopens pending setup", flush=True)
    cid = stack.compose("ps", "-q", "bootstrap-gateway", stdout=subprocess.PIPE).stdout.decode().strip()
    print("Gateway memory during setup:", subprocess.check_output(["docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", cid], text=True).strip(), flush=True)
    browser = Browser(stack)
    email, password = "local@example.invalid", secrets.token_hex(24)
    assert browser.request("/setup", {"Host": "dns-rebind.invalid"})[0] == 421
    assert browser.request("/api/v1/auth/login")[0] == 404
    assert browser.request("/bootstrap-status")[0] == 404
    csrf = browser.form()
    for headers in ({"Origin": "null"}, {"Origin": "https://cross-site.invalid"}, {"Sec-Fetch-Site": "cross-site"},
                    {"Origin": "https://cross-site.invalid", "X-Forwarded-For": "127.0.0.1", "Forwarded": "for=127.0.0.1"}):
        assert browser.submit(csrf, email, password, headers=headers)[0] == 403
    assert browser.submit("", email, password)[0] == 403
    assert browser.submit("0" * 64, email, password)[0] == 403
    status, page, _ = browser.submit(csrf, email, password, "different-password")
    assert status == 400 and b"Passwords do not match" in page
    new_csrf = re.search(rb'name="csrf" value="([a-f0-9]{64})"', page)[1].decode()
    assert browser.submit(csrf, email, password)[0] == 403
    status, _, headers = browser.submit(new_csrf, email, password)
    assert status == 303 and headers["Location"] == stack.url + "/login"
    assert stack.sql("SELECT count(*) FROM users WHERE role='admin'") == b"1"
    assert stack.sql("SELECT count(*) FROM gce_deploy.completed") == b"1"
    assert stack.sql("SELECT version, dirty FROM schema_migrations") == b"19|f"
    assert stack.login(email, password)
    wait_port(stack, False)
    logs = stack.compose("logs", "--no-color", stdout=subprocess.PIPE).stdout
    assert all(value.encode() not in logs for value in (csrf, new_csrf, password))
    print("Gateway memory after completion:", subprocess.check_output(["docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", cid], text=True).strip(), flush=True)
    stack.restart_all()
    stack.start()
    wait_port(stack, False)
    assert gateway_ready(stack)
    stack.compose("stop", "app")
    stack.compose("up", "-d", "--force-recreate", "--wait", "--wait-timeout", "60")
    wait_port(stack, False)
    assert stack.request("/readyz")[0] == 200
    assert stack.login(email, password)
    # Direct SQL only in this throwaway project to exercise marker durability.
    stack.sql("UPDATE users SET blocked_at=clock_timestamp()")
    assert stack.request("/setup")[0] == 303
    stack.sql("DELETE FROM users")
    stack.restart_all()
    stack.start()
    wait_port(stack, False)
    assert stack.request("/setup")[0] == 303
    print("PASS: tokenless setup, exact Host/Origin, CSRF, password confirmation, login, marker, restart and recreate", flush=True)


def race_case(stack, public):
    stack.start()
    wait_port(stack, True)
    one, two = Browser(stack), Browser(stack)
    csrf, other = one.form(), two.form()
    password = secrets.token_hex(24)
    remote_token = token(stack) if public else None
    def local(browser, nonce, email):
        try:
            return browser.submit(nonce, email, password)[0]
        except urllib.error.URLError:
            return 410  # gateway may already have drained and closed
    with ThreadPoolExecutor(max_workers=2) as pool:
        first = pool.submit(local, one, csrf, "first@example.invalid")
        second = (pool.submit(stack.wizard, remote_token, "second@example.invalid", password) if public
                  else pool.submit(local, two, other, "second@example.invalid"))
        results = sorted([first.result(), second.result()])
    assert results[0] == 303 and results[1] in (404, 410), results
    assert stack.sql("SELECT count(*) FROM users WHERE role='admin'") == b"1"
    assert stack.sql("SELECT count(*) FROM users") == b"1"
    wait_port(stack, False)
    print("PASS: concurrent " + ("local/public" if public else "local/local") + " bootstrap", flush=True)


def cli_case(stack):
    stack.start()
    wait_port(stack, True)
    stack.compose("exec", "-T", "app", "/app", "user", "create", "--email", "cli@example.invalid",
                  "--password-stdin", input=(secrets.token_hex(24) + "\n").encode(), stdout=subprocess.PIPE)
    stack.compose("exec", "-T", "app", "/app", "user", "promote-admin", "--email", "cli@example.invalid", stdout=subprocess.PIPE)
    assert stack.sql("SELECT count(*) FROM users WHERE role='admin'") == b"1"
    wait_port(stack, False)
    assert stack.request("/setup")[0] == 303
    print("PASS: existing CLI creation/promotion closes gateway", flush=True)


def configure_public(stack, isolated=False):
    stack.start("db")
    # Create the App's web bridge without starting an App configured for the
    # local default. The public-mode test must start the gateway in that mode.
    stack.compose("create", "--no-build", "--pull", "never", "app")
    # Simulate the immediate host HTTPS proxy peer with the same TCP transport
    # and exact trusted CIDR. No public certificate or external listener needed.
    ipam = json.loads(subprocess.check_output(["docker", "network", "inspect", stack.project + "_web", "--format", "{{json (index .IPAM.Config 0)}}"], text=True))
    peer = str(ipaddress.ip_network(ipam["Subnet"]).broadcast_address - 1) if isolated else ipam["Gateway"]
    stack.env.update(GCE_PUBLIC_URL="https://cloud.example.invalid", GCE_TRUST_PROXY="true", GCE_TRUSTED_PROXY_CIDRS=peer + "/32")


def token_case(stack):
    if stack.env.get("GCE_BOOTSTRAP_MODE") == "token":
        stack.start()
        wait_port(stack, False)
        assert gateway_ready(stack)
    configure_public(stack)
    stack.start()
    wait_port(stack, False)
    assert gateway_ready(stack)
    host = {"Host": "cloud.example.invalid"}
    assert stack.request("/setup", headers=host)[0] == 403
    forwarded = {**host, "X-Forwarded-For": "127.0.0.1", "X-Forwarded-Proto": "https"}
    status, page = stack.request("/setup", headers={**forwarded, "Sec-Fetch-Site":"none", "Sec-Fetch-Mode":"navigate", "Sec-Fetch-Dest":"document"})
    assert status == 200 and b'name="token"' in page
    assert stack.request("/setup", headers=forwarded, data=b'email=attacker%40example.invalid&password=never-used-password&confirm_password=never-used-password')[0] == 403
    password = secrets.token_hex(24)
    email = "remote@example.invalid"
    data = urllib.parse.urlencode(dict(token=token(stack), email=email, password=password, confirm_password=password)).encode()
    assert stack.request("/setup", headers={**forwarded, "Content-Type": "application/x-www-form-urlencoded"}, data=data)[0] == 303
    status, body = stack.request("/api/v1/auth/login", headers={**forwarded, "Content-Type": "application/json"},
                                 data=json.dumps(dict(email=email, password=password)).encode())
    assert status == 200 and json.loads(body)["access_token"]
    assert stack.request("/setup", headers=forwarded)[0] == 303
    print("PASS: token-only profile, no host-loopback listener", flush=True)


def explicit_local_case(stack):
    # Explicit local is the operator opt-in for the documented isolated profile.
    configure_public(stack, isolated=True)
    stack.start()
    wait_port(stack, True)
    assert gateway_ready(stack)
    assert Browser(stack).form()
    check_networks(stack)
    print("PASS: explicit local with public URL", flush=True)


def occupied_case(stack):
    stack.start("app")
    with socket.socket() as foreign:
        foreign.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        foreign.bind(("127.0.0.1", stack.bootstrap_port))
        foreign.listen(1)
        result = stack.compose("up", "-d", "--wait", "--wait-timeout", "12", check=False)
        assert result.returncode != 0, "occupied port was reported ready"
        assert not gateway_ready(stack)
        cid = stack.compose("ps", "-q", "bootstrap-gateway", stdout=subprocess.PIPE).stdout.decode().strip()
        assert cid
        assert subprocess.check_output(["docker", "inspect", "--format", "{{.RestartCount}}", cid]).strip() == b"0"
    stack.start()
    assert gateway_ready(stack)
    assert stack.compose("ps", "-q", "bootstrap-gateway", stdout=subprocess.PIPE).stdout.decode().strip() == cid
    stack.compose("stop", "app")
    wait_port(stack, False)
    assert not gateway_ready(stack)
    stack.start()
    assert gateway_ready(stack)
    print("PASS: occupied port is unready, same gateway recovers; unavailable socket fails readiness", flush=True)


def browser_case(stack):
    from playwright.sync_api import expect, sync_playwright

    stack.start()
    wait_port(stack, True)
    email, password = "browser@example.invalid", secrets.token_hex(24)
    with sync_playwright() as playwright:
        engine = os.environ.get("GCE_BOOTSTRAP_BROWSER", "chromium")
        browser = {"chromium": playwright.chromium, "firefox": playwright.firefox}[engine].launch()
        try:
            # Independent browser session models a pre-existing, stale setup page.
            stale = browser.new_page()
            stale.goto(stack.url + "/setup")
            expect(stale).to_have_url(stack.bootstrap_url + "/setup")
            page = browser.new_page(viewport={"width": 390, "height": 844}, color_scheme="dark")
            opened = []
            page.context.on("page", lambda tab: opened.append(tab))
            page.goto(stack.url + "/")
            expect(page).to_have_url(stack.bootstrap_url + "/setup")
            def capture(name):
                if output := os.environ.get("GCE_RC37_SCREENSHOTS"):
                    Path(output).mkdir(parents=True, exist_ok=True)
                    page.screenshot(path=Path(output) / (name + ".png"), full_page=True, animations="disabled")
            capture("setup-dark")
            expect(page.get_by_role("heading", name="Create administrator")).to_be_visible()
            expect(page.locator("html")).to_have_class(re.compile(r"\bdark\b"))
            page.locator("#theme-toggle").click()
            expect(page.locator("html")).not_to_have_class(re.compile(r"\bdark\b"))
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            expect(page.locator('input[name="token"]')).to_have_count(0)
            expect(page.locator('input[name="name"]')).to_have_count(0)
            page.locator('input[name="email"]').focus()
            page.keyboard.press("Tab")
            expect(page.locator('input[name="password"]')).to_be_focused()
            page.keyboard.press("Tab")
            expect(page.locator('input[name="confirm_password"]')).to_be_focused()
            page.keyboard.press("Tab")
            expect(page.get_by_label("Unlimited storage")).to_be_focused()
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
            with page.expect_request(lambda request: request.method == "POST") as submitted:
                page.get_by_role("button", name="Create account").click()
            assert submitted.value.headers.get("origin") == stack.bootstrap_url
            expect(page.get_by_role("alert")).to_contain_text("Passwords do not match")
            page.get_by_label("Email").fill(email)
            page.locator('input[name="password"]').fill(password)
            page.get_by_label("Confirm password").fill(password)
            page.get_by_label("Custom storage limit").check()
            page.get_by_label("Storage limit in GiB").fill("3")
            page.get_by_role("button", name="Create account").click()
            expect(page).to_have_url(stack.url + "/login", timeout=15000)
            expect(page.get_by_label("Email")).to_be_visible()
            assert not opened
            assert stack.sql("SELECT quota_bytes FROM users") == b"3221225472"
            wait_port(stack, False)
            stale.evaluate("document.dispatchEvent(new Event('visibilitychange'))")
            expect(stale).to_have_url(stack.url + "/login")
            page.goto(stack.url + "/setup")
            expect(page).to_have_url(stack.url + "/login")
            page.locator("#email").fill(email)
            page.locator("#password").fill(password)
            page.locator("#login-submit").click()
            expect(page).to_have_url(stack.url + "/files")
            page.goto(stack.url + "/setup")
            expect(page).to_have_url(stack.url + "/files")
            expect(page.locator("#profile-email")).to_have_text(email)
            assert stack.wizard("0"*64, "another@example.invalid", password) == 404
            assert stack.sql("SELECT count(*) FROM users") == b"1"
            assert not opened
        finally:
            browser.close()
    wait_port(stack, False)
    print(f"PASS: {engine} Graphite Glass dark/light, mobile viewport, keyboard navigation, validation and cross-origin Login redirect", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source", help="rendered local test Compose")
    parser.add_argument("--case", choices=("all", "local", "race", "mixed", "cli", "token", "public", "explicit-local", "occupied", "browser"), default="all")
    args = parser.parse_args()
    cases = {"local": local_case, "race": lambda s: race_case(s, False), "mixed": lambda s: race_case(s, True),
             "cli": cli_case, "token": token_case, "public": token_case, "explicit-local": explicit_local_case,
             "occupied": occupied_case, "browser": browser_case}
    with tempfile.TemporaryDirectory(prefix="gce-bootstrap-test-") as temp:
        for case, run in cases.items():
            if case == "browser" and args.case == "all":
                continue  # optional browser dependencies, invoked explicitly
            if args.case not in ("all", case):
                continue
            stack = Stack(["docker", "compose"], str(Path(args.source).resolve()), temp, offline=True,
                          bootstrap_mode={"token": "token", "explicit-local": "local"}.get(case))
            try:
                run(stack)
            except Exception:
                stack.compose("logs", "--no-color", "app", "bootstrap-gateway", check=False)
                raise
            finally:
                stack.close()


if __name__ == "__main__":
    main()
