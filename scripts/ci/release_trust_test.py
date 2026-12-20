"""Release trust regressions. Real Cosign with an ephemeral, offline test CA.

Production verification has no test trust-root or transparency bypass option.
Only this module redirects the Cosign subprocess to the local test CA.
"""
import base64
import copy
from contextlib import redirect_stdout
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import shutil
import zipfile
import unittest
from unittest.mock import patch, Mock

import release_trust as trust
import release_oci as oci
from bundle import KIT_FILES
from compose_release import COMPOSE, REPOSITORY, render, references
from tools import ROOT, install

REL = trust.Release("v1.0.1", "1" * 40, 42, 1)


def obj(value):
    return json.dumps(value, sort_keys=True).encode()


def add_file(archive, name, data):
    entry = tarfile.TarInfo(name)
    entry.size = len(data)
    archive.addfile(entry, io.BytesIO(data))


def desc(media_type, content):
    return {"mediaType": media_type, "digest": oci.sha(content), "size": len(content)}


def image_archive(path, role, release, docker_save=True):
    layers = []
    for name, data in (("app", b"fixture application"), ("role", role.encode())):
        layer = io.BytesIO()
        with tarfile.open(fileobj=layer, mode="w") as archive:
            add_file(archive, name, data)
        layer_bytes = layer.getvalue()
        layers.append((desc(oci.TAR, layer_bytes), layer_bytes))
    layer_descriptors = [descriptor for descriptor, _ in layers]
    config = obj({
        "architecture": "amd64", "os": "linux",
        "rootfs": {"type": "layers", "diff_ids": [layer["digest"] for layer in layer_descriptors]},
        "config": {"Labels": {"org.opencontainers.image.source": "https://github.com/" + REPOSITORY,
                              "org.opencontainers.image.version": release.version,
                              "org.opencontainers.image.revision": release.revision},
                   "User": "65532:65532" if role == "app" else "70:70"},
    })
    config_descriptor = desc("application/vnd.oci.image.config.v1+json", config)
    manifest = obj({"schemaVersion": 2, "mediaType": oci.OCI_MANIFEST,
                    "config": config_descriptor, "layers": layer_descriptors})
    manifest_descriptor = desc(oci.OCI_MANIFEST, manifest)
    tag = "gocloudengine:" + release.version if role == "app" else references(release.version, REPOSITORY)[1]
    with tarfile.open(path, "w:gz" if path.name.endswith(".gz") else "w") as archive:
        legacy = {"Config": oci.blob_name(config_descriptor["digest"]),
                  "Layers": [oci.blob_name(layer["digest"]) for layer in layer_descriptors], "RepoTags": [tag]}
        if docker_save:
            # Docker 29.9.3 classic image store shape from failed run 50525667506.
            for name in ("blobs", "blobs/sha256"):
                entry = tarfile.TarInfo(name)
                entry.type = tarfile.DIRTYPE
                archive.addfile(entry)
            repository, version = tag.rsplit(":", 1)
            manifest_descriptor["annotations"] = {
                "io.containerd.image.name": "docker.io/library/" + tag if role == "app" else tag,
                "org.opencontainers.image.ref.name": version,
            }
            legacy["LayerSources"] = {layer["digest"]: layer for layer in layer_descriptors}
        add_file(archive, "oci-layout", obj({"imageLayoutVersion": "1.0.0"}))
        add_file(archive, "index.json", obj({"schemaVersion": 2, "mediaType": oci.OCI_INDEX,
                                             "manifests": [manifest_descriptor]}))
        add_file(archive, "manifest.json", obj([legacy]))
        for descriptor, data in [(manifest_descriptor, manifest), (config_descriptor, config), *layers]:
            add_file(archive, oci.blob_name(descriptor["digest"]), data)
        if docker_save:
            add_file(archive, "repositories", obj({repository: {version: layer_descriptors[-1]["digest"][7:]}}))
    return oci.archive_image(path, tag)


class TestCA:
    def __init__(self, path):
        self.path = path
        self.cosign = str(install("cosign"))
        self.env = {"PATH": os.environ["PATH"], "HOME": str(path),
                    "COSIGN_PASSWORD": "ephemeral-synthetic-fixture"}
        self.run(self.cosign, "signing-config", "create", "--out", "config.json")
        self.run(self.cosign, "generate-key-pair", "--output-key-prefix", "fixture")
        self.run("openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
                 "-nodes", "-days", "1", "-subj", "/CN=Release test CA", "-keyout", "ca.key", "-out", "ca.pem",
                 "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign,cRLSign")
        self.run(self.cosign, "trusted-root", "create",
                 "--fulcio=url=https://invalid.example,certificate-chain=ca.pem", "--out", "root.json")

    def run(self, *args, cwd=None):
        return subprocess.run(args, cwd=cwd or self.path, env=self.env, check=True,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60)

    def issue(self, workflow=trust.BUILD_WORKFLOW, event="push", release=REL, overrides=None, identity=None):
        identity = identity or "https://github.com/" + REPOSITORY + "/" + workflow + "@" + release.ref
        claims = {8: trust.ISSUER, 9: identity, 10: release.revision, 11: "github-hosted",
                  12: "https://github.com/" + REPOSITORY, 13: release.revision, 14: release.ref,
                  18: identity, 19: release.revision, 20: event,
                  21: f"https://github.com/{REPOSITORY}/actions/runs/{release.run}/attempts/{release.attempt}",
                  22: "private"}
        claims.update(overrides or {})
        ext = ["basicConstraints=critical,CA:FALSE", "keyUsage=critical,digitalSignature",
               "extendedKeyUsage=codeSigning", "subjectAltName=URI:" + identity]
        ext += [f"1.3.6.1.4.1.57264.1.{number}=ASN1:UTF8String:{value}" for number, value in claims.items()]
        (self.path / "extensions.cnf").write_text("\n".join(ext) + "\n")
        self.run("openssl", "x509", "-new", "-force_pubkey", "fixture.pub", "-subj", "/",
                 "-CA", "ca.pem", "-CAkey", "ca.key", "-CAcreateserial", "-days", "1",
                 "-extfile", "extensions.cnf", "-out", "leaf.pem")

    def sign(self, directory, subject, bundle, predicate=None):
        options = [self.cosign, "sign-blob" if predicate is None else "attest-blob",
                   "--yes", "--key", str(self.path / "fixture.key"),
                   "--certificate", str(self.path / "leaf.pem"), "--certificate-chain", str(self.path / "ca.pem"),
                   "--signing-config", str(self.path / "config.json"), "--bundle", bundle]
        if predicate is not None:
            predicate_file = self.path / "predicate.json"
            predicate_file.write_bytes(obj(predicate))
            options += ["--predicate", str(predicate_file), "--type", "slsaprovenance1"]
        self.run(*options, subject, cwd=directory)
        # Cosign's explicit certificate-chain signing produces a legacy
        # certificate-chain field. Use the same leaf in a v0.3 fixture.
        path = directory / bundle
        material = json.loads(path.read_text())
        verified = material["verificationMaterial"]
        if "x509CertificateChain" in verified:
            verified["certificate"] = verified.pop("x509CertificateChain")["certificates"][0]
        path.write_bytes(obj(material))

    def verify(self, args, **kwargs):
        # The real production command is assembled before this interception.
        # Tlog and SCT checks cannot work with a purely offline synthetic CA.
        require_args = {"--rekor-threshold=1", "--certificate-identity", "--certificate-oidc-issuer"}
        if not require_args <= set(args) or "--insecure-ignore-sct" in args:
            raise AssertionError("production verifier weakened")
        adjusted = [a for a in args if a != "--rekor-threshold=1"]
        adjusted[-1:-1] = ["--trusted-root", str(self.path / "root.json"),
                            "--rekor-threshold=0", "--timestamp-threshold=0", "--insecure-ignore-sct"]
        self.run(*adjusted, cwd=kwargs["cwd"])


