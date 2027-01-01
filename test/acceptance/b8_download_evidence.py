"""Bounded, credential-free PDF/native download evidence. Never retries a GET.

CDP Network.loadingFailed(ERR_ABORTED) can be normal download handoff. Only the
Playwright download result and the actual artifact bytes decide test success.
No raw URL/header/body/exception message is written to the report.
"""
import base64
from datetime import datetime
import hashlib
import json
from pathlib import Path
import re
import time
from urllib.parse import urlsplit

LIMIT = 512
NET_ERRORS = {"ERR_ABORTED", "ERR_FAILED", "ERR_HTTP_RESPONSE_CODE_FAILURE", "ERR_ACCESS_DENIED",
              "ERR_CONNECTION_CLOSED", "ERR_CONNECTION_RESET", "ERR_CONNECTION_REFUSED", "ERR_TIMED_OUT",
              "ERR_CONTENT_LENGTH_MISMATCH", "ERR_INVALID_RESPONSE", "ERR_BLOCKED_BY_CLIENT",
              "ERR_BLOCKED_BY_RESPONSE", "ERR_FILE_NOT_FOUND", "ERR_FILE_NO_SPACE", "ERR_NETWORK_CHANGED"}
ROUTES = {"/dl/{id}/{ticket}": "native", "/api/v1/files/{id}/download-ticket": "ticket",
          "/api/v1/files/{id}/content": "content", "/api/v1/auth/refresh": "refresh"}


def route(url):
    if not isinstance(url, str) or len(url) > 8192:
        return "other"
    try:
        parsed = urlsplit(url)
        if parsed.scheme == "chrome-extension":
            return "browser_extension"
        if parsed.scheme in ("chrome", "about", "blob"):
            return "browser_internal"
        path = parsed.path
    except ValueError:
        return "other"
    if re.fullmatch(r"/dl/[^/]+/[^/]+", path):
        return "native"
    if re.fullmatch(r"/api/v1/files/[^/]+/download-ticket", path):
        return "ticket"
    if re.fullmatch(r"/api/v1/files/[^/]+/content", path):
        return "content"
    return {"/": "home", "/login": "login", "/api/v1/auth/refresh": "refresh"}.get(path, "other")


def number(value):
    return value if type(value) in (int, float) and 0 <= value <= 2**53 else None


def log_time(value):
    if not isinstance(value, str) or not re.fullmatch(r"[0-9T:Z.+-]{1,64}", value):
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
        return number(parsed.timestamp()*1000) if parsed.tzinfo else None
    except ValueError:
        return None


def failure_kind(value):
    if value is None:
        return "none"
    if value in ("canceled", "cancelled"):
        return "canceled"
    match = re.search(r"\bnet::(ERR_[A-Z_]{1,64})\b", str(value))
    return match[1] if match and match[1] in NET_ERRORS else "other_error"


def access_expiry(headers):
    # Unverified metadata for diagnostics ONLY; never an authorization decision.
    raw = next((v for k, v in headers.items() if k.lower() == "authorization"), "")
    if not isinstance(raw, str) or len(raw) > 8192:
        return None
    try:
        scheme, token = raw.split()
        if scheme.lower() != "bearer":
            return None
        payload = token.split(".")[1]
        exp = json.loads(base64.urlsafe_b64decode(payload+"="*((-len(payload)) % 4))).get("exp")
        return exp*1000 if type(exp) is int and 0 <= exp <= 2**43 else None
    except (ValueError, IndexError, UnicodeError, AttributeError):
        return None


