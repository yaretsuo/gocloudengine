#!/usr/bin/env python3
"""Exercise a disposable Beta 6 or RC1 Compose project over loopback TLS."""
import argparse
import base64
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing
import hashlib
import hmac
import http.client
import json
import math
import os
from pathlib import Path
import secrets
import ssl
import struct
import subprocess
import threading
import time
from urllib.parse import quote, urlsplit
import uuid

MIB = 1 << 20
API = "/api/v1"
BLOCK = hashlib.shake_256(b"GoCloudEngine Beta 6 transfer fixture").digest(MIB)
LEGACY_PASSWORD = "only-for-disposable-beta6-256mib-fixtures"
BOUNDARY = "gce-beta6-bench"


class Samples:
    def __init__(self):
        self.by_operation = defaultdict(list)
        self.lock = threading.Lock()

    def add(self, operation, status, start, size):
        with self.lock:
            self.by_operation[operation].append((status, time.monotonic() - start, size))

    def summary(self):
        with self.lock:
            result = {}
            for name, calls in sorted(self.by_operation.items()):
                durations = sorted(elapsed for _, elapsed, _ in calls)
                statuses = Counter(str(code) for code, *_ in calls)
                mib = sum(size for _, _, size in calls) / MIB
                result[name] = dict(
                    samples=len(calls), status=statuses,
                    **{f"p{q}_ms": round(durations[math.ceil(q / 100 * len(durations)) - 1] * 1000, 3) for q in (50, 95, 99)},
                )
                if mib:
                    result[name]["mib_per_second"] = round(mib / sum(durations), 3)
            return result


class Client:
    def __init__(self, url, ca):
        address = urlsplit(url)
        if address.scheme != "https" or address.hostname not in ("localhost", "127.0.0.1") or address.path:
            raise ValueError("use a dedicated loopback HTTPS fixture URL")
        self.host = address.hostname
        self.port = address.port or 443
        self.context = ssl.create_default_context(cafile=str(ca))
        self.samples = Samples()

    def connect(self):
        return http.client.HTTPSConnection(self.host, self.port, context=self.context, timeout=130)

    def call(self, operation, path, *, method="GET", token=None, value=None, body=None,
             headers=None, status=200, download=False, upload_size=0):
        request_headers = dict(headers or {})
        if token:
            request_headers["Authorization"] = "Bearer " + token
        if value is not None:
            body = json.dumps(value).encode()
            request_headers["Content-Type"] = "application/json"

        started = time.monotonic()
        connection = self.connect()
        try:
            connection.request(method, path, body=body, headers=request_headers)
            with connection.getresponse() as response:
                code = response.status
                if code not in ((status,) if isinstance(status, int) else status):
                    raise AssertionError(f"{operation}: HTTP {code}, expected {status}")
                if download:
                    sha = hashlib.sha256()
                    size = 0
                    while chunk := response.read(256 * 1024):
                        sha.update(chunk)
                        size += len(chunk)
                    result = size, sha.hexdigest()
                else:
                    raw = response.read(2 * MIB + 1)
                    if len(raw) > 2 * MIB:
                        raise AssertionError(f"{operation}: metadata response too large")
                    size = upload_size
                    result = json.loads(raw) if raw.startswith((b"{", b"[")) else raw
        except (OSError, http.client.HTTPException):
            raise RuntimeError(f"{operation}: transport failed") from None
        finally:
            connection.close()
        self.samples.add(operation, code, started, size if code in (200, 201) else 0)
        return code, result

    def json(self, operation, path, **kwargs):
        return self.call(operation, API + path, **kwargs)[1]

    def login(self, account, **kwargs):
        body = {"email": account["email"], "password": account["password"]}
        if account.get("otp"):
            body["totp_code"] = totp(account["otp"])
        return self.json("login", "/auth/login", method="POST", value=body, **kwargs)

    def upload(self, token, name, size, *, pace=0, status=201):
        pre, post = multipart(name)

        def data():
            yield pre
            started = time.monotonic()
            for offset in range(0, size, len(BLOCK)):
                yield BLOCK[:min(size - offset, len(BLOCK))]
                if pace:
                    time.sleep(max(0, started + (offset + len(BLOCK)) / (pace * MIB) - time.monotonic()))
            yield post

        return self.json(
            "upload_1g" if size == 1 << 30 else "upload_small", "/files", method="POST",
            token=token, body=data(), status=status, upload_size=size if size == 1 << 30 else 0,
            headers={"Content-Type": f"multipart/form-data; boundary={BOUNDARY}",
                     "Content-Length": str(len(pre) + size + len(post))},
        )

    def hold_upload(self, token):
        pre, post = multipart("paused.bin")
        connection = self.connect()
        connection.putrequest("POST", API + "/files")
        connection.putheader("Authorization", "Bearer " + token)
        connection.putheader("Content-Type", f"multipart/form-data; boundary={BOUNDARY}")
        connection.putheader("Content-Length", str(len(pre) + 32 * MIB + len(post)))
        connection.endheaders()
        connection.send(pre + BLOCK[:64 * 1024])
        return connection