class ReleaseFixtures(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temp = tempfile.TemporaryDirectory(prefix="gce-release-test-ca-")
        cls.addClassCleanup(temp.cleanup)
        cls.ca = TestCA(Path(temp.name))

    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="gce-release-test-")
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)
        self.release = REL
        version = REL.version
        name = f"gocloudengine-{version}-linux-amd64"
        (self.directory / "app-linux-amd64").write_bytes(b"fixture application")
        compose = render((ROOT / COMPOSE).read_text(), version, REPOSITORY).encode()
        (self.directory / "compose.yaml").write_bytes(compose)
        with tarfile.open(self.directory / (name + ".tar.gz"), "w:gz") as archive:
            add_file(archive, "app", (self.directory / "app-linux-amd64").read_bytes())
            add_file(archive, "LICENSE", (ROOT / "LICENSE").read_bytes())
        with tarfile.open(self.directory / (name + "-install.tar.gz"), "w:gz") as archive:
            for filename in KIT_FILES:
                add_file(archive, "gocloudengine/" + filename,
                         compose if filename == COMPOSE else (ROOT / filename).read_bytes())
        app = image_archive(self.directory / (name + "-image.tar.gz"), "app", REL)
        db = image_archive(self.directory / f"gocloudengine-db-{version}-linux-amd64.tar", "db", REL)
        self.images = {"app": app, "db": db}
        for filename in trust.SBOMS:
            trust.output_json(self.directory / filename,
                              {"bomFormat": "CycloneDX", "specVersion": "1.6", "components": [{"name": "fixture"}]})
        for role, graph, filename in (("app", app, "runtime.json"), ("db", db, "deployment-db-runtime.json")):
            trust.output_json(self.directory / filename, {"version": version, "binary_equal": True,
                "labels": graph["labels"], "diff_ids": graph["diff_ids"], "uid": graph["user"],
                "image_id": graph["manifest_digest"],
                "sbom_sha256": oci.file_hash(self.directory / ("image.cdx.json" if role == "app" else "deployment-db.cdx.json"))})
        trust.output_json(self.directory / "db-image.json", db)
        trust.output_json(self.directory / "image.json", {"config_digest": app["config"]["digest"],
                         "archive_manifest_digest": app["manifest_digest"], "revision": REL.revision, "version": version})
        go = "go" + (ROOT / "go.mod").read_text().split("go ", 1)[1].splitlines()[0]
        trust.output_json(self.directory / "build-info.json", {
            "version": version, "revision": REL.revision, "dirty": False, "go": go,
            "platform": "linux/amd64", "repeated_build_equal": True,
            "tools_lock_sha256": oci.file_hash(ROOT / "scripts/ci/tools.lock.json"),
            "build_flags": trust.binary_flags(REL.version),
            "sbom_sha256": {name: oci.file_hash(self.directory / name) for name in ("go.cdx.json", "browser.cdx.json")}})
        self.build = {"release": REL.identity(), "workflow": trust.BUILD_WORKFLOW, "job": "candidate",
                      "materials": trust.material_hashes(), "images": self.images,
                      "security": {"gates": dict.fromkeys(("runtime", "test", "deployment-db"), "PASS"),
                                   "reports": dict.fromkeys(("summary.json", "deployment-db-vulnerabilities.json",
                                                            "trivy-db-metadata.json"), "a" * 64)},
                      "toolchain": {"go": go, "platform": "linux/amd64", "docker": "fixture", "compose": "fixture",
                                    "build_flags": trust.binary_flags(REL.version), "cgo": "0", "goamd64": "v1",
                                    "docker_images": trust.read_json(ROOT / "scripts/ci/images.lock.json")}}
        trust.output_json(self.directory / "release-build.json", self.build)
        self.producer = {"job_id": 12, "started": "2026-12-19T10:00:00Z", "finished": "2026-12-19T10:01:00Z",
                         "ci": dict.fromkeys(trust.CI_JOBS, "success"), "gates": dict.fromkeys(trust.GATE_STEPS, "success"),
                         "audit": {"run_id": 41, "run_attempt": 1, "job_id": 11,
                                   "gates": dict.fromkeys(trust.AUDIT_GATES, "success")}}
        self.artifact = {"id": 13, "digest": "sha256:" + "f" * 64}
        self.sign()
        # Real crypto in production verification code with a distinct local
        # trust root. No network, public signing, or production bypass.
        guard = patch.object(trust, "execute", side_effect=self.ca.verify)
        guard.start()
        self.addCleanup(guard.stop)

    def sign(self, claims=None, identity=None, predicate=None):
        for name in (trust.SUMS, trust.SIGNATURE, trust.PROVENANCE):
            (self.directory / name).unlink(missing_ok=True)
        trust.write_manifest(self.directory, REL)
        self.ca.issue(overrides=claims, identity=identity)
        self.ca.sign(self.directory, trust.SUMS, trust.SIGNATURE)
        self.ca.sign(self.directory, trust.SUMS, trust.PROVENANCE,
                     predicate or trust.predicate(REL, self.build, self.producer, self.artifact))

    def verify(self):
        return trust.verify_build(self.directory, REL)

    def rejects(self, fn=None):
        with self.assertRaises((ValueError, KeyError, subprocess.CalledProcessError, OSError)):
            (fn or self.verify)()

    def test_valid_signature_provenance(self):
        build, predicate = self.verify()
        self.assertEqual(build, self.build)
        self.assertEqual(predicate, trust.predicate(REL, self.build, self.producer, self.artifact))

    def test_modified_artifact(self):
        for name in ("app-linux-amd64", "compose.yaml", f"gocloudengine-{REL.version}-linux-amd64.tar.gz",
                     f"gocloudengine-db-{REL.version}-linux-amd64.tar"):
            with self.subTest(name=name):
                path = self.directory / name
                original = path.read_bytes()
                path.write_bytes(original + b"changed")
                self.rejects()
                path.write_bytes(original)

    def test_modified_manifest(self):
        with (self.directory / trust.SUMS).open("a") as out:
            out.write("\n")
        self.rejects()

    def test_wrong_signer_and_workflow(self):
        self.sign(identity="https://github.com/" + REPOSITORY + "/.github/workflows/release-signing-smoke.yml@refs/heads/main")
        self.rejects()

    def test_wrong_issuer(self):
        self.sign(claims={8: "https://invalid.example"})
        self.rejects()

    def test_wrong_repository_sha_ref_trigger_and_run(self):
        for number, value in ((12, "https://github.com/other/repo"), (13, "2" * 40),
                              (14, "refs/tags/v1.0.0"), (20, "workflow_dispatch"),
                              (21, "https://github.com/" + REPOSITORY + "/actions/runs/43/attempts/1"),
                              (21, "https://github.com/" + REPOSITORY + "/actions/runs/42/attempts/2"),
                              (22, "public"), (11, "self-hosted")):
            with self.subTest(claim=number, value=value):
                self.sign(claims={number: value})
                self.rejects()

    def test_wrong_version_signed_predicate(self):
        predicate = trust.predicate(REL, self.build, self.producer, self.artifact)
        predicate["buildDefinition"]["externalParameters"]["version"] = "v1.0.0"
        self.sign(predicate=predicate)
        self.rejects()

    def test_wrong_producer_run_and_gate_signed_predicate(self):
        valid = trust.predicate(REL, self.build, self.producer, self.artifact)
        for field in ("run_id", "run_attempt"):
            predicate = copy.deepcopy(valid)
            predicate["buildDefinition"]["externalParameters"][field] = 999
            self.sign(predicate=predicate)
            self.rejects()
        predicate = copy.deepcopy(valid)
        predicate["runDetails"]["byproducts"][0]["annotations"]["gates"][trust.GATE_STEPS[0]] = "failure"
        self.sign(predicate=predicate)
        self.rejects()

    def test_missing_signature_or_provenance_or_sbom(self):
        for name in (trust.SIGNATURE, trust.PROVENANCE, *trust.SBOMS):
            with self.subTest(name=name):
                path = self.directory / name
                data = path.read_bytes()
                path.unlink()
                self.rejects()
                path.write_bytes(data)

    def test_modified_sbom(self):
        for name in trust.SBOMS:
            with self.subTest(name=name):
                path = self.directory / name
                value = path.read_bytes()
                path.write_bytes(value + b" ")
                self.rejects()
                path.write_bytes(value)

    def test_signed_manifest_omission_and_path_traversal(self):
        manifest = self.directory / trust.SUMS
        lines = manifest.read_text().splitlines()
        for change in (lines[1:], lines + [lines[0]], lines + ["1" * 64 + "  ../outside"]):
            with self.subTest(change=len(change)):
                manifest.write_text("\n".join(change) + "\n")
                self.ca.issue()
                (self.directory / trust.SIGNATURE).unlink()
                self.ca.sign(self.directory, trust.SUMS, trust.SIGNATURE)
                self.rejects()

    def make_registry_map(self, wrong_role=False):
        pins = tuple(self.images[role]["manifest_digest"] for role in ("app", "db"))
        pinned = oci.pinned_compose((self.directory / "compose.yaml").read_bytes(), REL.version, pins)
        app, db = references(REL.version, REPOSITORY)
        services = dict.fromkeys(("app", "secrets-init", "setup-token", "bootstrap-gateway"), app + "@" + pins[0])
        services.update(dict.fromkeys(("db", "db-bootstrap", "db-grants", "migrate", "backup", "restore"), db + "@" + pins[1]))
        if wrong_role:
            services["migrate"], services["app"] = services["app"], services["migrate"]
        images = {**self.images, "stack": {"manifest_digest": "sha256:" + "e" * 64,
                  "config": desc("application/vnd.oci.empty.v1+json", b"{}"),
                  "layer": desc(oci.COMPOSE_LAYER, pinned), "services": services}}
        finalizer = {"workflow": trust.FINAL_WORKFLOW, "run_id": 43, "run_attempt": 1,
                     "signed_artifact": self.artifact}
        record = trust.registry_record(self.directory, REL, images, finalizer)
        trust.output_json(self.directory / trust.OCI_MAP, record)
        self.ca.issue(workflow=trust.FINAL_WORKFLOW, event="workflow_dispatch", release=trust.Release(REL.version, REL.revision, 43, 1))
        self.ca.sign(self.directory, trust.OCI_MAP, trust.OCI_SIGNATURE)
        return record

    def test_valid_oci_map_and_wrong_registry_digest(self):
        record = self.make_registry_map()
        registry = Mock()
        registry.image.side_effect = [record["images"]["app"], record["images"]["db"]]
        registry.stack.return_value = record["images"]["stack"]
        trust.verify_release(self.directory, REL, "staged", registry)
        # Actual registry graph differs even though the signed mapping is valid.
        altered = copy.deepcopy(record["images"]["app"])
        altered["manifest_digest"] = "sha256:" + "8" * 64
        registry.image.side_effect = [altered, record["images"]["db"]]
        self.rejects(lambda: trust.verify_release(self.directory, REL, "staged", registry))

    def test_incorrect_stack_service_mapping(self):
        self.make_registry_map(wrong_role=True)
        self.rejects(lambda: trust.verify_registry_map(self.directory, REL))

    def test_export_verified_online_compose(self):
        record = self.make_registry_map()
        registry = Mock()
        registry.image.side_effect = lambda repo, *_: record["images"]["db" if repo.endswith("-db") else "app"]
        registry.stack.return_value = record["images"]["stack"]
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / "compose.yaml"
            digest = trust.export_compose(self.directory, REL, output, registry)
            self.assertEqual(digest, record["images"]["stack"]["layer"]["digest"])
            self.assertEqual(oci.sha(output.read_bytes()), digest)
            self.assertEqual(output.read_bytes(), oci.pinned_compose(
                (self.directory / "compose.yaml").read_bytes(), REL.version,
                tuple(record["images"][role]["manifest_digest"] for role in ("app", "db"))))
            self.rejects(lambda: trust.export_compose(self.directory, REL, output, registry))
            self.rejects(lambda: trust.export_compose(self.directory, REL, self.directory / "online.yaml", registry))
            output.unlink()
            (self.directory / trust.OCI_SIGNATURE).unlink()
            self.rejects(lambda: trust.export_compose(self.directory, REL, output, registry))
            self.assertFalse(output.exists())

    def test_missing_oci_signature(self):
        self.make_registry_map()
        (self.directory / trust.OCI_SIGNATURE).unlink()
        self.rejects(lambda: trust.verify_registry_map(self.directory, REL))

    def test_signed_build_with_invalid_sbom_metadata(self):
        path = self.directory / trust.SBOMS[0]
        path.write_text('{"bomFormat":"CycloneDX","components":[]}')
        self.sign()
        self.rejects()

    def test_producer_run_and_artifact_api_policy(self):
        run = {"id": REL.run, "run_attempt": REL.attempt, "head_sha": REL.revision, "head_branch": REL.version,
               "event": "push", "path": trust.BUILD_WORKFLOW, "head_repository": {"full_name": REPOSITORY},
               "actor": {"login": "yaretsuo"}, "triggering_actor": {"login": "yaretsuo"},
               "status": "completed", "conclusion": "success"}
        jobs = [{"name": "verify / " + name, "conclusion": "success", "run_id": REL.run,
                 "head_sha": REL.revision} for name in trust.CI_JOBS]
        jobs.append({"name": "candidate", "id": 12, "status": "completed", "conclusion": "success",
                     "head_sha": REL.revision, "run_id": REL.run, "started_at": self.producer["started"],
                     "completed_at": self.producer["finished"],
                     "steps": [{"name": name, "conclusion": "success"} for name in trust.GATE_STEPS]})
        response = {"jobs": jobs, "total_count": len(jobs)}
        with patch.object(trust, "gh_json", side_effect=[run, response]), \
             patch.object(trust, "audit_run", return_value=self.producer["audit"]):
            self.assertEqual(trust.producer_run(REL, completed=True), self.producer)
        for key, value in (("head_sha", "2" * 40), ("run_attempt", 2), ("event", "workflow_dispatch"),
                           ("conclusion", "failure"), ("path", ".github/workflows/other.yml")):
            with self.subTest(key=key), patch.object(trust, "gh_json", return_value={**run, key: value}):
                self.rejects(lambda: trust.producer_run(REL, completed=True))
        for key, value in (("run_id", REL.run + 1), ("run_attempt", REL.attempt + 1)):
            wrong_jobs = copy.deepcopy(response)
            wrong_jobs["jobs"][-1][key] = value
            with patch.object(trust, "gh_json", side_effect=[run, wrong_jobs]):
                self.rejects(lambda: trust.producer_run(REL, completed=True))
        for conclusion in ("failure", "skipped", None):
            with self.subTest(archive_gate=conclusion):
                wrong_jobs = copy.deepcopy(response)
                steps = wrong_jobs["jobs"][-1]["steps"]
                step, = [step for step in steps if step["name"] == "Verify exported release archives"]
                if conclusion is None:
                    steps.remove(step)
                else:
                    step["conclusion"] = conclusion
                with patch.object(trust, "gh_json", side_effect=[run, wrong_jobs]):
                    self.rejects(lambda: trust.producer_run(REL, completed=True))
        jobs[-1]["steps"][0]["conclusion"] = "failure"
        with patch.object(trust, "gh_json", side_effect=[run, response]):
            self.rejects(lambda: trust.producer_run(REL, completed=True))
        audit = {**run, "id": 41, "path": trust.SECURITY_WORKFLOW, "event": "workflow_dispatch"}
        audit_job = {"name": "audit", "id": 11, "run_id": 41, "head_sha": REL.revision, "conclusion": "success",
                     "steps": [{"name": gate, "conclusion": "success"} for gate in trust.AUDIT_GATES]}
        with patch.object(trust, "gh_json", side_effect=[{"workflow_runs": [audit]}, audit,
                                                         {"total_count": 1, "jobs": [audit_job]}]):
            self.assertEqual(trust.audit_run(REL), self.producer["audit"])
        audit["conclusion"] = "failure"
        with patch.object(trust, "gh_json", side_effect=[{"workflow_runs": [audit]}, audit]):
            self.rejects(lambda: trust.audit_run(REL))
        wrong = {"id": 99, "name": REL.artifact_name("payload"), "expired": False,
                 "workflow_run": {"id": REL.run + 1, "head_sha": REL.revision},
                 "digest": "sha256:" + "1" * 64}
        with patch.object(trust, "gh_json", return_value=wrong), patch.object(trust, "execute") as spy:
            self.rejects(lambda: trust.download_artifact(REL, "payload", 99, self.directory / "never"))
            spy.assert_not_called()

    def test_build_only_archive_gate_uses_signed_payload_checks(self):
        with tempfile.TemporaryDirectory() as temp:
            dist = Path(temp)
            deployment = dist / "deployment"
            deployment.mkdir()
            for name in REL.payload() - {"release-build.json", "db-image.json"}:
                target = deployment if name in ("compose.yaml", "image.json") or name.endswith(
                    ("-image.tar.gz", "-install.tar.gz", "-amd64.tar")) else dist
                shutil.copyfile(self.directory / name, target / name)
            before = {p.relative_to(dist): oci.file_hash(p) for p in dist.rglob("*") if p.is_file()}
            with patch.object(trust, "command", side_effect=[REL.revision, ""]):
                self.assertEqual(trust.verify_candidate(dist, REL.version, REL.revision), self.images)
            args = ["release_trust.py", "verify-candidate", "--directory", str(dist), "--version", REL.version,
                    "--revision", REL.revision, "--run-id", str(REL.run), "--run-attempt", str(REL.attempt)]
            with patch.object(sys, "argv", args), patch.object(trust, "command", side_effect=[REL.revision, ""]), \
                 redirect_stdout(io.StringIO()) as output:
                trust.main()
            report, verdict = output.getvalue().splitlines()
            self.assertEqual(verdict, "PASS: verify-candidate")
            self.assertEqual(json.loads(report), {"version": REL.version, "revision": REL.revision,
                                                 "run_id": REL.run, "run_attempt": REL.attempt, "images": self.images})
            self.assertEqual(before, {p.relative_to(dist): oci.file_hash(p) for p in dist.rglob("*") if p.is_file()})
            with patch.object(trust, "command", side_effect=[REL.revision, " M go.mod"]):
                with self.assertRaisesRegex(ValueError, "clean approved source"):
                    trust.verify_candidate(dist, REL.version, REL.revision)
            db = deployment / f"gocloudengine-db-{REL.version}-linux-amd64.tar"
            with tarfile.open(db, "a") as archive:
                add_file(archive, "unexpected", b"extra")
            with patch.object(trust, "command", side_effect=[REL.revision, ""]):
                with self.assertRaisesRegex(ValueError, "unexpected OCI archive entry"):
                    trust.verify_candidate(dist, REL.version, REL.revision)

    def test_dispatch_cannot_prepare_or_sign(self):
        environment = {"GITHUB_ACTIONS": "true", "GITHUB_REPOSITORY": REPOSITORY,
                       "GITHUB_SHA": REL.revision, "GITHUB_REF": REL.ref,
                       "GITHUB_WORKFLOW_REF": REPOSITORY + "/" + trust.BUILD_WORKFLOW + "@" + REL.ref,
                       "GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_ACTOR": "yaretsuo",
                       "GITHUB_TRIGGERING_ACTOR": "yaretsuo", "GITHUB_RUN_ID": str(REL.run),
                       "GITHUB_RUN_ATTEMPT": str(REL.attempt), "GITHUB_JOB": "candidate"}
        target = self.directory / "never"
        with patch.dict(os.environ, environment, clear=True), patch.object(trust, "download_artifact") as download:
            with self.assertRaisesRegex(ValueError, "unexpected signing workflow context"):
                trust.prepare(self.directory, target, REL)
            os.environ["GITHUB_JOB"] = "sign"
            with self.assertRaisesRegex(ValueError, "unexpected signing workflow context"):
                trust.sign_build(target, REL, 1)
            download.assert_not_called()
        self.assertFalse(target.exists())

    def test_remote_tag_exact_commit_and_annotated_tag(self):
        ref = {"ref": REL.ref, "object": {"type": "tag", "sha": "2" * 40}}
        target = {"object": {"type": "commit", "sha": REL.revision}}
        with patch.object(trust, "gh_json", side_effect=[ref, target]):
            trust.verify_remote_tag(REL)
        target["object"]["sha"] = "3" * 40
        with patch.object(trust, "gh_json", side_effect=[ref, target]):
            self.rejects(lambda: trust.verify_remote_tag(REL))

    def test_authenticated_artifact_transport(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp)
            archive = path / "payload.zip"
            with zipfile.ZipFile(archive, "w") as output:
                for name in REL.payload() | {trust.SUMS}:
                    output.write(self.directory / name, name)
            meta = {"id": 13, "name": REL.artifact_name("payload"), "expired": False,
                    "workflow_run": {"id": REL.run, "head_sha": REL.revision}, "digest": "sha256:" + oci.file_hash(archive)}
            def transport(args, stdout):
                self.assertEqual(args[-1], f"repos/{REPOSITORY}/actions/artifacts/13/zip")
                with archive.open("rb") as source:
                    shutil.copyfileobj(source, stdout)
            with patch.object(trust, "gh_json", return_value=meta), patch.object(trust, "execute", side_effect=transport):
                delivered = path / "downloaded"
                self.assertEqual(trust.download_artifact(REL, "payload", 13, delivered),
                                 {"id": 13, "digest": meta["digest"]})
                trust.verify_manifest(delivered, REL)
                meta["digest"] = "sha256:" + "0" * 64
                self.rejects(lambda: trust.download_artifact(REL, "payload", 13, path / "bad"))

    def test_guarded_publication_positive_command_sequence(self):
        record = self.make_registry_map()
        calls = []
        def execute(args, **kwargs):
            if args[0] != "gh":
                return self.ca.verify(args, **kwargs)
            calls.append(args[2])
            if args[2] == "create":
                notes = args[args.index("--notes") + 1]
                self.assertTrue(notes.startswith(trust.release_notes(REL) + "\n\n"))
                compose = notes.split("```yaml\n", 1)[1].split("```", 1)[0].encode()
                self.assertEqual(oci.sha(compose), record["images"]["stack"]["layer"]["digest"])
                self.assertIn(record["images"]["stack"]["layer"]["digest"], notes)
            if args[2] == "download":
                dest = Path(args[args.index("--dir") + 1])
                for path in self.directory.iterdir():
                    shutil.copyfile(path, dest / path.name)
        capture = subprocess.check_output
        def read(args, **kwargs):
            if args[:3] == ["gh", "release", "list"]:
                return b"[]"
            return capture(args, **kwargs)
        with patch.object(trust, "expected_source"), patch.object(trust, "verify_remote_tag"), \
             patch.object(trust, "producer_run", return_value=self.producer), \
             patch.object(trust, "Registry") as registry, patch.object(trust, "finalizer_run"), \
             patch.object(trust, "gh_json", return_value={"workflow_run": {"id": REL.run},
                        "name": REL.artifact_name("payload"), "digest": self.artifact["digest"]}), \
             patch.object(trust, "execute", side_effect=execute), patch.object(trust.subprocess, "check_output", side_effect=read):
            registry.return_value.tags.return_value = []
            registry.return_value.image.side_effect = lambda repo, *_: record["images"]["db" if repo.endswith("-db") else "app"]
            registry.return_value.stack.return_value = record["images"]["stack"]
            trust.publish_release(self.directory, REL, REL.version + "@" + REL.revision)
            self.assertEqual(calls, ["create", "download", "edit"])
            self.assertEqual(registry.return_value.tag.call_count, 3)

    def test_publication_blocked_after_failed_build_or_mapping(self):
        record = self.make_registry_map()
        with patch.object(trust, "expected_source"), patch.object(trust, "verify_remote_tag"), \
             patch.object(trust, "producer_run", return_value=self.producer), \
             patch.object(trust, "Registry") as registry, patch.object(trust, "finalizer_run") as finalizer, \
             patch.object(trust, "gh_json", return_value={"workflow_run": {"id": REL.run},
                        "name": REL.artifact_name("payload"), "digest": self.artifact["digest"]}):
            registry.return_value.image.side_effect = [record["images"]["app"], record["images"]["db"]]
            registry.return_value.stack.return_value = {"unexpected": True}
            self.rejects(lambda: trust.publish_release(self.directory, REL, REL.version + "@" + REL.revision))
            registry.return_value.tag.assert_not_called()
            finalizer.assert_not_called()
        (self.directory / trust.SIGNATURE).unlink()
        with patch.object(trust, "expected_source"), patch.object(trust, "verify_remote_tag"), \
             patch.object(trust, "producer_run", return_value=self.producer), \
             patch.object(trust, "Registry") as registry:
            self.rejects(lambda: trust.publish_release(self.directory, REL, REL.version + "@" + REL.revision))
            self.rejects(lambda: trust.stage_release(self.directory, REL, REL.version + "@" + REL.revision))
            registry.assert_not_called()