class Records:
    def __init__(self):
        self.events, self.ids, self.requests, self.pending_extra = [], {}, {}, {}
        self.dropped = 0
        self.start = time.monotonic()
        self.phase = "observe"

    def ref(self, kind, value):
        key = (kind, hashlib.sha256(str(value).encode()).digest())
        if key not in self.ids:
            if len(self.ids) >= LIMIT:
                self.dropped += 1
                return "overflow"
            self.ids[key] = kind+str(len(self.ids)+1)
        return self.ids[key]

    def add(self, event, **safe):
        if len(self.events) >= LIMIT:
            self.dropped += 1
            return
        self.events.append(dict(event=event, phase=self.phase, ms=round((time.monotonic()-self.start)*1000, 3), **safe))

    def request(self, event):
        request = event.get("request", {})
        role = route(request.get("url"))
        pending = self.pending_extra.pop(event.get("requestId"), None)
        if role not in ("native", "ticket", "content", "refresh") or len(self.requests) >= LIMIT:
            return
        key = event.get("requestId")
        metadata = {"request": self.ref("q", key), "route": role,
                    "method": request.get("method") if request.get("method") in ("GET", "HEAD", "POST") else "other"}
        if role == "native":
            metadata["capability"] = self.ref("c", urlsplit(request["url"]).path)
        self.requests[key] = metadata
        wall_time = number(event.get("wallTime"))
        headers = {k.lower(): v for k, v in request.get("headers", {}).items()}
        range_header = headers.get("range")
        parsed_range = re.fullmatch(r"bytes=([0-9]{0,16})-([0-9]{0,16})", str(range_header)) if range_header else None
        self.add("http_request", **metadata, wall_unix_ms=wall_time*1000 if wall_time is not None else None,
                 range_requested=range_header is not None,
                 range_bounds=[int(v) if v else None for v in parsed_range.groups()] if parsed_range else None,
                 conditional=any(k in headers for k in ("if-range", "if-modified-since", "if-none-match")),
                 access_expiry_unix_ms=access_expiry(request.get("headers", {})) if role == "ticket" else None)
        if pending:
            self.add("http_response_extra", **metadata, **pending, extra_preceded_request=True)

    def response(self, event, extra=False):
        metadata = self.requests.get(event.get("requestId"))
        response = event if extra else event.get("response", {})
        headers = {k.lower(): v for k, v in response.get("headers", {}).items()}
        length = str(headers.get("content-length", ""))
        disposition = str(headers.get("content-disposition", "")).split(";", 1)[0].lower()
        content_type = str(headers.get("content-type", "")).split(";", 1)[0].lower()
        fields = dict(status=number(response.get("statusCode" if extra else "status")),
                 from_cache=response.get("fromDiskCache") is True, from_service_worker=response.get("fromServiceWorker") is True,
                 server_request=self.ref("s", headers["x-request-id"]) if headers.get("x-request-id") else None,
                 content_length=int(length) if re.fullmatch(r"[0-9]{1,16}", length) else None,
                 content_type=content_type if content_type in ("application/pdf", "application/json", "application/octet-stream") else "other",
                 disposition=disposition if disposition in ("attachment", "inline") else "other",
                 no_store="no-store" in str(headers.get("cache-control", "")))
        if metadata is None:
            if extra and len(self.pending_extra) < 64:
                self.pending_extra[event.get("requestId")] = fields
            return
        self.add("http_response_extra" if extra else "http_response", **metadata, **fields)

    def finished(self, event, failed=False):
        metadata = self.requests.get(event.get("requestId"))
        if metadata:
            self.add("network_failed" if failed else "network_finished", **metadata,
                     error=failure_kind(event.get("errorText")) if failed else None,
                     cancelled=event.get("canceled") is True,
                     encoded_bytes=number(event.get("encodedDataLength")))

    def server(self, path, offset, end=None):
        rows = []
        with path.open("rb") as source:
            source.seek(offset)
            data = source.read(min(128*1024, max(0, end-offset)) if end is not None else 128*1024)
        for line in data.splitlines():
            try:
                value = json.loads(line)
            except (ValueError, UnicodeError):
                continue
            if not isinstance(value, dict):
                continue
            role = ROUTES.get(value.get("route"), "other")
            if role == "other" and value.get("level") != "ERROR":
                continue
            if len(rows) >= LIMIT:
                break
            rows.append(dict(route=role, server_request=self.ref("s", value.get("request_id")) if value.get("request_id") else None,
                             request_completed=value.get("msg") == "request", status=number(value.get("status")),
                             bytes=number(value.get("bytes")), duration_ms=number(value.get("duration_ms")),
                             end_unix_ms=log_time(value.get("time")),
                             server_error=value.get("level") == "ERROR"))
        return rows


