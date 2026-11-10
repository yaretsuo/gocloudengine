"""Linux-only cancellation fixture: real Go upstream, one prefix then a barrier.

Never logs HTTP paths/headers; native paths contain bearer capabilities.
The barrier is released by browser TCP disconnect, not by a timed sleep.
"""
import ctypes
from dataclasses import dataclass, field
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import select
import socket
import struct
import sys
import threading
import time
from urllib.parse import urlsplit

PREFIX_BYTES = 64*1024
BARRIER_TIMEOUT = 20  # Below B1's unchanged 30s write-idle budget.
IN_OPEN, IN_CLOSE_NOWRITE = 0x20, 0x10


class ReaderWatch:
    """Watch the test blob inode; install after seeding/hashing has closed it."""
    def __init__(self, path):
        libc = ctypes.CDLL(None, use_errno=True)
        libc.inotify_init1.argtypes = [ctypes.c_int]
        libc.inotify_init1.restype = ctypes.c_int
        libc.inotify_add_watch.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_uint32]
        libc.inotify_add_watch.restype = ctypes.c_int
        self.fd = libc.inotify_init1(os.O_NONBLOCK | os.O_CLOEXEC)
        if self.fd < 0:
            raise OSError(ctypes.get_errno(), "inotify_init1 failed")
        self.wd = libc.inotify_add_watch(self.fd, os.fsencode(path), IN_OPEN | IN_CLOSE_NOWRITE)
        if self.wd < 0:
            self.close()
            raise OSError(ctypes.get_errno(), "inotify_add_watch failed")
        self.opens = self.closes = 0

    def close(self):
        if self.fd >= 0:
            os.close(self.fd)
            self.fd = -1

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()

    def drain(self):
        while True:
            try:
                events = os.read(self.fd, 4096)
            except BlockingIOError:
                return
            offset = 0
            while offset < len(events):
                wd, mask, _, length = struct.unpack_from("iIII", events, offset)
                offset += 16+length
                if mask & (0x4000 | 0x8000) or wd != self.wd:
                    raise RuntimeError("reader inotify watch lost events or was removed")
                self.opens += bool(mask & IN_OPEN)
                self.closes += bool(mask & IN_CLOSE_NOWRITE)

    def wait_closed(self, timeout=5, count=1):
        end = time.monotonic()+timeout
        while True:
            self.drain()
            if self.closes >= count:
                return
            remaining = end-time.monotonic()
            if remaining <= 0 or not select.select([self.fd], [], [], remaining)[0]:
                raise RuntimeError("Go storage reader did not emit IN_CLOSE_NOWRITE after cancellation")


def reader_positions(pid, path):
    """Identify real Go file descriptors by device+inode, not pathname guesses."""
    target = path.stat()
    found = []
    for entry in Path(f"/proc/{pid}/fd").iterdir():
        try:
            info = entry.stat()
            if (info.st_dev, info.st_ino) != (target.st_dev, target.st_ino):
                continue
            lines = Path(f"/proc/{pid}/fdinfo/{entry.name}").read_text().splitlines()
            position = next(int(line.split()[1]) for line in lines if line.startswith("pos:"))
            found.append({"fd": int(entry.name), "position": position})
        except FileNotFoundError:
            continue  # A descriptor closed during the snapshot.
    return found


@dataclass
class Transfer:
    started: threading.Event = field(default_factory=threading.Event)
    cancelled: threading.Event = field(default_factory=threading.Event)
    finished: threading.Event = field(default_factory=threading.Event)
    error: Exception | None = None
    forwarded: int = 0
    before: list = field(default_factory=list)
    at_cancel: list = field(default_factory=list)
    requests: int = 0
    upstream_status: int | None = None
    request_started: float = field(default_factory=time.monotonic)
    cancel_elapsed: float | None = None

    def diagnostic(self):
        return {"active_barrier": self.started.is_set(), "browser_disconnected": self.cancelled.is_set(),
                "upstream_closed": self.finished.is_set(), "forwarded_bytes": self.forwarded,
                "native_requests": self.requests, "upstream_status": self.upstream_status,
                "cancel_elapsed_seconds": self.cancel_elapsed,
                "error_type": type(self.error).__name__ if self.error else None}


def active_reader(probe, size):
    snapshot = probe()
    if len(snapshot) != 1 or not 0 < snapshot[0]["position"] < size:
        raise RuntimeError("fixture did not retain exactly one active Go reader before EOF")
    return snapshot


