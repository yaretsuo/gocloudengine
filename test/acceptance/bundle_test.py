"""Offline release kit contracts. Compose config does not need a daemon."""
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/ci"))
import bundle
import compose_release as release
import release_oci as oci


class InstallationKit(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.version = "v2.3.4-rc.7"
        self.revision = bundle.git("rev-parse", "HEAD")

    def config(self, path, **variables):
        command = ["docker", "compose", "--env-file", "/dev/null", "-f", str(path),
                   "--profile", "ops", "config", "--format", "json"]
        return json.loads(subprocess.check_output(command, cwd=self.root, stderr=subprocess.PIPE,
                                                 env={"PATH": os.environ["PATH"], **variables}))

    def test_explicit_version_required(self):
        with self.assertRaises(subprocess.CalledProcessError):
            self.config(ROOT / release.COMPOSE)
        for tag in ("", "latest", "v", "v1.2", "v1.2.3\n", "../other", "x:latest", "a" * 130):
            with self.subTest(tag=tag), self.assertRaises(ValueError):
                release.references(tag, release.REPOSITORY)

    def test_reject_stale_template(self):
        with self.assertRaises(ValueError):
            release.render("image: ghcr.io/example/cloud:v0.0.1", self.version, release.REPOSITORY)

    def test_release_kit(self):
        for version in (self.version, "v1.0.0", "v1.0.1", "dry-run-" + self.revision):
            with self.subTest(version=version):
                output = self.root / version
                output.mkdir()
                archive = bundle.installation(version, release.REPOSITORY, self.revision, output)
                bundle.checksums(output)
                lines = (output / "SHA256SUMS").read_text().splitlines()
                self.assertEqual(lines, [hashlib.sha256(p.read_bytes()).hexdigest() + "  " + p.name
                                         for p in (output / "compose.yaml", archive)])
                kit = output / "gocloudengine"
                with tarfile.open(archive) as tar:
                    self.assertCountEqual(tar.getnames(), ["gocloudengine/" + n for n in bundle.KIT_FILES])
                    self.assertTrue(all(m.isfile() for m in tar))
                    tar.extractall(output, filter="data")
                for name in ("scripts/backup.py", "scripts/prod-secrets.py", "scripts/ci/compose_release.py",
                             "deploy/postgres/roles.sh", "deploy/postgres/roles.sql", "deploy/postgres/lightweight.conf",
                             "docs/RC1_ACCEPTANCE.md", "docs/INSTALL.md", "docs/DOCKER_DEPLOYMENT.md", "docs/UPGRADE.md"):
                    self.assertTrue((kit / name).is_file(), name)
                for doc in kit.rglob("*.md"):
                    for link in re.findall(r"\]\(([^)\s]+)\)", doc.read_text()):
                        if ":" not in link and not link.startswith("#"):
                            target = (doc.parent / link.split("#")[0]).resolve()
                            self.assertTrue(target.is_relative_to(kit) and target.is_file(), (doc.name, link))
                for profile in ("production", "lightweight"):
                    sample = (kit / f"deploy/{profile}.env.example").read_text().splitlines()
                    self.assertIn(f"APP_IMAGE=gocloudengine:{version}", sample)
                    if profile == "production":
                        self.assertIn("VERSION=" + version, sample)
                packaged = kit / release.COMPOSE
                self.assertEqual(packaged.read_bytes(), (output / "compose.yaml").read_bytes())
                self.assertIn("${GCE_PUBLIC_URL:-", packaged.read_text())
                app = "ghcr.io/yaretsuo/gocloudengine:" + version
                db = "ghcr.io/yaretsuo/gocloudengine-db:" + version
                canonical = self.config(ROOT / release.COMPOSE, GCE_APP_IMAGE=app, GCE_DB_IMAGE=db)
                actual = self.config(packaged)
                self.assertEqual(actual, canonical)
                for name, service in actual["services"].items():
                    self.assertEqual(service["image"], app if name in ("app", "secrets-init", "setup-token", "bootstrap-gateway") else db)
                    self.assertTrue(service["read_only"])
                    self.assertIn("ALL", service["cap_drop"])
                    self.assertIn("no-new-privileges:true", service["security_opt"])
                services = actual["services"]
                self.assertEqual(services["app"]["ports"][0]["host_ip"], "127.0.0.1")
                self.assertFalse(services["db"].get("ports"))
                self.assertTrue(actual["networks"]["database"]["internal"])
                self.assertEqual(services["app"]["user"], "65532:65532")
                self.assertEqual(services["db"]["user"], "70:70")
                gateway = services["bootstrap-gateway"]
                self.assertEqual(gateway["network_mode"], "host")
                self.assertFalse(gateway.get("cap_add"))
                self.assertEqual(len(gateway["volumes"]), 1)
                self.assertEqual(gateway["volumes"][0]["source"], "bootstrap-socket")
                self.assertTrue(gateway["volumes"][0]["read_only"])
                self.assertEqual(gateway["healthcheck"]["test"], ["CMD", "/app", "bootstrap-healthcheck"])
                for key in ("BOOTSTRAP_MODE", "BOOTSTRAP_PORT", "PUBLIC_BASE_URL", "TRUST_PROXY"):
                    self.assertEqual(gateway["environment"][key], services["app"]["environment"][key])
                self.assertEqual(gateway["environment"]["BOOTSTRAP_MODE"], "auto")

    def test_pinned_oci_stack_layer_contract(self):
        version = "v1.0.1"
        pins = ("sha256:" + "1" * 64, "sha256:" + "2" * 64)
        source = release.render((ROOT / release.COMPOSE).read_text(), version, release.REPOSITORY).encode()
        expected = oci.pinned_compose(source, version, pins)
        path = self.root / "compose.yaml"
        path.write_bytes(expected)
        model = oci.compose_model(path, version, pins)
        release.verify(model, version, release.REPOSITORY, pins)

        config = b"{}"
        def descriptor(kind, data):
            return {"mediaType": kind, "digest": oci.sha(data), "size": len(data)}
        layer = descriptor(oci.COMPOSE_LAYER, expected)
        layer["annotations"] = {"com.docker.compose.file": "compose.yaml"}
        doc = {"schemaVersion": 2, "mediaType": oci.OCI_MANIFEST, "artifactType": oci.COMPOSE_TYPE,
               "config": descriptor("application/vnd.oci.empty.v1+json", config), "layers": [layer]}
        registry = oci.Registry.__new__(oci.Registry)

        def fetch_blob(repo, entry, output):
            output.write_bytes(config if entry["digest"] == oci.sha(config) else expected)

        raw = json.dumps(doc).encode()
        with patch.object(registry, "top", return_value=raw), patch.object(registry, "blob", side_effect=fetch_blob):
            stack = registry.stack("ghcr.io/yaretsuo/gocloudengine-stack", "stage-1-1", oci.sha(raw),
                                   expected, version, pins)
            self.assertEqual(stack["services"], {name: service["image"] for name, service in model["services"].items()})
            # Same ten roles but a changed resource limit is still rejected.
            wrong = expected.replace(b"352m", b"512m")
            self.assertNotEqual(wrong, expected)
            with self.assertRaises(ValueError):
                registry.stack("ghcr.io/yaretsuo/gocloudengine-stack", "stage-1-1", oci.sha(raw),
                               wrong, version, pins)

    def test_pins_and_role_mapping(self):
        pins = ("sha256:" + "1" * 64, "sha256:" + "2" * 64)
        app, db = release.references(self.version, "example/cloud")
        raw = self.config(ROOT / release.COMPOSE, GCE_APP_IMAGE=app, GCE_DB_IMAGE=db)
        with self.assertRaises(ValueError):
            release.verify(raw, "v9.9.9", "example/cloud")
        with self.assertRaises(ValueError):
            release.verify(raw, self.version, "example/cloud", pins)
        pinned = self.config(ROOT / release.COMPOSE, GCE_APP_IMAGE=app + "@" + pins[0], GCE_DB_IMAGE=db + "@" + pins[1])
        release.verify(pinned, self.version, "example/cloud", pins)
        with self.assertRaises(ValueError):
            release.verify(pinned, self.version, "example/cloud", pins[::-1])
        services = pinned["services"]
        services["migrate"]["image"], services["app"]["image"] = services["app"]["image"], services["migrate"]["image"]
        with self.assertRaises(ValueError):
            release.verify(pinned, self.version, "example/cloud", pins)
