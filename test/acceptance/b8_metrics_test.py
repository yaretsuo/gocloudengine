"""Metrics identity/error regressions; no Chromium, Docker or real sessions."""
from pathlib import Path
import tempfile
import threading
import unittest
from unittest.mock import Mock, patch

from b8_metrics import NativeMetrics, browser_pid, chromium_identity, launch_metrics_chromium, profile_directory


class MetricsIdentity(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="gce-metrics-test-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.profile = self.root/"profile with spaces"
        self.profile.mkdir()
        (self.profile/"Local State").write_text("{}")

    def browser(self, *, processes=None, arguments=None):
        cdp = Mock()
        reports = {
            "SystemInfo.getProcessInfo": {"processInfo": processes if processes is not None else [
                {"type": "renderer", "id": 7}, {"type": "browser", "id": 42}, {"type": "GPU", "id": 8}]},
            "Browser.getBrowserCommandLine": {"arguments": arguments if arguments is not None else [
                "/usr/lib/chromium/chromium", "--enable-automation", "--user-data-dir="+str(self.profile)]},
        }
        cdp.send.side_effect = reports.__getitem__
        browser = Mock(version="test-only")
        browser.new_browser_cdp_session.return_value = cdp
        return browser, cdp

    def test_rewritten_proc_title_does_not_need_to_be_reparsed(self):
        # Linux Chromium setproctitle combines argv into one space-delimited
        # title. The old NUL split + startswith loses the user-data-dir flag.
        flattened = ("/usr/lib/chromium/chromium --enable-automation --user-data-dir="+
                     str(self.profile)).encode()+b"\0"
        self.assertFalse(any(arg.startswith(b"--user-data-dir=") for arg in flattened.split(b"\0")))
        browser, cdp = self.browser()
        with patch.object(Path, "read_bytes", return_value=flattened) as proc_read, patch("b8_metrics.tree_rss", return_value=4096):
            metrics = NativeMetrics(browser, Mock(), self.root/"downloads")
        self.assertEqual(metrics.pid, 42)
        self.assertEqual(metrics.roots[0], self.profile.resolve())
        self.assertEqual(metrics.base_rss, 4096)
        proc_read.assert_not_called()
        cdp.send.assert_any_call("Browser.getBrowserCommandLine")
        cdp.detach.assert_called_once()

    def test_root_selection_is_independent_of_inventory_order(self):
        processes = [{"type": "renderer", "id": 7}, {"type": "browser", "id": 42}, {"type": "GPU", "id": 8}]
        for order in (processes, processes[::-1], processes[1:]+processes[:1]):
            with self.subTest(order=[p["type"] for p in order]):
                browser, cdp = self.browser(processes=order)
                self.assertEqual(chromium_identity(browser), (42, self.profile.resolve()))
                cdp.detach.assert_called_once()

    def test_invalid_or_ambiguous_browser_pid_is_rejected(self):
        for processes in ([], [{"type": "renderer", "id": 42}],
                          [{"type": "browser", "id": 1}, {"type": "browser", "id": 2}]):
            with self.subTest(processes=processes):
                with self.assertRaisesRegex(RuntimeError, "exactly one"):
                    browser_pid(processes)
        for pid in (None, 0, -1, True, "42", 42.5, float("inf")):
            with self.subTest(pid=pid), self.assertRaisesRegex(RuntimeError, "PID is invalid"):
                browser_pid([{"type": "browser", "id": pid}])
        self.assertEqual(browser_pid([{"type": "browser", "id": 42.0}]), 42)

    def test_structured_profile_switch_forms_preserve_spaces(self):
        for args in (["chrome", "--user-data-dir="+str(self.profile)],
                     ["chrome", "--user-data-dir", str(self.profile)]):
            with self.subTest(args=args):
                self.assertEqual(profile_directory(args), self.profile.resolve())

    def test_missing_empty_or_duplicate_profile_switch_fails_closed(self):
        cases = [[], ["chrome", "--enable-automation"], ["chrome", "--user-data-dir"],
                 ["chrome", "--user-data-dir="], ["chrome", "--user-data-dir", ""],
                 ["chrome", "--user-data-dir=relative"],
                 ["chrome", "--user-data-dir="+str(self.profile), "--user-data-dir="+str(self.profile)]]
        for arguments in cases:
            with self.subTest(arguments=arguments):
                browser, cdp = self.browser(arguments=arguments)
                with self.assertRaises(RuntimeError):
                    chromium_identity(browser)
                cdp.detach.assert_called_once()

    def test_missing_empty_file_or_root_profile_is_rejected(self):
        empty = self.root/"empty"
        empty.mkdir()
        for path in (self.root/"absent", empty, self.profile/"Local State", Path("/")):
            with self.subTest(path=path), self.assertRaises(RuntimeError):
                profile_directory(["chrome", "--user-data-dir="+str(path)])

    def test_cdp_failure_is_not_replaced_by_a_fallback(self):
        browser, cdp = self.browser()
        cdp.send.side_effect = RuntimeError("CDP unavailable")
        with self.assertRaisesRegex(RuntimeError, "CDP unavailable"):
            chromium_identity(browser)
        cdp.detach.assert_called_once()

    def test_command_line_cdp_requires_explicit_automation(self):
        browser, cdp = self.browser()
        report = cdp.send.side_effect

        def guarded_send(method):
            if method == "Browser.getBrowserCommandLine":
                raise RuntimeError("Command line not returned because --enable-automation not set.")
            return report(method)

        cdp.send.side_effect = guarded_send
        with self.assertRaisesRegex(RuntimeError, "enable-automation not set"):
            chromium_identity(browser)
        cdp.detach.assert_called_once()

    def test_launcher_satisfies_cdp_automation_requirement(self):
        for executable in (None, "/usr/bin/chromium"):
            with self.subTest(executable=executable):
                browser, cdp = self.browser()
                report = cdp.send.side_effect
                launched = {}

                def launch(**options):
                    launched.update(options)
                    return browser

                def guarded_send(method):
                    if method == "Browser.getBrowserCommandLine" and "--enable-automation" not in launched.get("args", []):
                        raise RuntimeError("Command line not returned because --enable-automation not set.")
                    return report(method)

                browser_type = Mock()
                browser_type.launch.side_effect = launch
                cdp.send.side_effect = guarded_send
                result = launch_metrics_chromium(browser_type, self.root/"downloads", executable)
                self.assertEqual(chromium_identity(result), (42, self.profile.resolve()))
                self.assertTrue(launched["headless"])
                self.assertEqual(launched["downloads_path"], str(self.root/"downloads"))
                self.assertEqual(launched.get("executable_path"), executable)
                cdp.detach.assert_called_once()

    def test_zero_rss_is_not_a_successful_baseline(self):
        browser, _ = self.browser()
        with patch("b8_metrics.tree_rss", return_value=0), self.assertRaisesRegex(RuntimeError, "RSS is unavailable"):
            NativeMetrics(browser, Mock(), self.root/"downloads")

    def test_sampler_failure_or_zero_rss_cannot_use_stale_peak(self):
        for failure in (OSError("injected sampler failure"), 0):
            browser, _ = self.browser()
            page = Mock()
            with patch("b8_metrics.tree_rss", return_value=4096):
                metrics = NativeMetrics(browser, page, self.root/"downloads")
            metrics.thread = Mock()
            metrics.thread.is_alive.return_value = False
            metrics.stop.set()  # One bounded iteration, even if a guard regresses.
            response = {"side_effect": failure} if isinstance(failure, Exception) else {"return_value": failure}
            with patch("b8_metrics.tree_rss", **response):
                metrics.sample()
            self.assertIsNotNone(metrics.error)
            with self.assertRaisesRegex(RuntimeError, "measurements incomplete"):
                metrics.__exit__()
            page.evaluate.assert_not_called()

    def test_final_sample_requires_live_rss(self):
        browser, _ = self.browser()
        with patch("b8_metrics.tree_rss", return_value=4096):
            metrics = NativeMetrics(browser, Mock(), self.root/"downloads")
        metrics.thread = threading.Thread(target=lambda: None)
        metrics.thread.start()
        with patch("b8_metrics.tree_rss", return_value=0), self.assertRaisesRegex(RuntimeError, "RSS is unavailable"):
            metrics.__exit__()


if __name__ == "__main__":
    unittest.main(verbosity=2)
