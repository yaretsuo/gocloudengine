"""Cancellation barrier/unit filesystem proofs; browser E2E is separate."""
import io
from email.message import Message
import os
from pathlib import Path
import sys
import tempfile
import threading
import unittest
from unittest.mock import Mock, patch

from b8_cancel import CancellationProxy, PREFIX_BYTES, ReaderWatch, Transfer, hold_native, reader_positions


class CancellationBarrier(unittest.TestCase):
    def test_proxy_preserves_real_headers_and_only_gates_the_selected_native_get(self):
        file_id = "00000000-0000-0000-0000-000000000001"
        for native in (False, True):
            with self.subTest(native=native), patch("b8_cancel.ThreadingHTTPServer") as server_type:
                server_type.return_value.server_port = 1234
                proxy = CancellationProxy("http://127.0.0.1:5555", file_id, Mock(), 8*PREFIX_BYTES)
                handler_type = server_type.call_args.args[1]
                handler = handler_type.__new__(handler_type)
                handler.command = "GET" if native else "POST"
                handler.path = "/dl/"+file_id+"/test-only" if native else "/api/v1/auth/refresh"
                handler.headers = Message()
                handler.headers["Host"] = "127.0.0.1:1234"
                handler.headers["Authorization"] = "Bearer fixture-only"
                handler.headers["Content-Length"] = "2"
                handler.headers["Content-Type"] = "application/json"
                handler.rfile, handler.wfile = io.BytesIO(b"{}"), io.BytesIO()
                handler.connection = Mock()
                handler.send_response, handler.send_header, handler.end_headers = Mock(), Mock(), Mock()
                response = Mock(wraps=io.BytesIO(b"response"))
                response.status = 200
                headers = {"Content-Length": str(8*PREFIX_BYTES) if native else "8", "Cache-Control": "no-store",
                           "Content-Type": "application/octet-stream", "Content-Disposition": 'attachment; filename="large.bin"'}
                response.getheader = Mock(side_effect=headers.get)
                response.getheaders = Mock(return_value=list(headers.items()))

                def gated(*args):
                    args[-1]()  # Fixture's idempotent upstream close.

                with patch("b8_cancel.http.client.HTTPConnection") as connection_type, patch("b8_cancel.hold_native", side_effect=gated) as gate:
                    connection = connection_type.return_value
                    connection.getresponse.return_value = response
                    handler.forward()
                forwarded = connection.request.call_args.kwargs["headers"]
                self.assertEqual(forwarded["Authorization"], "Bearer fixture-only")
                self.assertEqual(forwarded["Connection"], "close")
                self.assertNotIn("Host", forwarded)
                self.assertEqual(connection.request.call_args.kwargs["body"], b"{}")
                for key, value in headers.items():
                    handler.send_header.assert_any_call(key, value)
                connection.close.assert_called_once()
                response.close.assert_called_once()
                if native:
                    gate.assert_called_once()
                    connection.sock.setsockopt.assert_called_once()
                    self.assertTrue(proxy.transfer.finished.is_set())
                    self.assertIsNone(proxy.transfer.error)
                else:
                    gate.assert_not_called()
                    connection.sock.setsockopt.assert_not_called()
                    self.assertEqual(handler.wfile.getvalue(), b"response")

    def fixture(self):
        response = io.BytesIO(b"x"*(8*PREFIX_BYTES))
        writer, client, transfer, close = io.BytesIO(), Mock(), Transfer(), Mock()
        client.recv.return_value = b""
        probe = Mock(return_value=[{"fd": 7, "position": 2*PREFIX_BYTES}])
        return response, writer, client, transfer, close, probe

    def test_barrier_requires_disconnect_and_probes_reader_before_upstream_close(self):
        response, writer, client, transfer, close, probe = self.fixture()
        cancel = threading.Event()

        def readable(*_):
            return ([client], [], []) if cancel.wait(2) else ([], [], [])

        def cleanup():
            self.assertTrue(transfer.cancelled.is_set())
            self.assertEqual(probe.call_count, 2)
            response.close()

        close.side_effect = cleanup
        with patch("b8_cancel.select.select", side_effect=readable):
            worker = threading.Thread(target=hold_native, args=(response, writer, client, transfer, probe, 8*PREFIX_BYTES, close), daemon=True)
            worker.start()
            try:
                self.assertTrue(transfer.started.wait(1))
                self.assertFalse(transfer.finished.is_set(), "cannot finish before cancellation")
                self.assertEqual(writer.getvalue(), b"x"*PREFIX_BYTES)
            finally:
                cancel.set()
                worker.join(timeout=3)
        self.assertFalse(worker.is_alive())
        self.assertIsNone(transfer.error)
        self.assertTrue(transfer.cancelled.is_set())
        self.assertTrue(transfer.finished.is_set())
        self.assertEqual(transfer.forwarded, PREFIX_BYTES)
        self.assertEqual(len(writer.getvalue()), PREFIX_BYTES, "never forward the rest after cancel")
        self.assertEqual(transfer.at_cancel, transfer.before)
        close.assert_called_once()

    def test_timeout_cleanup_is_not_evidence_of_browser_cancellation(self):
        response, writer, client, transfer, close, probe = self.fixture()
        with patch("b8_cancel.select.select", return_value=([], [], [])):
            hold_native(response, writer, client, transfer, probe, 8*PREFIX_BYTES, close)
        self.assertTrue(transfer.finished.is_set())
        self.assertFalse(transfer.cancelled.is_set())
        self.assertIsNotNone(transfer.error)
        self.assertIn("did not disconnect", str(transfer.error))
        close.assert_called_once()

    def test_eof_before_barrier_cannot_pass(self):
        _, writer, client, transfer, close, probe = self.fixture()
        hold_native(io.BytesIO(b"short"), writer, client, transfer, probe, 8*PREFIX_BYTES, close)
        self.assertIsNotNone(transfer.error)
        self.assertFalse(transfer.started.is_set())
        self.assertFalse(transfer.cancelled.is_set())
        self.assertEqual(transfer.forwarded, 0)
        probe.assert_not_called()
        close.assert_called_once()

    def test_reader_closed_or_at_eof_before_cancel_cannot_pass(self):
        for snapshot in ([], [{"fd": 7, "position": 8*PREFIX_BYTES}]):
            response, writer, client, transfer, close, probe = self.fixture()
            probe.side_effect = [[{"fd": 7, "position": 2*PREFIX_BYTES}], snapshot]
            with patch("b8_cancel.select.select", return_value=([client], [], [])):
                hold_native(response, writer, client, transfer, probe, 8*PREFIX_BYTES, close)
            self.assertTrue(transfer.cancelled.is_set())
            self.assertIsNotNone(transfer.error, "a client disconnect alone cannot prove active cancellation")
            close.assert_called_once()