class ReleaseNotesMetadata(unittest.TestCase):
    def test_exact_release_section_and_missing_or_ambiguous_notes(self):
        with tempfile.TemporaryDirectory(prefix="gce-release-notes-") as temp, patch.object(trust, "ROOT", Path(temp)):
            path = Path(temp) / "docs/RELEASE_NOTES.md"
            path.parent.mkdir()
            path.write_text("# Notes\n\n## v1.0.1\n\nStable notes.\n\n### Recovery\nDetails.\n\n## v1.0.0\nUnpublished.\n\n## v1.0.0-rc.5\nHistorical notes.\n")
            self.assertEqual(trust.release_notes(REL), "Stable notes.\n\n### Recovery\nDetails.")
            for content in ("## v1.0.0\nUnpublished.\n", "## v1.0.1\n\n",
                            "## v1.0.1\nFirst.\n## v1.0.1\nSecond.\n"):
                with self.subTest(content=content), patch.object(trust, "expected_source"), patch.object(trust, "Registry") as registry:
                    path.write_text(content)
                    with self.assertRaisesRegex(ValueError, "missing or ambiguous release notes"):
                        trust.publish_release(Path(temp), REL, REL.version + "@" + REL.revision)
                    registry.assert_not_called()


class WorkflowPathCompatibility(unittest.TestCase):
    def run_record(self, run_id, workflow, event, ref_name):
        return {"id": run_id, "run_attempt": REL.attempt, "head_sha": REL.revision,
                "head_branch": ref_name, "event": event, "path": workflow,
                "head_repository": {"full_name": REPOSITORY}, "actor": {"login": "yaretsuo"},
                "triggering_actor": {"login": "yaretsuo"}, "status": "completed", "conclusion": "success"}

    def check_run_paths(self, run, responses, invoke, expected, valid_refs, error):
        workflow = run["path"]
        for path in (workflow, *(f"{workflow}@{ref}" for ref in valid_refs)):
            with self.subTest(path=path), patch.object(trust, "gh_json", side_effect=[{**run, "path": path}, *responses]) as api:
                self.assertEqual(invoke(), expected)
                self.assertEqual(api.call_count, 1 + len(responses))

        invalid_paths = (f"{workflow}@different-ref", f"{workflow}@refs/tags/different-ref",
                         f"{workflow}@refs/heads/different-ref", ".github/workflows/other.yml",
                         f".github/workflows/other.yml@{run['head_branch']}", f"{workflow}@",
                         f"{workflow}@@{run['head_branch']}", f"{workflow}@{run['head_branch']}@other",
                         f"{workflow}@{run['head_branch']}\n", f"./{workflow}", f"{workflow}/../other.yml",
                         "", None, [])
        mismatches = [{"path": path} for path in invalid_paths]
        mismatches += [{"head_sha": "2" * 40}, {"id": run["id"] + 100}, {"run_attempt": REL.attempt + 1},
                       {"head_repository": {"full_name": "other/repository"}}, {"actor": {"login": "other"}},
                       {"triggering_actor": {"login": "other"}}, {"event": "pull_request"}]
        if run["head_branch"] == REL.version:
            mismatches += [{"path": f"{workflow}@refs/heads/{REL.version}"}, {"head_branch": "other"}]
        else:
            mismatches += [{"path": f"{workflow}@other", "head_branch": "main"},
                           {"path": f"{workflow}@bad..ref", "head_branch": "bad..ref"},
                           {"path": f"{workflow}@main@other", "head_branch": "main@other"},
                           {"path": f"{workflow}@refs/heads/main", "head_branch": "refs/heads/main"}]
        for mismatch in mismatches:
            with self.subTest(mismatch=mismatch), patch.object(trust, "gh_json", return_value={**run, **mismatch}) as api:
                with self.assertRaisesRegex(ValueError, error):
                    invoke()
                api.assert_called_once()

    def test_security_audit_workflow_paths(self):
        run = self.run_record(41, trust.SECURITY_WORKFLOW, "workflow_dispatch", "main")
        gates = dict.fromkeys(trust.AUDIT_GATES, "success")
        job = {"name": "audit", "id": 11, "run_id": run["id"], "head_sha": REL.revision, "conclusion": "success",
               "steps": [{"name": gate, "conclusion": verdict} for gate, verdict in gates.items()]}
        selected = {"run_id": run["id"], "run_attempt": REL.attempt}
        self.check_run_paths(run, [{"total_count": 1, "jobs": [job]}],
                             lambda: trust.audit_run(REL, selected), {**selected, "job_id": 11, "gates": gates},
                             ("main", "refs/heads/main", "refs/tags/main"), "standalone security audit")

    def test_release_producer_workflow_paths(self):
        run = self.run_record(REL.run, trust.BUILD_WORKFLOW, "push", REL.version)
        ci = dict.fromkeys(trust.CI_JOBS, "success")
        gates = dict.fromkeys(trust.GATE_STEPS, "success")
        audit = {"run_id": 41, "run_attempt": 1, "job_id": 11, "gates": dict.fromkeys(trust.AUDIT_GATES, "success")}
        started = "2026-12-19T10:00:00Z"
        finished = "2026-12-19T10:01:00Z"
        jobs = [{"name": "verify / " + name, "conclusion": verdict, "run_id": REL.run,
                 "head_sha": REL.revision} for name, verdict in ci.items()]
        jobs.append({"name": "candidate", "id": 12, "status": "completed", "conclusion": "success",
                     "head_sha": REL.revision, "run_id": REL.run, "started_at": started, "completed_at": finished,
                     "steps": [{"name": gate, "conclusion": verdict} for gate, verdict in gates.items()]})
        expected = {"job_id": 12, "started": started, "finished": finished, "ci": ci, "gates": gates, "audit": audit}
        with patch.object(trust, "audit_run", return_value=audit):
            self.check_run_paths(run, [{"total_count": len(jobs), "jobs": jobs}],
                                 lambda: trust.producer_run(REL, completed=True), expected,
                                 (REL.version, REL.ref), "GitHub producer run identity mismatch")

    def test_oci_finalizer_workflow_paths(self):
        run = self.run_record(43, trust.FINAL_WORKFLOW, "workflow_dispatch", REL.version)
        artifact = {"id": 99, "digest": "sha256:" + "1" * 64}
        record = {"finalizer": {"run_id": run["id"], "run_attempt": REL.attempt, "signed_artifact": artifact}}
        observed = {"workflow_run": {"id": REL.run}, "name": REL.artifact_name("signed"), "digest": artifact["digest"]}
        self.check_run_paths(run, [observed], lambda: trust.finalizer_run(REL, record), None,
                             (REL.version, REL.ref), "finalizer workflow did not succeed")