class ResumableClient(Client):
    def begin(self, token, name, size, status=201):
        return self.json("upload_session", "/upload-sessions", method="POST", token=token,
                         value={"request_id": str(uuid.uuid4()), "name": name, "size": size}, status=status)

    def put_part(self, token, path, offset, length, pace=0):
        def data():
            started = time.monotonic()
            for position in range(0, length, MIB):
                block = BLOCK[:min(MIB, length - position)]
                yield block
                if pace:
                    time.sleep(max(0, started + (position + len(block)) / (pace * MIB) - time.monotonic()))

        return self.json("upload_part", f"{path}/parts/{offset}", method="PUT", token=token, body=data(),
                         headers={"Content-Length": str(length)}, upload_size=length)

    def disconnect_part(self, token, path, offset, length, acknowledged):
        with closing(self.connect()) as connection:
            connection.putrequest("PUT", f"{API}{path}/parts/{offset}")
            connection.putheader("Authorization", "Bearer " + token)
            connection.putheader("Content-Length", str(length))
            connection.endheaders()
            connection.send(BLOCK[:128 * 1024])
        state = self.json("upload_resume", path, token=token)
        if (state["confirmed_bytes"], state["prefix_sha256"]) != (offset, acknowledged["prefix_sha256"]):
            raise AssertionError("an incomplete part changed the confirmed prefix")

    def finish(self, token, path):
        self.json("upload_finalize", path + "/finalize", method="POST", token=token, status=(200, 202))
        deadline = time.monotonic() + 180
        while time.monotonic() < deadline:
            state = self.json("upload_verify", path, token=token)
            if state["state"] == "committed":
                return self.json("upload_metadata", "/files/" + state["file_id"], token=token)
            if state.get("finalize_error") or state["state"] in ("expired", "aborted"):
                raise AssertionError("server failed to verify the upload")
            time.sleep(.25)
        raise TimeoutError("upload finalization timed out")

    def upload(self, token, name, size, *, pace=0):
        started = time.monotonic()
        state = self.begin(token, name, size)
        path = "/upload-sessions/" + state["id"]
        chunk_size = state["chunk_bytes"]
        for offset in range(0, size, chunk_size):
            length = min(chunk_size, size - offset)
            if size == 1 << 30 and pace and offset == 512 * MIB:
                self.disconnect_part(token, path, offset, length, state)
            state = self.put_part(token, path, offset, length, pace)
            if state["confirmed_bytes"] != offset + length:
                raise AssertionError("the server did not confirm the whole part")
        saved = self.finish(token, path)
        self.samples.add("upload_1g" if size == 1 << 30 else "upload_small", 200, started, size)
        return saved


def multipart(name):
    pre = (
        f'--{BOUNDARY}\r\nContent-Disposition: form-data; name="file"; filename="{name}"\r\n'
        "Content-Type: application/octet-stream\r\n\r\n"
    ).encode()
    return pre, f"\r\n--{BOUNDARY}--\r\n".encode()


