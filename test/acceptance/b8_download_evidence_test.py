"""Synthetic diagnostics regressions, never a substitute for Chromium E2E."""
import base64
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock

from b8_download_evidence import DownloadEvidence, LIMIT, Records, access_expiry, failure_kind, route


class DownloadDiagnostics(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="gce-download-evidence-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.log = self.root/"backend.log"
        self.log.touch()
        self.output = self.root/"evidence.json"
        self.ticket = "A"*43
        self.refresh = "private-refresh-token"
        payload = base64.urlsafe_b64encode(json.dumps({"exp": 2000000000, "sub": "private-email@example.invalid"}).encode()).decode().rstrip("=")
        self.access = "header."+payload+".signature"
        self.url = "http://127.0.0.1/dl/file/"+self.ticket

    def evidence(self):
        page = Mock()
        page.evaluate.return_value = {"hidden": False, "pdf": True, "ready": True, "signals": []}
        return DownloadEvidence(Mock(), Mock(), page, self.log, self.output)

    def test_download_event_followed_by_canceled_is_failure_not_success(self):
        evidence = self.evidence()
        download = Mock(url=self.url)
        download.failure.return_value = "canceled"
        with self.assertRaisesRegex(AssertionError, "native PDF download failed: canceled"):
            evidence.completed_path(download)
        download.path.assert_not_called()
        evidence.page.evaluate.assert_not_called()  # Failed navigation may have no JS context.
        data = json.loads(self.output.read_text())
        self.assertIn({"failure": "canceled"}, [{"failure": e["failure"]} for e in data["events"] if e["event"] == "download_result"])
        self.assertNotIn(self.ticket, self.output.read_text())

    def test_success_waits_for_completion_and_returns_real_path(self):
        evidence = self.evidence()
        download = Mock(url=self.url)
        download.failure.return_value = None
        download.path.return_value = "/test/actual-artifact"
        self.assertEqual(evidence.completed_path(download), "/test/actual-artifact")
        self.assertLess(download.mock_calls.index(unittest.mock.call.failure()), download.mock_calls.index(unittest.mock.call.path()))

    def test_redaction_status_replay_expiry_and_server_completion(self):
        records = Records()
        records.request({"requestId": "issue", "wallTime": 1999999999.5,
            "request": {"url": "http://local/api/v1/files/file/download-ticket", "method": "POST",
                        "headers": {"Authorization": "Bearer "+self.access}, "postData": self.refresh}})
        for key, query, status in (("first", "", 200), ("replay", "?jwt="+self.access, 404)):
            records.request({"requestId": key, "request": {"url": self.url+query, "method": "GET", "headers": {}}})
            records.response({"requestId": key, "response": {"status": status, "headers": {
                "Content-Type": "application/pdf", "Content-Disposition": 'attachment; filename="'+self.refresh+'"',
                "X-Request-ID": self.ticket, "Content-Length": "123", "Set-Cookie": self.refresh}}})
        self.log.write_text(json.dumps(dict(msg="request", route="/dl/{id}/{ticket}", request_id=self.ticket,
            status=200, bytes=123, duration_ms=4, level="INFO", user_id=self.refresh, error=self.access))+"\n"+
            json.dumps(dict(msg=self.access, error=self.refresh, level="ERROR"))+"\n")
        server = records.server(self.log, 0)
        serialized = json.dumps({"events": records.events, "server": server})
        for private in (self.ticket, self.refresh, self.access, "private-email@example.invalid"):
            self.assertNotIn(private, serialized)
        native = [e for e in records.events if e["event"] == "http_request" and e["route"] == "native"]
        self.assertEqual(native[0]["capability"], native[1]["capability"], "same ticket is recognizable without its value")
        self.assertEqual(records.events[0]["access_expiry_unix_ms"], 2000000000000)
        self.assertTrue(server[0]["request_completed"])
        self.assertTrue(server[1]["server_error"])
        response = next(e for e in records.events if e["event"] == "http_response")
        self.assertEqual(response["server_request"], server[0]["server_request"])

    def test_extra_status_before_request_is_retained_without_headers(self):
        records = Records()
        records.response({"requestId": "q", "statusCode": 404, "headers": {"X-Request-ID": self.refresh}}, extra=True)
        records.request({"requestId": "q", "request": {"url": self.url, "method": "GET"}})
        self.assertEqual(records.events[-1]["status"], 404)
        self.assertTrue(records.events[-1]["extra_preceded_request"])
        self.assertNotIn(self.refresh, json.dumps(records.events))

    def test_server_generation_freezes_after_joined_shutdown(self):
        evidence = self.evidence()
        self.log.write_text(json.dumps(dict(msg="request", route="/dl/{id}/{ticket}", status=200, bytes=123))+"\n")
        evidence.write(server_stopped=True)
        first = self.output.read_text()
        with self.log.open("a") as log:
            log.write(json.dumps(dict(msg="request", route="/dl/{id}/{ticket}", status=404))+"\n")
        evidence.write(server_stopped=True)
        self.assertEqual(self.output.read_text(), first, "later test process logs must not pollute PDF evidence")
        self.assertTrue(json.loads(first)["server_quiescent"])

    def test_lifecycle_exception_and_browser_version_fields_do_not_echo_messages(self):
        evidence = self.evidence()
        evidence.browser.version = "156.0.8078.4"
        browser_cdp = Mock()
        browser_cdp.send.return_value = {"arguments": ["/private/chrome-headless-shell"]}
        evidence.browser.new_browser_cdp_session.return_value = browser_cdp
        evidence.start()
        callbacks = {name: callback for _, name, callback in evidence.listeners}
        callbacks["pageerror"](Mock(name="private", message=self.access))
        callbacks["framenavigated"](Mock(url="chrome-extension://pdf/index.html?token="+self.ticket))
        callbacks["close"]()
        next(callback for emitter, name, callback in evidence.listeners if emitter is evidence.context and name == "close")()
        next(callback for emitter, name, callback in evidence.listeners if emitter is evidence.browser and name == "disconnected")()
        evidence.write()
        serialized = self.output.read_text()
        self.assertNotIn(self.ticket, serialized)
        self.assertNotIn(self.access, serialized)
        self.assertIn("headless_shell", serialized)
        self.assertIn("page_closed", serialized)
        self.assertIn("context_closed", serialized)
        self.assertIn("browser_disconnected", serialized)
        self.assertIn("browser_extension", serialized)

    def test_bounds_and_unknown_failure_are_explicit(self):
        records = Records()
        for _ in range(LIMIT+5):
            records.add("test")
        self.assertEqual(len(records.events), LIMIT)
        self.assertEqual(records.dropped, 5)
        self.assertEqual(failure_kind("net::ERR_ABORTED"), "ERR_ABORTED")
        self.assertEqual(failure_kind("net::ERR_"+self.ticket), "other_error")
        self.assertIsNone(access_expiry({"Authorization": "Bearer invalid"}))
        self.assertEqual(route("http://local/unknown?token="+self.access), "other")

    def test_optional_interrupt_histograms_do_not_echo_unknown_names(self):
        evidence = self.evidence()
        evidence.browser_session = Mock()
        evidence.browser_session.send.return_value = {"histograms": [
            {"name": self.ticket, "buckets": [{"low": 40, "high": 41, "count": 1, "private": self.access}]}]}
        result = evidence.interrupt_histograms()
        self.assertTrue(result["available"])
        self.assertEqual(result["histograms"][0]["buckets"], [{"low": 40, "high": 41, "count": 1}])
        self.assertNotIn(self.ticket, json.dumps(result))
        self.assertNotIn(self.access, json.dumps(result))
        evidence.browser_session.send.side_effect = RuntimeError(self.refresh)
        self.assertEqual(evidence.interrupt_histograms(), {"available": False})

    def test_click_binding_only_records_allowed_values(self):
        evidence = self.evidence()
        evidence.click_signal({"page": evidence.page}, {"kind": self.ticket, "active": True,
            "trusted": False, "time": 12.5, "url": self.url, "jwt": self.access, "refresh": self.refresh})
        evidence.write()
        serialized = self.output.read_text()
        for private in (self.ticket, self.access, self.refresh, self.url):
            self.assertNotIn(private, serialized)
        self.assertEqual(evidence.records.events[-1]["kind"], "other")


if __name__ == "__main__":
    unittest.main(verbosity=2)