class DockerArchiveCompatibility(unittest.TestCase):
    def test_actual_docker_save_format(self):
        with tempfile.TemporaryDirectory() as temp:
            for role, filename in (("app", "app.tar.gz"), ("db", "db.tar")):
                with self.subTest(role=role):
                    path = Path(temp) / filename
                    expected = image_archive(path, role, REL, docker_save=False)
                    self.assertEqual(image_archive(path, role, REL), expected)

    def test_repositories_must_match_verified_graph(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "image.tar"
            tag = "gocloudengine:" + REL.version
            graph = image_archive(path, "app", REL, docker_save=False)
            original = path.read_bytes()
            last = graph["layers"][-1]["digest"][7:]
            valid = {"gocloudengine": {REL.version: last}}
            cases = [
                ("wrong repository", obj({"other": {REL.version: last}})),
                ("wrong version", obj({"gocloudengine": {"v1.0.0": last}})),
                ("wrong layer", obj({"gocloudengine": {REL.version: graph["layers"][0]["digest"][7:]}})),
                ("extra tag", obj({"gocloudengine": {REL.version: last, "latest": last}})),
                ("extra repository", obj({**valid, "other": {REL.version: last}})),
                ("malformed JSON", b"{"),
                ("duplicate key", b'{"gocloudengine":{},' + obj(valid)[1:]),
                ("oversized", b" " * (oci.MAX_JSON + 1)),
            ]
            for name, data in cases:
                with self.subTest(name=name):
                    path.write_bytes(original)
                    with tarfile.open(path, "a") as archive:
                        add_file(archive, "repositories", data)
                    with self.assertRaises(ValueError):
                        oci.archive_image(path, tag)

    def test_repositories_does_not_allow_unsafe_members(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "image.tar"
            tag = "gocloudengine:" + REL.version
            graph = image_archive(path, "app", REL, docker_save=False)
            original = path.read_bytes()
            valid = obj({"gocloudengine": {REL.version: graph["layers"][-1]["digest"][7:]}})
            cases = [("repositories", tarfile.SYMTYPE), ("repositories", tarfile.LNKTYPE),
                     ("repositories", tarfile.DIRTYPE), ("../repositories", tarfile.REGTYPE),
                     ("/repositories", tarfile.REGTYPE), ("unexpected", tarfile.REGTYPE)]
            for name, kind in cases:
                with self.subTest(name=name, kind=kind):
                    path.write_bytes(original)
                    with tarfile.open(path, "a") as archive:
                        entry = tarfile.TarInfo(name)
                        entry.type = kind
                        entry.linkname = "manifest.json"
                        archive.addfile(entry)
                    with self.assertRaises(ValueError):
                        oci.archive_image(path, tag)
            path.write_bytes(original)
            with tarfile.open(path, "a") as archive:
                add_file(archive, "repositories", valid)
                add_file(archive, "repositories", valid)
            with self.assertRaises(ValueError):
                oci.archive_image(path, tag)

    def test_valid_repositories_cannot_hide_modified_layer(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "image.tar"
            graph = image_archive(path, "app", REL)
            with tarfile.open(path) as archive:
                layer = archive.getmember(oci.blob_name(graph["layers"][-1]["digest"]))
            with path.open("r+b") as output:
                output.seek(layer.offset_data)
                value = output.read(1)
                output.seek(layer.offset_data)
                output.write(bytes([value[0] ^ 1]))
            with self.assertRaisesRegex(ValueError, "archive layer hash mismatch"):
                oci.archive_image(path, "gocloudengine:" + REL.version)


class OCITransport(unittest.TestCase):
    def test_explicit_isolated_registry_config(self):
        with tempfile.TemporaryDirectory(prefix="gce-registry-config-") as temp, \
             patch.dict(os.environ, {"DOCKER_CONFIG": temp}), \
             patch.object(oci, "install", return_value=Path("/test/oras")), \
             patch.object(oci.subprocess, "check_output", return_value=b"manifest") as fetch:
            registry = oci.Registry()
            registry.manifest("ghcr.io/example/image@sha256:" + "1" * 64)
            self.assertEqual(fetch.call_args.args[0][3:5],
                             ["--registry-config", str(Path(temp) / "config.json")])

    def test_real_oras_layout_digest_promotion_and_blob_fetch(self):
        oras = str(install("oras"))
        with tempfile.TemporaryDirectory(prefix="gce-oras-layout-") as temp:
            path = Path(temp)
            (path / "compose.yaml").write_text("services: {}\n")
            layout = str(path / "layout")
            subprocess.run([oras, "push", "--oci-layout", "--artifact-type", oci.COMPOSE_TYPE,
                            layout + ":stage-42-1", "compose.yaml:" + oci.COMPOSE_LAYER],
                           cwd=path, check=True, stdout=subprocess.PIPE)
            raw = subprocess.check_output([oras, "manifest", "fetch", "--oci-layout", layout + ":stage-42-1"])
            digest = oci.sha(raw)
            by_digest = subprocess.check_output([oras, "manifest", "fetch", "--oci-layout", layout + "@" + digest])
            self.assertEqual(raw, by_digest)
            layer, = json.loads(raw)["layers"]
            subprocess.run([oras, "blob", "fetch", "--oci-layout", "--output", str(path / "fetched"),
                            layout + "@" + layer["digest"]], check=True, stdout=subprocess.PIPE)
            self.assertEqual((path / "fetched").read_bytes(), (path / "compose.yaml").read_bytes())
            subprocess.run([oras, "tag", "--oci-layout", layout + "@" + digest, REL.version],
                           check=True, stdout=subprocess.PIPE)
            self.assertEqual(raw, subprocess.check_output([oras, "manifest", "fetch", "--oci-layout", layout + ":" + REL.version]))

    def test_real_image_graph_by_digest(self):
        with tempfile.TemporaryDirectory(prefix="gce-oci-image-") as temp:
            path = Path(temp)
            source = path / "image.tar.gz"
            expected = image_archive(source, "app", REL)
            layout = path / "layout"
            layout.mkdir()
            with tarfile.open(source) as archive:
                archive.extractall(layout, filter="data")
            registry = oci.Registry()
            subprocess.run([registry.oras, "tag", "--oci-layout", str(layout) + "@" + expected["manifest_digest"],
                            REL.stage], check=True, stdout=subprocess.PIPE)
            run, capture = subprocess.run, subprocess.check_output

            def redirect(args):
                args = list(args)
                if args[0] == registry.oras and "--oci-layout" not in args:
                    ref = args[-1]
                    # Remap only this synthetic layout; production routes use
                    # the hardcoded private registry names without overrides.
                    args[-1] = str(layout) + ref[len("ghcr.io/yaretsuo/gocloudengine"):]
                    args.insert(3, "--oci-layout")
                return args

            with patch("release_oci.subprocess.run", side_effect=lambda args, **kw: run(redirect(args), **kw)),                  patch("release_oci.subprocess.check_output", side_effect=lambda args, **kw: capture(redirect(args), **kw)):
                self.assertEqual(registry.image("ghcr.io/yaretsuo/gocloudengine", REL.stage,
                                                expected["manifest_digest"]), expected)
                (layout / oci.blob_name(expected["layers"][0]["digest"])).unlink()
                with self.assertRaises((ValueError, subprocess.CalledProcessError)):
                    registry.image("ghcr.io/yaretsuo/gocloudengine", REL.stage, expected["manifest_digest"])

    def test_missing_blob_and_mutated_raw_digest(self):
        registry = oci.Registry()
        body = b'{"schemaVersion":2}'
        with patch.object(registry, "manifest", return_value=body):
            with self.assertRaises(ValueError):
                registry.top("ghcr.io/example/cloud", "stage-42-1", "sha256:" + "0" * 64)
        with tempfile.TemporaryDirectory() as temp:
            with patch("release_oci.subprocess.run", side_effect=subprocess.CalledProcessError(1, ["oras"])):
                with self.assertRaises(subprocess.CalledProcessError):
                    registry.blob("ghcr.io/example/cloud", desc(oci.COMPOSE_LAYER, body), Path(temp) / "layer")


if __name__ == "__main__":
    unittest.main()