OBSERVER = """() => {
    if (window.gceDownloadSignals) return;
    window.gceDownloadSignals=[];
    const epoch=()=>{try{return localStorage.getItem('gce.session.epoch');}catch{return null;}};
    const initialEpoch=epoch();
    const send=signal=>{
        if(gceDownloadSignals.length>=32)return;
        gceDownloadSignals.push(signal);
        if(typeof window.gceDownloadSignal==='function')void window.gceDownloadSignal(signal).catch(()=>{});
    };
    window.addEventListener('storage',event=>{
        if(event.key==='gce.session.epoch')send({kind:'epoch',changed:epoch()!==initialEpoch,time:performance.now()});
    });
    document.addEventListener('click', event => {
        const target=event.target.closest?.('#pdf-download,#preview-close,a[download]');
        if (!target) return;
        const signal={kind:target.id==='pdf-download'?'button':target.id==='preview-close'?'preview_close':'anchor',
            active:navigator.userActivation?.isActive===true, trusted:event.isTrusted,
            changed:epoch()!==initialEpoch,time:performance.now()};
        send(signal);
    },true);
}"""


class DownloadEvidence:
    def __init__(self, browser, context, page, server_log, output):
        self.browser, self.context, self.page = browser, context, page
        self.server_log, self.output = server_log, output
        self.offset = server_log.stat().st_size
        self.records = Records()
        self.listeners, self.sessions = [], []
        self.server_stopped = False
        self.server_end = None
        self.browser_session = None
        self.histograms_before = None

    def listen(self, emitter, name, callback):
        emitter.on(name, callback)
        self.listeners.append((emitter, name, callback))

    def start(self):
        self.listen(self.browser, "disconnected", lambda *_: self.records.add("browser_disconnected"))
        self.listen(self.context, "close", lambda *_: self.records.add("context_closed"))
        self.listen(self.context, "page", self.attach_page)
        try:
            self.context.expose_binding("gceDownloadSignal", self.click_signal)
            self.page.evaluate(OBSERVER)  # This page has already completed login.
        except Exception:
            self.records.add("click_observer_unavailable")
        self.attach_page(self.page)
        try:
            session = self.browser.new_browser_cdp_session()
            self.sessions.append(session)
            self.browser_session = session
            args = session.send("Browser.getBrowserCommandLine").get("arguments", [])
            name = Path(args[0]).name if args else ""
            kind = "headless_shell" if name in ("chrome-headless-shell", "headless_shell") else "full_chromium" if name in ("chrome", "chromium") else "other"
            version = self.browser.version
            self.records.add("browser_kind", kind=kind,
                version=version if isinstance(version, str) and re.fullmatch(r"[0-9.]{1,64}", version) else "other")
            self.histograms_before = self.interrupt_histograms()
            for name in ("Browser.downloadWillBegin", "Browser.downloadProgress"):
                self.listen(session, name, lambda event, name=name: self.browser_download(name, event))
        except Exception:
            self.records.add("browser_cdp_unavailable")
        return self

    def click_signal(self, source, signal):
        if not isinstance(signal, dict):
            return
        self.records.add("ui_click", page=self.records.ref("p", id(source.get("page"))),
            kind=signal.get("kind") if signal.get("kind") in ("button", "anchor", "preview_close", "epoch") else "other",
            active=signal.get("active") is True, trusted=signal.get("trusted") is True,
            epoch_changed=signal.get("changed") is True, time=number(signal.get("time")))

    def attach_page(self, page):
        if len(self.sessions) >= 8:
            self.records.dropped += 1
            return
        ref = self.records.ref("p", id(page))
        self.records.add("page_observed", page=ref)
        self.listen(page, "close", lambda *_: self.records.add("page_closed", page=ref))
        self.listen(page, "crash", lambda *_: self.records.add("page_crashed", page=ref))
        self.listen(page, "pageerror", lambda error: self.records.add("page_exception", page=ref,
            kind=getattr(error, "name", "") if getattr(error, "name", "") in ("Error", "TypeError", "ReferenceError", "SyntaxError", "RangeError") else "other"))
        self.listen(page, "console", lambda msg: self.records.add("console_error", page=ref) if msg.type == "error" else None)
        self.listen(page, "framenavigated", lambda frame: self.records.add("navigation", page=ref, route=route(frame.url), main=frame == page.main_frame))
        self.listen(page, "download", lambda download: self.records.add("page_download", page=ref,
            capability=self.records.ref("c", urlsplit(download.url).path)))
        try:
            session = self.context.new_cdp_session(page)
            self.sessions.append(session)
            def scoped(event):
                return dict(event, requestId=(ref, event.get("requestId")))
            self.listen(session, "Network.requestWillBeSent", lambda event: self.records.request(scoped(event)))
            self.listen(session, "Network.responseReceived", lambda event: self.records.response(scoped(event)))
            self.listen(session, "Network.responseReceivedExtraInfo", lambda event: self.records.response(scoped(event), extra=True))
            self.listen(session, "Network.loadingFinished", lambda event: self.records.finished(scoped(event)))
            self.listen(session, "Network.loadingFailed", lambda event: self.records.finished(scoped(event), failed=True))
            session.send("Network.enable")
        except Exception:
            self.records.add("page_cdp_unavailable", page=ref)

    def browser_download(self, name, event):
        self.records.add("browser_download_begin" if name.endswith("WillBegin") else "browser_download_progress",
                         download=self.records.ref("d", event.get("guid")),
                         state=event.get("state") if event.get("state") in ("inProgress", "completed", "canceled") else None,
                         received_bytes=number(event.get("receivedBytes")), total_bytes=number(event.get("totalBytes")))

    def interrupt_histograms(self):
        # Optional numeric browser diagnostics; never changes download behavior
        # or consumes UMA deltas used by other sessions. Empty != no failure.
        try:
            result = self.browser_session.send("Browser.getHistograms", {"query": "Download.Interrupt", "delta": False})
            safe = []
            for histogram in result.get("histograms", [])[:16]:
                name = histogram.get("name", "")
                safe.append(dict(ref=self.records.ref("h", name),
                    name=name if name in ("Download.InterruptReason", "Download.InterruptedReason") else "other_interrupt_histogram",
                    buckets=[dict(low=number(b.get("low")), high=number(b.get("high")), count=number(b.get("count")))
                             for b in histogram.get("buckets", [])[:64]]))
            return dict(available=True, histograms=safe)
        except Exception:
            return dict(available=False)

    def checkpoint(self, name):
        self.records.phase = name if name in ("download_requested", "download_finished", "verified_bytes", "preview_close_requested", "test_cleanup") else "other"
        self.records.add("checkpoint")
        # Never wait for a JS execution context after a failed download, crash,
        # or context close. Click signals have already arrived via the binding.
        if name != "download_requested":
            return
        try:
            value = self.page.evaluate("""() => ({hidden:document.getElementById('preview-modal')?.hidden===true,
                pdf:typeof preview!=='undefined' && !!preview.active?.adapter?.doc,
                ready:typeof session!=='undefined' && session.read()?.status==='ready',
                signals:(window.gceDownloadSignals||[])})""")
            signals = [{"kind": s.get("kind") if s.get("kind") in ("button", "anchor", "preview_close", "epoch") else "other",
                        "active": s.get("active") is True, "trusted": s.get("trusted") is True, "time": number(s.get("time"))}
                       for s in value.get("signals", [])[:32] if isinstance(s, dict)]
            self.records.add("ui_checkpoint", hidden=value.get("hidden") is True, pdf=value.get("pdf") is True,
                             session_ready=value.get("ready") is True, signals=signals)
        except Exception:
            self.records.add("ui_checkpoint_unavailable")

    def completed_path(self, download):
        self.records.add("selected_download", capability=self.records.ref("c", urlsplit(download.url).path))
        failure = download.failure()  # Waits for actual completion, like path().
        self.records.add("download_result", failure=failure_kind(failure))
        self.records.add("interrupt_histograms", before=self.histograms_before, after=self.interrupt_histograms())
        self.checkpoint("download_finished")
        self.write()
        if failure is not None:
            raise AssertionError("native PDF download failed: "+failure_kind(failure)+"; see sanitized pdf-download-evidence.json")
        try:
            return download.path()
        except Exception:
            self.records.add("download_path_error")
            self.write()
            raise

    def write(self, server_stopped=False):
        if self.server_stopped and server_stopped:
            return  # Freeze this server generation before the next case starts.
        self.server_stopped |= server_stopped
        if server_stopped:
            self.server_end = self.server_log.stat().st_size
        self.output.parent.mkdir(parents=True, exist_ok=True)
        self.output.write_text(json.dumps(dict(events=self.records.events, dropped=self.records.dropped,
            server_quiescent=self.server_stopped, server_log_truncated=(self.server_end or self.server_log.stat().st_size)-self.offset>128*1024,
            server=self.records.server(self.server_log, self.offset, self.server_end)), indent=2)+"\n")

    def close(self):
        self.checkpoint("test_cleanup")
        for emitter, name, callback in self.listeners:
            emitter.remove_listener(name, callback)
        for session in self.sessions:
            try:
                session.detach()
            except Exception:
                pass  # A closed page/context is already recorded, never retried.
        self.write()