def hold_native(response, writer, client, transfer, probe, size, close_upstream):
    """Own the upstream until a verified client disconnect; errors never pass."""
    try:
        prefix = response.read(PREFIX_BYTES)
        if len(prefix) != PREFIX_BYTES or len(prefix) >= size:
            raise RuntimeError("native response reached EOF before the cancellation barrier")
        writer.write(prefix)
        writer.flush()
        transfer.forwarded = len(prefix)
        transfer.before = active_reader(probe, size)
        transfer.started.set()
        if not select.select([client], [], [], BARRIER_TIMEOUT)[0]:
            raise RuntimeError("browser did not disconnect at the cancellation barrier")
        try:
            extra = client.recv(1)
        except ConnectionResetError:
            extra = b""
        if extra:
            raise RuntimeError("unexpected client data at the cancellation barrier")
        transfer.cancelled.set()
        transfer.cancel_elapsed = time.monotonic()-transfer.request_started
        # Snapshot BEFORE closing upstream: cleanup itself cannot manufacture
        # evidence that cancellation happened while the Go reader was active.
        transfer.at_cancel = active_reader(probe, size)
    except Exception as error:
        transfer.error = error
    finally:
        try:
            close_upstream()
        except Exception as error:
            transfer.error = error
        transfer.finished.set()


class CancellationProxy:
    """Trusted test-only reverse proxy; auth/API/attachment headers are real."""
    def __init__(self, upstream, file_id, probe, size):
        target = urlsplit(upstream)
        if target.scheme != "http" or target.hostname != "127.0.0.1":
            raise ValueError("cancellation proxy requires a local isolated HTTP backend")
        self.transfer = Transfer()
        fixture = self
        hop = {"connection", "proxy-connection", "proxy-authorization", "keep-alive", "transfer-encoding", "te", "trailer", "upgrade", "host"}

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *_):
                pass  # Never log capability URLs, auth headers or request bodies.

            def forward(self):
                native = self.command == "GET" and urlsplit(self.path).path.startswith("/dl/"+file_id+"/")
                if native:
                    fixture.transfer.request_started = time.monotonic()
                connection = http.client.HTTPConnection(target.hostname, target.port, timeout=10)
                response = None
                closed = False

                def close():
                    nonlocal closed
                    if closed:
                        return
                    closed = True
                    try:
                        if response is not None:
                            response.close()
                    finally:
                        connection.close()

                try:
                    if self.headers.get("Transfer-Encoding"):
                        raise RuntimeError("test proxy does not accept chunked request bodies")
                    length = int(self.headers.get("Content-Length", "0"))
                    if not 0 <= length <= 64*1024:
                        raise RuntimeError("test proxy request body exceeds its bound")
                    body = self.rfile.read(length) if length else None
                    headers = {key: value for key, value in self.headers.items() if key.lower() not in hop}
                    headers["Connection"] = "close"
                    connection.connect()
                    # Bound the receiving window before issuing the request.
                    if native:
                        connection.sock.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 16*1024)
                    connection.request(self.command, self.path, body=body, headers=headers)
                    response = connection.getresponse()
                    if native:
                        fixture.transfer.requests += 1
                        fixture.transfer.upstream_status = response.status
                        if fixture.transfer.requests != 1 or response.status != 200 or response.getheader("Content-Length") != str(size):
                            raise RuntimeError("unexpected native response at cancellation fixture")
                    self.send_response(response.status)
                    for key, value in response.getheaders():
                        if key.lower() not in hop:
                            self.send_header(key, value)
                    self.send_header("Connection", "close")
                    self.end_headers()
                    self.close_connection = True
                    if native:
                        hold_native(response, self.wfile, self.connection, fixture.transfer, probe, size, close)
                    elif self.command != "HEAD":
                        while chunk := response.read(64*1024):
                            self.wfile.write(chunk)
                except Exception as error:
                    if native:
                        fixture.transfer.error = error
                    # Terminate an invalid fixture exchange without logging secrets.
                    self.close_connection = True
                finally:
                    close()
                    if native:
                        fixture.transfer.finished.set()

            do_GET = do_HEAD = do_POST = forward

            def setup(self):
                super().setup()
                self.connection.settimeout(25)
                with fixture.lock:
                    fixture.clients.add(self.connection)
                    fixture.workers.add(threading.current_thread())

            def finish(self):
                try:
                    super().finish()
                finally:
                    with fixture.lock:
                        fixture.clients.discard(self.connection)
                        fixture.workers.discard(threading.current_thread())

        self.lock = threading.Lock()
        self.clients = set()
        self.workers = set()
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_port}"

    def __enter__(self):
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        return self

    def __exit__(self, exc_type, *_):
        # On a failed assertion, unblock the test barrier as cleanup only.
        # Assertions about client cancellation always run BEFORE this teardown.
        if exc_type is not None:
            print("B8 cancellation fixture: "+json.dumps(self.transfer.diagnostic()), file=sys.stderr, flush=True)
        self.server.shutdown()
        with self.lock:
            clients = list(self.clients)
            workers = list(self.workers)
        for client in clients:
            try:
                client.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass
        self.server.server_close()
        self.thread.join(timeout=5)
        if self.thread.is_alive():
            raise RuntimeError("cancellation proxy did not stop")
        end = time.monotonic()+12  # Upstream socket timeout is 10s.
        for worker in workers:
            worker.join(timeout=max(0, end-time.monotonic()))
        if any(worker.is_alive() for worker in workers):
            raise RuntimeError("cancellation proxy handlers did not stop")
