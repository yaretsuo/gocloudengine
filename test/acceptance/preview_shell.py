"""Focused Playwright shell checks. Synthetic API, real dialog, image decoder and PDF.js worker."""
import argparse
import base64
import hashlib
import threading
from http.server import ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlsplit

from playwright.sync_api import expect, sync_playwright
from preview_lifecycle import FIRST, HERE, WEB, Handler

SIZES = [(1440, 900), (390, 844), (320, 568), (844, 390), (768, 1024), (1024, 768), (1920, 1080)]
LONG = "Северное сияние над озером 🏔️ — 旅行の記録 — " * 3 + ".jpg"


class Static(Handler):
    def do_GET(self):
        if self.path == "/files":
            return self.send((WEB / "templates/index.html").read_bytes(), "text/html")
        super().do_GET()


def exercise(engine, origin, args):
    browser = engine.launch()
    print(engine.name, browser.version, flush=True)
    page = browser.new_page(color_scheme="dark", timezone_id="UTC")
    errors = []
    page.on("pageerror", lambda exc: errors.append(str(exc)))
    page.on("console", lambda m: errors.append(m.text) if "Content Security Policy" in m.text else None)
    png = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
    image = args.jpeg.read_bytes() if args.jpeg else png
    mime = "image/jpeg" if args.jpeg else "image/png"
    pdf = args.pdf.read_bytes()
    files, bodies = [], {}
    for i, (name, kind, body) in enumerate([
        ("Mountain Lake.jpg" if args.jpeg else "pixel.png", mime, image),
        ("Alpine Field Notes.pdf", "application/pdf", pdf),
        (LONG, mime, image), ("Field notes.bin", "application/octet-stream", b"fixture"),
        ("Incomplete.png", "image/png", b"invalid image bytes"),
    ], 1):
        fid = FIRST.split("/")[-1][:-1] + str(i)
        files.append(dict(id=fid, name=name, mime=kind, size=len(body), sha256=hashlib.sha256(body).hexdigest(),
                          folder_id=None, created_at="2026-12-24T17:42:00Z"))
        bodies[fid] = body

    def api(route):
        req = route.request
        path = urlsplit(req.url).path.removeprefix("/api/v1/")
        assert req.headers.get("authorization") == "Bearer synthetic"
        if path == "me":
            return route.fulfill(json={"email": "shell@example.invalid"})
        if path in ("files", "folders"):
            return route.fulfill(json={"items": files if path == "files" else []})
        fid = path.split("/")[1]
        item = next(f for f in files if f["id"] == fid)
        if not path.endswith("/content"):
            return route.fulfill(json=item)
        body = bodies[fid]
        headers = {"Content-Type": item["mime"], "X-Content-SHA256": item["sha256"]}
        if "range" in req.headers:
            start, end = map(int, req.headers["range"].removeprefix("bytes=").split("-"))
            headers["Content-Range"] = f"bytes {start}-{end}/{len(body)}"
            return route.fulfill(status=206, headers=headers, body=body[start:end + 1])
        return route.fulfill(headers=headers, body=body)

    page.route("**/api/v1/**", api)
    page.add_init_script("""localStorage.setItem("gce.session.epoch", "fixture");
        localStorage.setItem("gce.session.v2", JSON.stringify({epoch:"fixture",access:"synthetic",refresh:"fixture",status:"ready"}));
        window.violations = [];
        document.addEventListener("securitypolicyviolation", e => violations.push(e.violatedDirective));""")
    page.goto(origin + "/files")
    page.wait_for_selector("#file-list .card-open")
    page.evaluate("document.fonts.ready")
    page.set_default_timeout(10000)
    modal = page.locator("#preview-modal")
    close = page.locator("#preview-close")
    info = page.locator("#preview-info")
    panel = page.locator("#preview-panel")
    out = args.output / engine.name
    out.mkdir(parents=True, exist_ok=True)

    def shot(name):
        page.wait_for_timeout(275)
        page.screenshot(path=out / (name + ".png"))

    def show(index, state="ready"):
        page.evaluate("id => navigateTo('/files/' + id)", files[index]["id"])
        page.wait_for_function("s => preview.active?.state === s", arg=state, timeout=8000)
        expect(close).to_be_focused()
        expect(modal).to_have_accessible_name("File information" if index == 3 else
                                             "PDF Preview" if index == 1 else "Image Preview")
        assert page.evaluate("document.querySelectorAll('dialog:modal').length === 1")

    def dismiss():
        page.keyboard.press("Escape")
        page.wait_for_url(origin + "/files")
        page.wait_for_function("() => !preview.active && !preview.retiring && !document.querySelector('dialog[open]')")
        assert page.evaluate("""() => !document.querySelector('#preview-image[src]') &&
            !document.querySelector('#pdf-canvas').width && !document.querySelector('#preview-facts').textContent &&
            !document.querySelector('#preview-full-name').textContent""")

    def layout(label):
        problem = modal.evaluate("""d => {
            const w = innerWidth, h = innerHeight, box = d.getBoundingClientRect();
            if (box.width !== w || box.height !== h || d.scrollWidth > w || d.scrollHeight > h ||
                document.documentElement.scrollWidth > w) return ['overflow', w, h, d.scrollWidth, d.scrollHeight];
            const controls = [...d.querySelectorAll('button, .pdf-toolbar, #preview-panel, #preview-file-name')];
            for (const c of controls) {
                if (c.closest('#pdf-thumbs') || !c.getClientRects().length || getComputedStyle(c).visibility === 'hidden') continue;
                const r = c.getBoundingClientRect(), id = c.id || c.className;
                if (r.left < -0.5 || r.top < -0.5 || r.right > w+.5 || r.bottom > h+.5 || !r.width) return [id, r];
                if (c.matches('button')) {
                    if (r.width < 44 || r.height < 44) return ['target', id, r];
                    for (const x of [r.left+9,r.right-9]) {
                        if (!c.contains(document.elementFromPoint(x, r.top+r.height/2))) return ['covered', id];
                    }
                }
            }
            const stage=d.querySelector('.preview-stage').getBoundingClientRect();
            if (stage.height < 60 || stage.width < 100) return ['stage', stage];
            return null;
        }""")
        assert not problem, (label, problem)

    def contrast():
        # Worst endpoint of both opaque gradients. Test text, icons and focus independently.
        ratios = modal.evaluate(r"""d => {
            const style = getComputedStyle(d);
            const rgb = hex => hex.slice(1).match(/../g).map(pair=>parseInt(pair,16));
            const token = name => style.getPropertyValue('--'+name).trim();
            const luminance = c => c.map(v=>v/255).map(v=>v<=.04045?v/12.92:((v+.055)/1.055)**2.4)
                .reduce((a,v,i)=>a+v*[.2126,.7152,.0722][i],0);
            const ratio = (a,b) => {
                const f=luminance(a)+.05, g=luminance(b)+.05;
                return Math.max(f/g,g/f);
            };
            const ends = [...token("viewer-glass").matchAll(/#[a-f0-9]{6}/ig)].map(m=>rgb(m[0]));
            const surfaces = [rgb(token("viewer-base")),rgb(token("viewer-tint")), ...ends];
            const worst = c => Math.min(...surfaces.map(bg=>ratio(c,bg)));
            const ink = sel => getComputedStyle(d.querySelector(sel)).color.match(/\d+/g).map(Number);
            return {
                name:worst(ink("#preview-file-name")), metadata:worst(ink("#preview-title")),
                icon:worst(ink("#preview-close")), focus:worst(rgb(token("focus"))),
                selected:ratio(rgb(token("accent")),rgb(token("accent-soft")))
            };
        }""")
        print("contrast", page.evaluate("document.documentElement.classList.contains('dark')"), ratios)
        for key, value in ratios.items():
            assert value >= (3 if key in ("icon", "focus") else 4.5), (key, value)

    checks = 0
    for width, height in SIZES:
        page.set_viewport_size(dict(width=width, height=height))
        for kind, index in (("image", 0), ("pdf", 1)):
            show(index)
            page.wait_for_timeout(180)
            assert page.evaluate("""() => preview.active.adapter.kind==='image' ?
                document.querySelector('#preview-image').naturalWidth>0 : document.querySelector('#pdf-canvas').width>0""")
            label = f"{kind}-{width}x{height}"
            layout(label)
            if width in (1440, 390, 844, 320):
                shot(label + "-dark")
            if width == 1440:
                contrast()
                page.emulate_media(color_scheme="light")
                expect(page.locator("html")).not_to_have_class("dark")
                assert not page.evaluate("document.documentElement.classList.contains('dark')")
                shot(label + "-light")
                contrast()
                page.emulate_media(color_scheme="dark")
                page.wait_for_function("() => document.documentElement.classList.contains('dark')")
            if index == 1:
                scroll = page.locator("#pdf-scroll")
                assert scroll.evaluate("""s => {
                    const css = getComputedStyle(s);
                    const space = s.clientWidth - parseFloat(css.paddingLeft) - parseFloat(css.paddingRight);
                    const canvas = s.querySelector("canvas");
                    const pdf = preview.active.adapter;
                    const base = pdf.page.getViewport({scale:1, rotation:pdf.viewport.rotation});
                    const height = s.clientHeight - parseFloat(css.paddingTop) - parseFloat(css.paddingBottom);
                    const fit = Math.min(3, space / base.width, pdf.mode === "page" ? height / base.height : Infinity);
                    return s.scrollWidth <= s.clientWidth && canvas.clientWidth <= space &&
                        Math.abs(pdf.scale - fit) < .00001 && Math.abs(canvas.clientWidth - fit * base.width) <= 1;
                }"""), label
                assert page.locator("#pdf-page-info").evaluate("e => e.clientHeight <= 2 * parseFloat(getComputedStyle(e).fontSize)")
                if width in (320, 390):
                    initial = page.evaluate("preview.active.adapter.scale")
                    page.locator("#pdf-zoom-out").click()
                    page.wait_for_function("() => !preview.active.adapter.renderTask")
                    assert page.evaluate("preview.active.adapter.scale") < initial
                    assert scroll.evaluate("s=>s.scrollWidth<=s.clientWidth")
                    shot(label + "-zoom-out")
            info.click()
            expect(info).to_have_attribute("aria-expanded", "true")
            expect(panel).to_be_focused()
            expect(panel).to_contain_text(files[index]["name"])
            expect(panel).to_contain_text("Pages" if index else "Dimensions")
            page.wait_for_timeout(180)
            layout(label + "-info")
            if width in (1440, 390):
                shot(label + "-info")
            info.click()
            expect(panel).to_be_hidden()
            checks += 2
            dismiss()
        print("layout", width, height, "PASS", flush=True)

    page.set_viewport_size(dict(width=390, height=844))
    show(2)
    expect(page.locator("#preview-file-name")).to_have_attribute("title", LONG)
    layout("unicode")
    shot("long-unicode")
    def focus_info():
        page.keyboard.press("Shift+Tab")
        if page.locator("#image-fullscreen").is_visible():
            expect(page.locator("#image-fullscreen")).to_be_focused()
            page.keyboard.press("Shift+Tab")
        expect(info).to_be_focused()

    focus_info()
    page.keyboard.press("Space")
    expect(panel).to_be_focused()
    expect(panel).to_contain_text(LONG)
    layout("unicode panel")
    shot("long-unicode-expanded")
    page.keyboard.press("Tab")
    expect(page.locator("#image-prev")).to_be_focused()
    page.keyboard.press("i")
    expect(panel).to_be_hidden()
    close.focus()
    page.keyboard.press("Tab")
    expect(page.locator("#image-prev")).to_be_focused()
    page.keyboard.press("Tab")
    expect(page.locator("#image-next")).to_be_focused()
    page.keyboard.press("Tab")
    expect(page.locator("#image-out")).to_be_focused()
    page.keyboard.press("Shift+Tab")
    expect(page.locator("#image-next")).to_be_focused()
    close.focus()
    assert page.evaluate("""() => {
        document.querySelector('#sign-out').focus();
        return document.activeElement.id === 'preview-close';
    }""")
    for key in ("Delete", "/"):
        page.keyboard.press(key)
        expect(close).to_be_focused()
        assert page.evaluate("document.querySelectorAll('dialog[open]').length === 1")
    page.keyboard.press("Escape")
    page.wait_for_url(origin + "/files")
    page.set_viewport_size(dict(width=1440, height=900))
    opener = page.get_by_role("button", name="Preview " + files[0]["name"], exact=True)
    opener.press("Enter")
    page.wait_for_function("() => preview.active?.state==='ready'")
    focus_info()
    assert info.evaluate("el=>el.matches(':focus-visible') && getComputedStyle(el).outlineStyle !== 'none'")
    shot("keyboard-focus")
    dismiss()
    expect(opener).to_be_focused()
    # Switching while the panel is open must clear all old names and metadata.
    show(0)
    info.click()
    show(1)
    expect(panel).to_be_hidden()
    expect(info).to_have_attribute("aria-expanded", "false")
    expect(panel).not_to_contain_text(files[0]["name"])
    info.click()
    expect(panel).to_contain_text("Pages")
    expect(panel).not_to_contain_text("Dimensions")
    dismiss()
    await_motion = """() => document.querySelector('#preview-modal').getAnimations({subtree:true})
        .some(a => a.animationName==='reveal-dialog')"""
    page.emulate_media(reduced_motion="reduce")
    show(1)
    assert not page.evaluate(await_motion)
    assert modal.evaluate("d=>getComputedStyle(d,'::backdrop').transitionDuration === '0s'")
    page.locator("#pdf-next").press("Enter")
    expect(page.locator("#pdf-page-info")).to_have_text("Page 2 of 2")
    expect(page.locator("#pdf-scroll")).to_be_focused()
    page.locator("#pdf-prev").press("Space")
    expect(page.locator("#pdf-page-info")).to_have_text("Page 1 of 2")
    dismiss()
    page.emulate_media(reduced_motion="no-preference")
    for i, state in ((3, "unsupported"), (4, "error")):
        show(i, state)
        layout(state)
        expect(page.locator("#preview-download")).to_be_visible()
        expect(page.locator("#preview-details" if i == 3 else "#preview-error")).to_be_visible()
        shot(state)
        dismiss()

    # Hold a real response at the client boundary until release. No spinner delay in production.
    page.evaluate("""id => {
        const original = window.fetch, gate = Promise.withResolvers();
        window.release = () => { window.fetch=original; gate.resolve(); };
        window.fetch = async (...args) => {
            const response = await original(...args);
            if (args[0].url?.endsWith('/content')) await gate.promise;
            return response;
        };
        void navigateTo('/files/' + id);
    }""", files[0]["id"])
    page.wait_for_function("() => preview.active?.state==='loading'")
    layout("loading")
    expect(page.locator("#preview-spinner")).to_be_visible()
    shot("loading")
    dismiss()
    page.evaluate("release()")

    for action in ("close", "logout"):
        if action == "logout":
            page.evaluate("() => { session.logout = () => new Promise(()=>{}); }")
        result = page.evaluate("""([id, action]) => {
            void navigateTo('/files/'+id);
            const view = preview.active;
            const moving = document.querySelector('#preview-modal').getAnimations({subtree:true})
                .some(a => a.animationName==='reveal-dialog');
            document.getElementById(action==='close'?'preview-close':'sign-out').click();
            return [moving, !preview.active, view.controller.signal.aborted, view.state,
                document.querySelector('#preview-modal').open];
        }""", [files[0]["id"], action])
        assert result == [True, True, True, "closed", False], result
        if action == "close":
            page.wait_for_url(origin + "/files")
    page.wait_for_timeout(225)
    assert page.evaluate("!preview.active && !document.querySelector('#preview-image[src]') && !violations.length")
    assert not errors, errors
    print(engine.name, "layout checks", checks, "keyboard, isolation, states, reduced motion, close/logout during motion PASS")
    browser.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--jpeg", type=Path)
    parser.add_argument("--pdf", type=Path, default=HERE / "fixtures/preview.pdf")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    with ThreadingHTTPServer(("127.0.0.1", 0), Static) as server, sync_playwright() as pw:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            for engine in (pw.chromium, pw.firefox):
                exercise(engine, f"http://127.0.0.1:{server.server_port}", args)
        finally:
            server.shutdown()