def totp(secret):
    key = base64.b32decode(secret + "=" * (-len(secret) % 8))
    mac = hmac.digest(key, struct.pack(">Q", int(time.time()) // 30), "sha1")
    offset = mac[-1] & 15
    value = int.from_bytes(mac[offset:offset + 4], "big") & 0x7fffffff
    return f"{value % 1000000:06d}"


def aware_otp(secret):
    if time.time() % 30 > 26:
        time.sleep(31 - time.time() % 30)
    return totp(secret)


def await_next_totp_step():
    time.sleep(31 - time.time() % 30)


def seed_catalog(dc, sql, owner, folder, count):
    keys = sql(f"""
        INSERT INTO folders(owner_id,parent_id,name)
          SELECT '{owner}','{folder}','Folder '||i FROM generate_series(1,1000)i;
        INSERT INTO files(id,owner_id,folder_id,name,size,mime,sha256,storage_key,created_at)
          SELECT k,'{owner}','{folder}',
              CASE WHEN i<=103 THEN 'selective needle ' ELSE 'document ' END || i,
              0,'application/octet-stream',decode('{hashlib.sha256(b"").hexdigest()}','hex'),
              'ab/cd/'||k,now() - i*interval '1 second'
          FROM generate_series(1,{count})i, LATERAL (SELECT md5('{folder}'||i)::uuid k)s
          RETURNING id;
        ANALYZE files;
        ANALYZE folders;
    """)
    subprocess.run(dc + ["run", "--rm", "--no-deps", "-T", "storage-tool", "-ec",
                         'mkdir -p /data/objects/ab/cd; while IFS= read -r key; do : >"/data/objects/ab/cd/$key"; done'],
                   input=keys, check=True)


def prepare(args, client):
    dc = ["docker", "compose", "--env-file", str(args.env_file), "-f", str(args.compose_file)]
    config = json.loads(subprocess.check_output(dc + ["config", "--format", "json"]))
    if not config["name"].startswith(("gce-b6", "gce-rc1-")):
        raise ValueError("prepare requires a disposable gce-b6* or gce-rc1-* Compose project")
    admin = config["services"]["db"]["environment"]["POSTGRES_USER"]

    def sql(statement):
        return subprocess.check_output(dc + ["exec", "-T", "db", "psql", "-U", admin, "-d", "gocloudengine",
                                             "-X", "-qAt", "-v", "ON_ERROR_STOP=1"], input=statement.encode())

    uses_temporary_passwords = int(sql("SELECT version FROM schema_migrations")) >= 16

    def user(label, password):
        email = f"b6-{label}-{secrets.token_hex(4)}@example.invalid"
        initial = secrets.token_hex(24) if uses_temporary_passwords else password
        subprocess.run(dc + ["run", "--rm", "--no-deps", "-T", "app", "user", "create", "--email", email,
                             "--password-stdin", "--quota-bytes", str(12 << 30)],
                       input=(initial + "\n").encode(), check=True)
        if uses_temporary_passwords:
            client.json("password_complete", "/auth/password/complete", method="POST",
                        value={"email": email, "temporary_password": initial, "new_password": password})
        return {"email": email, "password": password}

    primary = user("owner", secrets.token_hex(24))
    other = user("second", secrets.token_hex(24))
    legacy = None
    if args.legacy_hash:
        legacy = user("legacy", LEGACY_PASSWORD)
        phc = args.legacy_hash.read_text().strip()
        if not phc.startswith("$argon2id$v=19$m=262144,") or any(c not in "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789$/=,+" for c in phc):
            raise ValueError("expected fixture Argon2id PHC for 256 MiB")
        sql(f"UPDATE users SET password_hash='{phc}' WHERE email='{legacy['email']}';")

    token = client.login(primary)["access_token"]
    owner = uuid.UUID(client.json("me", "/me", token=token)["id"])
    folder = uuid.UUID(client.json("folder_create", "/folders", method="POST",
                                   token=token, value={"name": "Large directory"}, status=201)["id"])
    seed_catalog(dc, sql, owner, folder, 30000)
    permanent = client.upload(token, "download-1g.bin", 1 << 30)
    temporary = client.upload(token, "trash-cycle.bin", 32768)
    expired = uuid.UUID(client.upload(token, "expire-by-janitor.bin", 1024)["id"])
    share = client.json("share_create", f"/files/{permanent['id']}/shares", method="POST", token=token,
                        value={"expires_in_seconds": 86400}, status=201)
    client.json("trash_delete", f"/files/{expired}", method="DELETE", token=token, status=204)
    operation = uuid.uuid4()
    sql(f"""
        UPDATE files SET deleted_at=now()-interval '30 days' WHERE id='{expired}';
        INSERT INTO upload_operations(id,owner_id,file_id,storage_key,name,created_at,updated_at,expires_at)
          VALUES('{operation}','{owner}','{uuid.uuid4()}','ab/cd/{uuid.uuid4()}','expired-fixture',
                 now()-interval '2 days',now()-interval '2 days',now()-interval '1 day');
    """)
    primary["otp"] = client.json("otp_setup", "/auth/otp/setup", method="POST", token=token,
                                 value={"password": primary["password"]})["otp_secret"]
    client.json("otp_confirm", "/auth/otp/confirm", method="POST", token=token,
                value={"code": aware_otp(primary["otp"])})
    fixture = dict(primary=primary, second=other, legacy=legacy, folder=str(folder), permanent=permanent,
                   temporary=temporary["id"], share_path=urlsplit(share["url"]).path,
                   expired=str(expired), operation=str(operation))
    fd = os.open(args.fixture, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    with os.fdopen(fd, "w") as out:
        json.dump(fixture, out)
    print(json.dumps({"prepare": "ok", "samples": client.samples.summary()}), flush=True)


def rotate(client, pair):
    return client.json("refresh", "/auth/refresh", method="POST", value={"refresh_token": pair["refresh_token"]})


def download(client, fixture, token):
    permanent = fixture["permanent"]
    path = f"{API}/files/{permanent['id']}/content"
    _, result = client.call("download_1g", path, token=token, download=True)
    if result != (1 << 30, permanent["sha256"]):
        raise AssertionError("download byte count or SHA-256 mismatch")


def work(client, fixture, token):
    folder, temporary = fixture["folder"], fixture["temporary"]
    path = f"/files?folder_id={folder}&limit=100"
    page = client.json("listing", path, token=token)
    cursor = quote(page["next_cursor"], safe="")
    for _ in range(2):
        second = client.json("listing_next", path + "&cursor=" + cursor, token=token)
        if len(second["items"]) != 100:
            raise AssertionError("listing continuation incomplete")
    client.json("folders", f"/folders?parent_id={folder}&limit=200", token=token)
    for term in ("needle", "document", "x"):
        search = f"/search?limit=50&q={term}"
        page = client.json("search_" + term, search, token=token)
        if page.get("next_cursor"):
            client.json("search_next_" + term, search + "&cursor=" + quote(page["next_cursor"], safe=""), token=token)
    client.call("share_range", fixture["share_path"], headers={"Range": "bytes=0-65535"}, status=206, download=True)
    client.json("trash_delete", f"/files/{temporary}", method="DELETE", token=token, status=204)
    client.json("trash_list", "/trash?limit=50", token=token)
    client.json("trash_restore", f"/trash/file/{temporary}/restore", method="POST", token=token, value={}, status=204)


def load(args, client, fixture):
    await_next_totp_step()
    started = time.monotonic()
    stop = started + args.seconds
    next_login = next_wave = started
    pair = None
    second = client.login(fixture["second"])
    transfers = []
    with ThreadPoolExecutor(max_workers=2) as pool:
        while time.monotonic() < stop:
            now = time.monotonic()
            if now >= next_login:
                if pair:
                    client.json("logout", "/auth/logout", method="POST",
                                value={"refresh_token": pair["refresh_token"]}, status=204)
                pair = client.login(fixture["primary"])
                next_login = now + 60
            pair = rotate(client, pair)
            second = rotate(client, second)
            access = pair["access_token"]
            if transfers and all(job.done() for job in transfers):
                check_transfer(transfers[0].result())
                transfers[1].result()
                transfers = []
            if not transfers and now >= next_wave:
                next_wave = now + args.wave_seconds
                transfers = [
                    pool.submit(client.upload, second["access_token"], f"wave-{uuid.uuid4().hex}.bin", 1 << 30, pace=args.upload_mib_s),
                    pool.submit(download, client, fixture, access),
                ]
            work(client, fixture, access)
            time.sleep(min(10, max(0, stop - time.monotonic())))
        if transfers:
            check_transfer(transfers[0].result())
            transfers[1].result()
    print(json.dumps({"seconds": time.monotonic() - started, "samples": client.samples.summary()}), flush=True)


def check_transfer(saved):
    # Recompute the fixture hash independently of the server.
    sha = hashlib.sha256()
    for _ in range(1024):
        sha.update(BLOCK)
    if saved["size"] != 1 << 30 or saved["sha256"] != sha.hexdigest():
        raise AssertionError("upload byte count or SHA-256 mismatch")


def peak(args, client, fixture):
    await_next_totp_step()
    primary = client.login(fixture["primary"])["access_token"]
    second = client.login(fixture["second"])["access_token"]
    if args.chunked:
        peak_sessions(args, client, primary, second)
    else:
        peak_multipart(args, client, primary, second)

    if not args.staging_only:
        if fixture["legacy"] is None:
            raise ValueError("peak requires the 256 MiB PHC fixture")
        time.sleep(62)  # Refill the login IP bucket before testing the separate Argon2 queue.
        barrier = threading.Barrier(5)

        def contender():
            barrier.wait(timeout=5)
            return client.login(fixture["legacy"], status=(200, 503))

        with ThreadPoolExecutor(max_workers=6) as pool:
            jobs = [pool.submit(contender) for _ in range(5)]
            transfer = pool.submit(download, client, fixture, primary)
            results = [job.result() for job in jobs]
            transfer.result()
        if not any("access_token" in result for result in results):
            raise AssertionError("256 MiB PHC login did not succeed")
        if not any(result.get("error", {}).get("code") == "resource_argon_queue" for result in results):
            raise AssertionError("Argon2 queue saturation did not reject excess work")

    time.sleep(2)
    client.call("ready", "/readyz")
    client.upload(primary, "admitted-after-peak.bin", 1024)
    print(json.dumps({"peak": "ok", "staging_only": args.staging_only, "samples": client.samples.summary()}), flush=True)


def peak_multipart(args, client, primary, second):
    first = client.hold_upload(primary)
    other = None
    try:
        time.sleep(1)
        if args.staging_only:
            result = client.upload(second, "no-staging.bin", 64, status=503)
            expect_resource(result, "staging")
        else:
            expect_resource(client.upload(primary, "same-owner.bin", 64, status=503), "uploads_user")
            other = client.hold_upload(second)
            time.sleep(1)
            expect_resource(client.upload(primary, "over-global.bin", 64, status=503), "uploads_global")
    finally:
        first.close()
        if other:
            other.close()


def peak_sessions(args, client, primary, second):
    path = "/upload-sessions/"
    first = client.begin(primary, "paused-first.bin", 1 << 30)
    other = None
    try:
        if args.staging_only:
            expect_resource(client.begin(second, "no-staging.bin", 64, status=503), "staging")
        else:
            expect_resource(client.begin(primary, "same-owner.bin", 64, status=503), "uploads_user")
            other = client.begin(second, "paused-second.bin", 1 << 30)
            expect_resource(client.begin(primary, "over-global.bin", 64, status=503), "uploads_global")
            with ThreadPoolExecutor(max_workers=2) as pool:
                parts = [pool.submit(client.put_part, token, path + state["id"], 0, state["chunk_bytes"], 16)
                         for token, state in ((primary, first), (second, other))]
                assert [part.result()["confirmed_bytes"] for part in parts] == [first["chunk_bytes"], other["chunk_bytes"]]
    finally:
        client.json("upload_cancel", path + first["id"], method="DELETE", token=primary)
        if other:
            client.json("upload_cancel", path + other["id"], method="DELETE", token=second)
    if args.staging_only:
        time.sleep(6)  # Allow the lightweight reconciler to reclaim the cancelled reservation.


def expect_resource(data, reason):
    if data["error"]["code"] != "resource_" + reason:
        raise AssertionError(f"expected resource_{reason}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", required=True)
    parser.add_argument("--ca", type=Path, required=True)
    parser.add_argument("--fixture", type=Path, required=True)
    parser.add_argument("--chunked", action="store_true", help="use upload sessions with interrupted parts")
    modes = parser.add_subparsers(dest="mode", required=True)
    setup = modes.add_parser("prepare")
    setup.add_argument("--env-file", type=Path, required=True)
    setup.add_argument("--compose-file", type=Path, required=True)
    setup.add_argument("--legacy-hash", type=Path)
    run = modes.add_parser("run")
    run.add_argument("--seconds", type=int, default=3600)
    run.add_argument("--wave-seconds", type=int, default=600)
    run.add_argument("--upload-mib-s", type=float, default=32)
    burst = modes.add_parser("peak")
    burst.add_argument("--staging-only", action="store_true")
    args = parser.parse_args()
    client = (ResumableClient if args.chunked else Client)(args.url, args.ca)
    if args.mode == "prepare":
        if args.fixture.exists():
            parser.error("fixture already exists")
        prepare(args, client)
    else:
        fixture = json.loads(args.fixture.read_text())
        if args.mode == "run":
            if min(args.seconds, args.wave_seconds, args.upload_mib_s) <= 0:
                parser.error("duration and upload pace must be positive")
            load(args, client, fixture)
        else:
            peak(args, client, fixture)


if __name__ == "__main__":
    main()
