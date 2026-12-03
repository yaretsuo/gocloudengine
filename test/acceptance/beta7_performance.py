#!/usr/bin/env python3
"""Compare two built revisions on Chromium with paired real Go/PostgreSQL fixtures."""
import argparse
import json
import math
import os
from pathlib import Path
import platform
import threading

from playwright.sync_api import expect

from b7_e2e import BackendFixture
from b8_metrics import browser_rss, chromium_identity

TRACE = """() => {
    localStorage.setItem("theme", "light");
    window.catalogTrace = {long: []};
    const observer = new PerformanceObserver(list => {
        for (const entry of list.getEntries()) catalogTrace.long.push(entry.duration);
    });
    observer.observe({type: "longtask", buffered: true});
}"""

SCROLL = """() => new Promise(resolve => {
    const frames = [];
    const distance = Math.min(8000, document.documentElement.scrollHeight - innerHeight);
    window.scrollTo(0, 0);
    const step = now => {
        frames.push(now);
        const elapsed = now - frames[0];
        const fraction = Math.min(1, elapsed / 1800);
        window.scrollTo(0, distance * (1 - Math.abs(2 * fraction - 1)));
        if (fraction < 1) requestAnimationFrame(step);
        else resolve(frames.slice(1).map((tick, i) => tick - frames[i]));
    };
    requestAnimationFrame(step);
})"""

PAINT = """() => new Promise(resolve => requestAnimationFrame(() =>
    requestAnimationFrame(() => resolve(performance.now() - catalogTrace.input))))"""


def percentile(values, percentile):
    return sorted(values)[math.ceil(len(values) * percentile) - 1]


