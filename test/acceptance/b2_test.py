"""Socket-free backup verification and rendered Compose contract checks."""
import csv
import hashlib
import importlib.util
import io
import ipaddress
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import Mock

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("backup", ROOT / "scripts/backup.py")
backup = importlib.util.module_from_spec(spec)
spec.loader.exec_module(backup)


class BackupVerification(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.key = "ab/cd/12345678-1234-1234-1234-123456789abc"
        self.body = b"durable blob\x00\xff"
        self.sha = hashlib.sha256(self.body).hexdigest()
        self.files = [dict(id="file", owner_id="owner", storage_key=self.key, size=str(len(self.body)),
                           sha256=self.sha, upload_operation_id="committed")]
        self.journal = [dict(id="committed", owner_id="owner", file_id="file", storage_key=self.key,
                             state="committed", size=str(len(self.body)), sha256="\\x" + self.sha),
                        dict(id="pending", owner_id="owner", file_id="pending-file", storage_key="pending-key",
                             state="pending", size="", sha256=""),
                        dict(id="aborted", owner_id="owner", file_id="aborted-file", storage_key="aborted-key",
                             state="aborted", size="", sha256="")]
        self.archive()
        self.write_rows()
        (self.root / "database.dump").write_bytes(b"stand-in dump for artifact verification")
        self.seal()

    def archive(self, body=None, name=None, extra=None):
        with tarfile.open(self.root / "storage.tar", "w") as archive:
            for path, data in [(name or "objects/" + self.key, self.body if body is None else body),
                               ("objects/.tmp/uploads/pending/attempt", b"partial bytes")]:
                info = tarfile.TarInfo(path)
                info.size = len(data)
                archive.addfile(info, io.BytesIO(data))
            if extra:
                archive.addfile(extra)

    def write_rows(self):
        for name, values in (("files.csv", self.files), ("journal.csv", self.journal)):
            with (self.root / name).open("w", newline="") as out:
                writer = csv.DictWriter(out, fieldnames=values[0].keys())
                writer.writeheader()
                writer.writerows(values)

    def seal(self, version=None):
        manifest = {"format": 1, "sha256": {}}
        if version is not None:
            manifest.update(format=2, schema_version=version)
        for name in backup.ARTIFACTS:
            manifest["sha256"][name] = hashlib.sha256((self.root / name).read_bytes()).hexdigest()
        (self.root / "manifest.json").write_text(json.dumps(manifest))

    def test_verifies_metadata_blob_sha_and_keeps_pending_staging(self):
        hashes = backup.verify(self.root)
        self.assertEqual(hashes["objects/" + self.key], (len(self.body), self.sha))
        self.assertIn("objects/.tmp/uploads/pending/attempt", hashes)
        self.assertEqual(len(list(backup.rows(self.root / "journal.csv"))), 3)

    def test_versions_and_replacement_identity(self):
        for op in self.journal:
            op.update(session_request_id="", replace_file_id="")
        key = "ef/ab/12345678-1234-1234-1234-123456789abc"
        self.files[0].update(file_id="file", current_version_id="v2", archived_at="2026-01-01")
        self.files.append(dict(self.files[0], id="v2", storage_key=key, archived_at="", upload_operation_id="replacement"))
        self.journal.append(dict(self.journal[0], id="replacement", storage_key=key, file_id="v2", replace_file_id="file"))
        with tarfile.open(self.root / "storage.tar", "a") as archive:
            obj = tarfile.TarInfo("objects/" + key)
            obj.size = len(self.body)
            archive.addfile(obj, io.BytesIO(self.body))
        self.write_rows()
        for version in (21, 22, 23):
            self.seal(version)
            backup.verify(self.root)
        self.journal[-1]["replace_file_id"] = "foreign"
        self.write_rows()
        self.seal(22)
        with self.assertRaisesRegex(ValueError, "invariant"):
            backup.verify(self.root)
        self.journal[-1]["replace_file_id"] = "file"
        self.write_rows()
        self.archive(name="objects/" + key)
        self.seal(21)
        with self.assertRaisesRegex(ValueError, "missing/corrupt blob"):
            backup.verify(self.root)

    def test_key_invalidation_precedes_runtime_grants(self):
        for op in self.journal:
            op.update(session_request_id="", replace_file_id="", api_key_id="")
        self.files[0].update(file_id="file", current_version_id="file", archived_at="")
        self.write_rows()
        self.seal(23)
        deployment = Mock(spec=backup.Deployment)
        deployment.storage.return_value = b""
        deployment.restored_storage_hashes.return_value = backup.verify(self.root)
        steps = []

        def sql(query):
            if query == backup.VERSIONS_SQL:
                return (self.root / "files.csv").read_bytes()
            if query == backup.JOURNAL_SQL:
                steps.append("original journal")
                return (self.root / "journal.csv").read_bytes()
            if "schema_migrations" in query:
                return b"23:false"
            if "personal_api_keys" in query:
                self.assertIn("revocation_reason='restore'", query)
                self.assertIn("DELETE FROM public.personal_api_keys", query)
                self.assertIn("TRUNCATE public.refresh_tokens", query)
                steps.append("invalidate")
            return b"0"

        deployment.sql.side_effect = sql
        deployment.compose.side_effect = lambda *args: steps.append(args[-1])
        backup.restore(deployment, self.root)
        self.assertEqual(steps, ["db", "db-bootstrap", "version", "original journal",
                                 "invalidate", "db-bootstrap", "fsck"])

    def test_corrupt_dump(self):
        (self.root / "database.dump").write_bytes(b"damaged")
        with self.assertRaisesRegex(ValueError, "artifact SHA-256"):
            backup.verify(self.root)

    def test_blob_hash_detects_corruption_even_with_valid_archive_checksum(self):
        self.archive(body=b"damaged blob")
        self.seal()
        with self.assertRaisesRegex(ValueError, "missing/corrupt blob"):
            backup.verify(self.root)

    def test_missing_blob(self):
        self.archive(name="objects/unrelated")
        self.seal()
        with self.assertRaisesRegex(ValueError, "missing/corrupt blob"):
            backup.verify(self.root)

    def test_metadata_journal_mismatch(self):
        self.journal[0]["state"] = "aborted"
        self.write_rows()
        self.seal()
        with self.assertRaisesRegex(ValueError, "invariant"):
            backup.verify(self.root)

    def test_missing_operation_referenced_by_file(self):
        self.journal.pop(0)
        self.write_rows()
        self.seal()
        with self.assertRaisesRegex(ValueError, "invariant"):
            backup.verify(self.root)

    def test_archive_path_escape(self):
        self.archive(name="../../outside")
        self.seal()
        with self.assertRaisesRegex(ValueError, "unsafe archive path"):
            backup.verify(self.root)

    def test_archive_symlink_rejected(self):
        extra = tarfile.TarInfo("escape")
        extra.type = tarfile.SYMTYPE
        extra.linkname = "/etc"
        self.archive(extra=extra)
        self.seal()
        with self.assertRaisesRegex(ValueError, "unsupported archive entry"):
            backup.verify(self.root)

    def test_legitimate_publication_hardlink_preserved(self):
        extra = tarfile.TarInfo("objects/.tmp/linked-at-crash")
        extra.type = tarfile.LNKTYPE
        extra.linkname = "objects/" + self.key
        self.archive(extra=extra)
        self.seal()
        hashes = backup.verify(self.root)
        self.assertEqual(hashes[extra.name], hashes[extra.linkname])

    def test_resumable_prefix_is_verified_in_supported_schemas(self):
        operation = "01234567-1234-1234-1234-123456789abc"
        key = "ef/ab/" + operation
        chunk = 1 << 20
        body = b"x" * chunk
        stage_name = f"objects/.tmp/uploads/{operation}/{key.replace('/', '_')}/{operation}"
        prefix = hashlib.sha256(bytes(32) + hashlib.sha256(body).digest()).hexdigest()
        for row in self.journal:
            row.update(session_request_id="", confirmed_bytes="", declared_size="", chunk_bytes="", prefix_sha256="")
        self.journal[1].update(id=operation, storage_key=key, session_request_id=operation,
                               confirmed_bytes=chunk, declared_size=chunk + 9,
                               chunk_bytes=chunk, prefix_sha256="\\x" + prefix)
        self.write_rows()

        for version in (15, 16, 19, 20):
            with self.subTest(version=version):
                for payload in (body, b"y" + body[1:]):
                    self.archive()
                    with tarfile.open(self.root / "storage.tar", "a") as archive:
                        stage = tarfile.TarInfo(stage_name)
                        stage.size = len(payload)
                        archive.addfile(stage, io.BytesIO(payload))
                    self.seal(version)
                    if payload == body:
                        hashes = backup.verify(self.root)
                        self.assertEqual(hashes[stage_name], (len(body), hashlib.sha256(body).hexdigest()))
                    else:
                        with self.assertRaisesRegex(ValueError, "invalid confirmed upload prefix"):
                            backup.verify(self.root)


@unittest.skipUnless(shutil.which("docker"), "Docker Compose CLI unavailable")
class ComposeContracts(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.env = dict(os.environ)
        self.env.update(VERSION="b2-test", PROD_SECRETS_DIR=str(self.root), TLS_PEM_FILE=str(self.root / "tls.pem"),
                        PUBLIC_BASE_URL="https://localhost", UPLOAD_JOURNAL_MAX_BYTES="1073741824",
                        PGDATA_VOLUME="b2-test-pg", FILES_VOLUME="b2-test-files",
                        POSTGRES_USER="contract_test", POSTGRES_PASSWORD="contract_test_only", POSTGRES_DB="contract_test")
        (self.root / "empty.env").touch()
        # --env-file controls interpolation; service env_file is a separate,
        # required file. Resolve it in the isolated project, never the user's .env.
        (self.root / ".env").write_text("JWT_SECRET=contract-fixture-only-not-a-real-secret\n")

    def config(self, filename):
        result = subprocess.run(["docker", "compose", "--env-file", str(self.root / "empty.env"), "-f",
                                 str(ROOT / filename), "--project-directory", str(self.root), "config", "--format", "json"], env=self.env,
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=30, check=False)
        if result.returncode:
            # Inputs are fixture-owned. Show the actual CLI error, never the
            # rendered config (which may contain environment credentials).
            print(f"Compose config {filename} failed ({result.returncode}): {result.stderr}")
            result.check_returncode()
        return json.loads(result.stdout)

    def test_only_tls_ingress_is_published_and_networks_are_isolated(self):
        config = self.config("docker-compose.prod.yml")
        services = config["services"]
        self.assertEqual([name for name, service in services.items() if service.get("ports")], ["proxy"])
        self.assertEqual(services["proxy"]["ports"][0]["target"], 8443)
        self.assertEqual(set(services["db"]["networks"]), {"database"})
        self.assertNotIn("database", services["proxy"]["networks"])
        self.assertTrue(config["networks"]["ingress"]["internal"])
        self.assertTrue(config["networks"]["database"]["internal"])
        pool = config["networks"]["ingress"]["ipam"]["config"][0]
        proxy = ipaddress.ip_address(services["proxy"]["networks"]["ingress"]["ipv4_address"])
        self.assertIn(proxy, ipaddress.ip_network(pool["subnet"]))
        self.assertNotIn(proxy, ipaddress.ip_network(pool["ip_range"]))
        for service in services.values():
            self.assertTrue(service["read_only"])
            self.assertIn("ALL", service["cap_drop"])
            self.assertGreater(int(service["mem_limit"]), 0)
            self.assertGreater(service["pids_limit"], 0)
            self.assertGreater(float(service["cpus"]), 0)
        self.assertIn("--ready", services["app"]["healthcheck"]["test"])
        self.assertEqual({secret["source"] for secret in services["app"]["secrets"]}, {"runtime_dsn", "jwt_secret"})
        self.assertEqual({secret["source"] for secret in services["migrate"]["secrets"]}, {"migration_dsn"})

    def test_required_production_secrets_fail_closed(self):
        self.env.pop("PROD_SECRETS_DIR")
        with self.assertRaises(subprocess.CalledProcessError):
            self.config("docker-compose.prod.yml")

    def test_lightweight_runtime_has_no_tcp_ingress_or_swap_budget(self):
        self.env.update(APP_IMAGE="gocloudengine:v0.1.0-beta.6", TLS_PROXY_UID="2000",
                        INGRESS_DIR=str(self.root / "ingress"))
        config = self.config("docker-compose.lightweight.yml")
        services = config["services"]
        self.assertEqual({name for name, service in services.items()
                          if service.get("restart") == "unless-stopped"}, {"app", "db"})
        self.assertTrue(config["networks"]["database"]["internal"])
        for service in services.values():
            self.assertNotIn("ports", service)
            self.assertNotIn("build", service)
            self.assertEqual(service["mem_limit"], service["memswap_limit"])
        self.assertTrue(all(volume["external"] for volume in config["volumes"].values()))
        app = services["app"]
        self.assertEqual(app["environment"]["TRUSTED_PROXY_UID"], "2000")
        self.assertEqual(app["environment"]["APP_UNIX_SOCKET"], "/run/gce/backend.sock")
        self.assertFalse(app["volumes"][1]["bind"]["create_host_path"])

    def test_web_port_and_origin(self):
        self.env.update(GCE_APP_IMAGE="gocloudengine:b2-test", GCE_DB_IMAGE="gocloudengine-db:b2-test")
        for key in ("PUBLIC_BASE_URL", "GCE_PORT", "GCE_PUBLIC_URL"):
            self.env.pop(key, None)
        for port, origin in (("", ""), ("8080", ""), ("19123", ""),
                             ("18473", "http://127.0.0.1:19000"), ("19123", "https://cloud.example.org")):
            self.env.update(GCE_PORT=port, GCE_PUBLIC_URL=origin)
            published = port or "18473"
            for filename in ("docker-compose.yml", "deploy/oci/compose.yaml"):
                with self.subTest(profile=filename, port=port, origin=origin):
                    services = self.config(filename)["services"]
                    app = services["app"]
                    binding, = app["ports"]
                    self.assertEqual(binding["target"], 8080)
                    self.assertEqual(binding["host_ip"], "127.0.0.1")
                    self.assertEqual(binding["published"], published)
                    self.assertEqual(app["environment"]["PUBLIC_BASE_URL"],
                                     origin or f"http://127.0.0.1:{published}")
                    if filename == "docker-compose.yml":
                        self.assertEqual(services["db"]["ports"][0]["host_ip"], "127.0.0.1")

    def test_dev_service_env_file_remains_required(self):
        (self.root / ".env").unlink()
        with self.assertRaises(subprocess.CalledProcessError) as failed:
            self.config("docker-compose.yml")
        self.assertIn(".env", failed.exception.stderr)
        self.assertIn("not found", failed.exception.stderr)

    def test_audit_retention_reaches_runtime_in_all_profiles(self):
        self.env.update(GCE_APP_IMAGE="gocloudengine:b2-test", GCE_DB_IMAGE="gocloudengine-db:b2-test")
        self.env.update(APP_IMAGE="gocloudengine:b2-test", TLS_PROXY_UID="2000",
                        INGRESS_DIR=str(self.root / "ingress"))
        self.env.pop("AUDIT_RETENTION", None)
        dev_env = self.root / ".env"
        dev_env.write_text(dev_env.read_text() + "AUDIT_RETENTION=48h\n")
        dev_app = self.config("docker-compose.yml")["services"]["app"]
        self.assertEqual(dev_app["environment"]["AUDIT_RETENTION"], "48h")
        for filename in ("docker-compose.prod.yml", "docker-compose.lightweight.yml", "deploy/oci/compose.yaml"):
            with self.subTest(profile=filename):
                app = self.config(filename)["services"]["app"]
                self.assertEqual(app["environment"]["AUDIT_RETENTION"], "2160h")
                self.env["AUDIT_RETENTION"] = "48h"
                try:
                    app = self.config(filename)["services"]["app"]
                    self.assertEqual(app["environment"]["AUDIT_RETENTION"], "48h")
                finally:
                    del self.env["AUDIT_RETENTION"]


if __name__ == "__main__":
    unittest.main()