@unittest.skipUnless(sys.platform.startswith("linux"), "Linux inotify and /proc are required")
class ReaderEvidence(unittest.TestCase):
    def test_prior_close_cannot_prove_active_reader_cleanup(self):
        with tempfile.TemporaryDirectory(prefix="gce-cancel-unit-") as root:
            path = Path(root)/"blob"
            path.write_bytes(b"payload")
            with ReaderWatch(path) as watch:
                with path.open("rb"):
                    pass  # A completed HEAD, for example.
                watch.wait_closed(timeout=1)
                with path.open("rb"):
                    with self.assertRaisesRegex(RuntimeError, "did not emit"):
                        watch.wait_closed(timeout=0, count=2)
                watch.wait_closed(timeout=1, count=2)
                self.assertEqual((watch.opens, watch.closes), (2, 2))

    def test_actual_inode_close_and_descriptor_release(self):
        with tempfile.TemporaryDirectory(prefix="gce-cancel-unit-") as root:
            path = Path(root)/"blob"
            path.write_bytes(b"partial-read")
            with ReaderWatch(path) as watch:
                with path.open("rb") as reader:
                    reader.read(1)
                    snapshot = reader_positions(os.getpid(), path)
                    self.assertEqual(len(snapshot), 1)
                    self.assertGreater(snapshot[0]["position"], 0)
                    watch.drain()
                    self.assertEqual((watch.opens, watch.closes), (1, 0))
                    with self.assertRaisesRegex(RuntimeError, "did not emit"):
                        watch.wait_closed(timeout=0)
                watch.wait_closed(timeout=1)
                self.assertEqual((watch.opens, watch.closes), (1, 1))
                self.assertEqual(reader_positions(os.getpid(), path), [])


if __name__ == "__main__":
    unittest.main(verbosity=2)