class CatalogBenchmark(BackendFixture):
    access_token_ttl = "15m"

    def prepare(self):
        self.login()
        token = self.page.evaluate("session.read().access")
        status, body = self.request("/api/v1/folders", token=token, method="POST", data={"name": "Workset"})
        self.assertEqual(status, 201)
        folder = json.loads(body)["id"]
        self.sql(f"""
            INSERT INTO folders (owner_id, parent_id, name, created_at)
            SELECT '{self.owner}', '{folder}', 'folder-'||lpad(i::text,5,'0'), '2026-11-24'::timestamptz
            FROM generate_series(1, 1001) AS i;
            INSERT INTO files (owner_id, folder_id, name, mime, size, sha256, storage_key, created_at)
            SELECT '{self.owner}', '{folder}', 'asset-'||lpad(i::text,5,'0')||'.txt',
                   'text/plain', 8192, decode(repeat('00',32),'hex'), gen_random_uuid()::text,
                   '2026-11-24'::timestamptz + i * interval '1 minute'
            FROM generate_series(1, 1000) AS i;
        """)
        return self.context.storage_state(indexed_db=True)

    def measure(self, state, rate, repetition):
        with self.browser.new_context(storage_state=state, viewport={"width": 1440, "height": 900},
                                      device_scale_factor=1, color_scheme="light", reduced_motion="no-preference") as context:
            context.add_init_script(f"({TRACE})()")
            page = context.new_page()
            cdp = context.new_cdp_session(page)
            cdp.send("Emulation.setCPUThrottlingRate", {"rate": rate})
            pid, _ = chromium_identity(self.browser)
            rss = []
            done = threading.Event()

            def poll():
                while not done.is_set():
                    rss.append(browser_rss(pid))
                    done.wait(.1)

            sampler = threading.Thread(target=poll)
            sampler.start()
            heap = []
            try:
                page.goto(self.url + "/files")
                expect(page.locator("#folder-count")).to_have_text("1")
                page.evaluate("document.fonts.ready")
                resources = page.evaluate("""() => performance.getEntriesByType('resource')
                    .filter(entry => new URL(entry.name).pathname.startsWith('/static/'))
                    .map(entry => [new URL(entry.name).pathname, entry.encodedBodySize])""")
                heap.append(cdp.send("Runtime.getHeapUsage")["usedSize"])
                open_folder = page.locator("#folder-list").get_by_role("button", name="Workset", exact=True)
                self.mark(open_folder, "click")
                open_folder.click()
                expect(page.locator("#folder-count")).to_have_text("200")
                expect(page.locator("#file-count")).to_have_text("100")
                open_ms = page.evaluate(PAINT)
                for folders, files in ((400, 200), (600, 300), (800, 400), (1000, 500), (1001, 600)):
                    page.locator("#folder-more").click()
                    expect(page.locator("#folder-count")).to_have_text(str(folders))
                    page.locator("#file-more").click()
                    expect(page.locator("#file-count")).to_have_text(str(files))
                dom = page.evaluate("document.querySelectorAll('*').length")
                heap.append(cdp.send("Runtime.getHeapUsage")["usedSize"])
                frames = page.evaluate(SCROLL)
                heap.append(cdp.send("Runtime.getHeapUsage")["usedSize"])
                search = page.locator("#global-search")
                self.mark(search, "input")
                search.fill("asset-00420")
                expect(page.locator("#catalog-results li")).to_have_count(1)
                search_ms = page.evaluate(PAINT)
                long_tasks = page.evaluate("catalogTrace.long")
                return {
                    "repetition": repetition, "cpu_rate": rate, "browser": self.browser.version,
                    "static_resource_bytes": sum(item[1] for item in resources), "resources": resources,
                    "dom_elements": dom, "open_and_paint_ms": round(open_ms, 2),
                    "search_and_paint_ms": round(search_ms, 2),
                    "frames": len(frames), "fps": round(1000 * len(frames) / sum(frames), 2),
                    "frame_p50_ms": round(percentile(frames, .50), 2),
                    "frame_p95_ms": round(percentile(frames, .95), 2),
                    "frame_p99_ms": round(percentile(frames, .99), 2),
                    "frames_over_20_ms": sum(frame > 20 for frame in frames), "frame_intervals_ms": frames,
                    "long_tasks": long_tasks, "browser_rss_samples": len(rss),
                    "browser_peak_sampled_rss_bytes": max(rss), "v8_heap_checkpoints_bytes": heap,
                }
            finally:
                done.set()
                sampler.join()
                cdp.detach()

    @staticmethod
    def mark(control, event):
        control.evaluate("""(element, type) => element.addEventListener(type, () => {
            catalogTrace.input = performance.now();
        }, {capture: true, once: true})""", event)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--baseline", type=Path, required=True)
    parser.add_argument("--candidate", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--repetitions", type=int, default=3, choices=range(1, 11))
    args = parser.parse_args()
    args.output.mkdir(parents=True, exist_ok=True)
    info = {"system": platform.system(), "kernel": platform.release(), "architecture": platform.machine(),
            "cpu": next(line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
                        if line.startswith("model name")),
            "viewport": [1440, 900], "device_scale_factor": 1, "scroll_ms": 1800}
    (args.output / "host.json").write_text(json.dumps(info, indent=2) + "\n")

    for label, binary in (("beta6", args.baseline), ("beta7", args.candidate)):
        os.environ["GCE_TEST_BINARY"] = str(binary.resolve(strict=True))
        CatalogBenchmark.setUpClass()
        fixture = CatalogBenchmark()
        try:
            fixture.setUp()
            state = fixture.prepare()
            results = []
            for repetition in range(1, args.repetitions + 1):
                for rate in (1, 4):
                    result = fixture.measure(state, rate, repetition)
                    results.append(result)
                    print(label, {key: result[key] for key in ("cpu_rate", "fps", "frame_p95_ms", "dom_elements")},
                          flush=True)
            (args.output / f"{label}.json").write_text(json.dumps(results, indent=2) + "\n")
        finally:
            fixture.doCleanups()
            CatalogBenchmark.tearDownClass()


if __name__ == "__main__":
    main()
