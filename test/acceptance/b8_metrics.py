"""Linux native-download measurements, not a claim of bounded browser memory.

Sum RSS counts shared pages more than once. JS heap is sampled by the page;
disk counts logical bytes (including downloads), not filesystem allocation.
Sampling every 100ms may miss shorter peaks. No URLs/credentials are recorded.
"""
import json
from pathlib import Path
import threading
import time


def launch_metrics_chromium(browser_type, downloads, executable_path=None):
    """Enable the CDP command-line query explicitly for this isolated browser."""
    options = {"headless": True, "downloads_path": str(downloads), "args": ["--enable-automation"]}
    if executable_path:
        options["executable_path"] = executable_path
    return browser_type.launch(**options)


def browser_pid(processes):
    """Select only the unique browser reported by this browser's CDP session."""
    if not isinstance(processes, list):
        raise RuntimeError("Chromium CDP process inventory is unavailable")
    roots = [p for p in processes if isinstance(p, dict) and p.get("type") == "browser"]
    if len(roots) != 1:
        raise RuntimeError("Chromium CDP must report exactly one browser root process")
    raw = roots[0].get("id")
    try:
        pid = int(raw)
    except (TypeError, ValueError, OverflowError):
        raise RuntimeError("Chromium CDP browser PID is invalid") from None
    if isinstance(raw, bool) or raw != pid or pid <= 0:
        raise RuntimeError("Chromium CDP browser PID is invalid")
    return pid


def profile_directory(arguments):
    """Read structured CDP argv, never the lossy Linux /proc process title."""
    if not isinstance(arguments, list) or not all(isinstance(arg, str) and "\0" not in arg for arg in arguments):
        raise RuntimeError("Chromium CDP command line is unavailable")
    paths = []
    for index, arg in enumerate(arguments):
        if arg == "--user-data-dir":
            if index+1 == len(arguments):
                raise RuntimeError("Chromium --user-data-dir has no value")
            paths.append(arguments[index+1])
        elif arg.startswith("--user-data-dir="):
            paths.append(arg.split("=", 1)[1])
    if len(paths) != 1:
        raise RuntimeError("Chromium CDP command line must contain exactly one --user-data-dir")
    if not paths[0] or not Path(paths[0]).is_absolute():
        raise RuntimeError("Chromium profile path must be nonempty and absolute")
    try:
        profile = Path(paths[0]).resolve(strict=True)
        if profile == Path(profile.anchor) or not profile.is_dir() or next(profile.iterdir(), None) is None:
            raise RuntimeError("Chromium profile must be an existing nonempty directory, not filesystem root")
    except OSError as error:
        raise RuntimeError("Chromium profile directory is inaccessible") from error
    return profile


def chromium_identity(browser):
    # launch_metrics_chromium explicitly sets --enable-automation, required by
    # Browser.getBrowserCommandLine. Fail closed if CDP cannot supply either.
    cdp = browser.new_browser_cdp_session()
    try:
        pid = browser_pid(cdp.send("SystemInfo.getProcessInfo").get("processInfo"))
        profile = profile_directory(cdp.send("Browser.getBrowserCommandLine").get("arguments"))
        return pid, profile
    finally:
        cdp.detach()


def tree_rss(pid):
    pending, seen, total = [pid], set(), 0
    while pending:
        current = pending.pop()
        if current in seen:
            continue
        seen.add(current)
        try:
            status = Path(f"/proc/{current}/status").read_text()
            total += next(int(line.split()[1])*1024 for line in status.splitlines() if line.startswith("VmRSS:"))
            pending.extend(int(child) for child in Path(f"/proc/{current}/task/{current}/children").read_text().split())
        except (OSError, StopIteration):
            pass  # Process exited between samples.
    return total


def browser_rss(pid):
    rss = tree_rss(pid)
    if rss <= 0:
        raise RuntimeError("browser RSS is unavailable; cannot report memory measurements")
    return rss


def tree_bytes(roots):
    total = 0
    for root in roots:
        for path in root.rglob("*"):
            try:
                if path.is_file() and not path.is_symlink():
                    total += path.stat().st_size
            except OSError:
                pass  # Chromium may remove a temporary file concurrently.
    return total


class NativeMetrics:
    def __init__(self, browser, page, downloads):
        self.page = page
        self.version = browser.version
        self.pid, profile = chromium_identity(browser)
        self.roots = [profile, downloads]
        self.stop = threading.Event()
        self.error = None
        self.samples = 0
        self.rss = self.base_rss = browser_rss(self.pid)
        self.disk = self.base_disk = tree_bytes(self.roots)

    def __enter__(self):
        self.page.evaluate("""() => {
            window.b8HeapPeak = performance.memory?.usedJSHeapSize ?? null;
            window.b8HeapTimer = setInterval(() => {
                if (performance.memory) b8HeapPeak = Math.max(b8HeapPeak, performance.memory.usedJSHeapSize);
            }, 100);
        }""")
        self.start = time.monotonic()
        self.thread = threading.Thread(target=self.sample, daemon=True)
        self.thread.start()
        return self

    def sample(self):
        try:
            while True:
                self.rss = max(self.rss, browser_rss(self.pid))
                self.disk = max(self.disk, tree_bytes(self.roots))
                self.samples += 1
                if self.stop.wait(.1):
                    return
        except Exception as error:
            self.error = error

    def __exit__(self, *_):
        self.stop.set()
        self.thread.join(timeout=5)
        if self.thread.is_alive():
            raise RuntimeError("native download sampler did not stop")
        if self.error is not None:
            raise RuntimeError("native download sampler failed; measurements incomplete") from self.error
        self.rss = max(self.rss, browser_rss(self.pid))
        self.disk = max(self.disk, tree_bytes(self.roots))
        self.samples += 1
        self.heap = self.page.evaluate("() => { clearInterval(b8HeapTimer); return b8HeapPeak; }")

    def write(self, path, *, size, started, completed):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(dict(bytes=size, browser_version=self.version, samples=self.samples, sample_interval_ms=100,
            browser_tree_rss_baseline_bytes=self.base_rss, browser_tree_rss_peak_bytes=self.rss,
            profile_and_download_logical_bytes_baseline=self.base_disk,
            profile_and_download_logical_bytes_peak=self.disk, sampled_js_heap_peak_bytes=self.heap,
            download_event_seconds=started-self.start, download_complete_seconds=completed-self.start), indent=2)+"\n")
