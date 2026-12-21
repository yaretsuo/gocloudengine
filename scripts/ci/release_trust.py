#!/usr/bin/env python3
"""Build and registry trust contract for Stable releases. No production keys."""
import argparse
import base64
from datetime import datetime
from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import tarfile
import tempfile
import zipfile

from bundle import KIT_FILES
from compose_release import COMPOSE, REPOSITORY, render, references, verify
from release_oci import (DIGEST, Registry, archive_image, check_image_identity, compose_model,
                         decode, file_hash, pinned_compose, registry_names, require, sha)
from release import binary_flags
from tools import ROOT, install

ISSUER = "https://token.actions.githubusercontent.com"
BUILD_WORKFLOW = ".github/workflows/release.yml"
FINAL_WORKFLOW = ".github/workflows/release-finalize.yml"
SECURITY_WORKFLOW = ".github/workflows/security.yml"
AUDIT_GATES = ("Runtime vulnerability gate (all HIGH/CRITICAL block)",
               "Test and upstream module-graph dependency audit")
SLSA = "https://slsa.dev/provenance/v1"
BUILD_TYPE = "https://github.com/" + REPOSITORY + "/blob/main/docs/RELEASE_VERIFICATION.md#build-provenance-v1"
SUMS = "SHA256SUMS"
SIGNATURE = SUMS + ".sigstore.json"
PROVENANCE = SUMS + ".provenance.sigstore.json"
OCI_MAP = "OCI-MANIFESTS.json"
OCI_SIGNATURE = "OCI-MANIFESTS.sigstore.json"
SBOMS = ("go.cdx.json", "browser.cdx.json", "image.cdx.json", "deployment-db.cdx.json")
MATERIALS = ("go.mod", "go.sum", "Dockerfile", COMPOSE, BUILD_WORKFLOW, FINAL_WORKFLOW,
             ".github/workflows/ci.yml", SECURITY_WORKFLOW, "scripts/ci/tools.lock.json", "scripts/ci/actions.lock.json",
             "scripts/ci/images.lock.json", "scripts/ci/docker.lock.json", "scripts/ci/release.py",
             "scripts/ci/image.py", "scripts/ci/bundle.py", "scripts/ci/scan.py", "scripts/ci/compose_release.py",
             "scripts/ci/release_oci.py", "scripts/ci/release_trust.py", "scripts/ci/assets.py",
             "scripts/ci/vulnerability-policy.json")
GATE_STEPS = ("Runtime vulnerability gate", "Test dependency audit (independently visible and blocking)",
              "Deployment PostgreSQL image vulnerability gate",
              "Export candidate image, installation kit and final checksums",
              "Verify exported release archives",
              "Prepare trusted release payload", "Upload successful payload")
CI_JOBS = ("Go unit, race, vet, lint baseline and dependencies",
           "PostgreSQL 16 full SQL suite with race", "PostgreSQL 17 full SQL suite with race",
           "Browser fixtures and Chromium / Firefox with real Go + PostgreSQL",
           "Assets, nonroot image, production/restore and dev smoke")


@dataclass(frozen=True)
class Release:
    version: str
    revision: str
    run: int
    attempt: int

    def __post_init__(self):
        require(bool(re.fullmatch(r"v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)", self.version))
                and len(self.version) <= 64, "expected Stable release version")
        require(bool(re.fullmatch(r"[a-f0-9]{40}", self.revision)), "expected exact release SHA")
        require(self.run > 0 and self.attempt > 0, "expected positive run and attempt")

    @property
    def ref(self):
        return "refs/tags/" + self.version

    @property
    def stage(self):
        return f"stage-{self.run}-{self.attempt}"

    def identity(self):
        return {"repository": REPOSITORY, "version": self.version, "revision": self.revision,
                "ref": self.ref, "run_id": self.run, "run_attempt": self.attempt}

    def payload(self):
        name = f"gocloudengine-{self.version}-linux-amd64"
        return {"app-linux-amd64", name + ".tar.gz", name + "-image.tar.gz", name + "-install.tar.gz",
                f"gocloudengine-db-{self.version}-linux-amd64.tar", "compose.yaml",
                *SBOMS, "build-info.json", "runtime.json", "deployment-db-runtime.json",
                "image.json", "db-image.json", "release-build.json"}

    def artifact_name(self, kind):
        return f"release-{kind}-{self.run}-{self.attempt}"


def output_json(path, value):
    with path.open("x", encoding="utf-8") as target:
        json.dump(value, target, sort_keys=True, indent=2)
        target.write("\n")


def read_json(path):
    require(path.is_file() and not path.is_symlink() and path.stat().st_size <= 4 << 20,
            "missing or oversized release JSON: " + path.name)
    return decode(path.read_bytes())


def execute(args, **kwargs):
    subprocess.run(args, check=True, timeout=600, **kwargs)


def command(*args, cwd=ROOT):
    return subprocess.check_output(args, cwd=cwd, text=True, timeout=120).strip()


def expected_checkout(revision):
    require(bool(re.fullmatch(r"[a-f0-9]{40}", revision))
            and command("git", "rev-parse", "HEAD") == revision
            and not command("git", "status", "--porcelain"), "use the clean approved source checkout")


def expected_source(release, tag=True):
    expected_checkout(release.revision)
    if tag:
        require(command("git", "rev-parse", release.ref + "^{commit}") == release.revision,
                "release tag does not identify approved commit")


def material_hashes():
    return {name: file_hash(ROOT / name) for name in MATERIALS}


def layout(directory, names):
    require(directory.is_dir() and not directory.is_symlink(), "invalid payload directory")
    actual = set()
    for path in directory.iterdir():
        require(path.is_file() and not path.is_symlink(), "nonregular release entry: " + path.name)
        actual.add(path.name)
    require(actual == names, "unexpected or missing release files: " + ", ".join(sorted(actual ^ names)))


def write_manifest(directory, release):
    layout(directory, release.payload())
    with (directory / SUMS).open("x", encoding="ascii") as output:
        for name in sorted(release.payload()):
            output.write(f"{file_hash(directory / name)}  {name}\n")


def verify_manifest(directory, release):
    records = {}
    manifest = directory / SUMS
    require(manifest.stat().st_size <= 64 << 10, "oversized checksum manifest")
    for line in manifest.read_text(encoding="ascii").splitlines():
        match = re.fullmatch(r"([a-f0-9]{64})  ([A-Za-z0-9][A-Za-z0-9._-]*)", line)
        require(match is not None, "unsafe checksum record")
        digest, name = match.groups()
        require(name not in records, "duplicate checksum record")
        records[name] = digest
    require(set(records) == release.payload(), "incomplete signed payload")
    for name, digest in records.items():
        path = directory / name
        require(path.is_file() and not path.is_symlink() and file_hash(path) == digest,
                "release artifact hash mismatch: " + name)
    return records


def verify_sboms(directory):
    for name in SBOMS:
        doc = read_json(directory / name)
        require(doc.get("bomFormat") == "CycloneDX" and doc.get("specVersion") in ("1.4", "1.5", "1.6", "1.7")
                and isinstance(doc.get("components"), list) and doc["components"]
                and all(isinstance(component, dict) and component.get("name") for component in doc["components"]),
                "missing or invalid CycloneDX inventory: " + name)


def verify_archives(directory, version, revision, deployment=None):
    # Producer diagnostics use dist/deployment; signed payloads are flat.
    deployment = directory if deployment is None else deployment
    name = f"gocloudengine-{version}-linux-amd64"
    with tarfile.open(directory / (name + ".tar.gz")) as archive:
        members = archive.getmembers()
        require(len(members) == 2 and {m.name for m in members} == {"app", "LICENSE"}
                and all(m.isfile() for m in members), "binary archive entry mismatch")
        with archive.extractfile("app") as binary:
            require(hashlib_file(binary) == file_hash(directory / "app-linux-amd64"), "binary archive hash mismatch")
        with archive.extractfile("LICENSE") as license_file:
            require(hashlib_file(license_file) == file_hash(ROOT / "LICENSE"), "license differs from source")
    with tarfile.open(deployment / (name + "-install.tar.gz")) as archive:
        members = archive.getmembers()
        require(len(members) == len(KIT_FILES) and {m.name for m in members} ==
                {"gocloudengine/" + filename for filename in KIT_FILES}
                and all(m.isfile() for m in members), "installation kit entry mismatch")
        with archive.extractfile("gocloudengine/" + COMPOSE) as compose:
            require(compose.read() == (deployment / "compose.yaml").read_bytes(),
                    "install kit Compose differs")
    expected = render((ROOT / COMPOSE).read_text(), version, REPOSITORY).encode()
    require((deployment / "compose.yaml").read_bytes() == expected, "Compose differs from approved source")
    app = archive_image(deployment / (name + "-image.tar.gz"), "gocloudengine:" + version)
    db = archive_image(deployment / f"gocloudengine-db-{version}-linux-amd64.tar",
                       references(version, REPOSITORY)[1])
    for role, graph, runtime_name in (("app", app, "runtime.json"), ("db", db, "deployment-db-runtime.json")):
        check_image_identity(graph, version, revision, role)
        runtime = read_json(directory / runtime_name)
        require(runtime["version"] == version and runtime["binary_equal"] is True
                and runtime["diff_ids"] == graph["diff_ids"] and runtime["labels"] == graph["labels"]
                and runtime["uid"] == graph["user"]
                and runtime["sbom_sha256"] == file_hash(directory / ("image.cdx.json" if role == "app"
                                                                    else "deployment-db.cdx.json")),
                "export or SBOM differs from checked runtime image")
    old_meta = read_json(deployment / "image.json")
    require(old_meta["config_digest"] == app["config"]["digest"]
            and old_meta["archive_manifest_digest"] == app["manifest_digest"]
            and old_meta["revision"] == revision and old_meta["version"] == version,
            "App archive metadata mismatch")
    return {"app": app, "db": db}


def verify_candidate(directory, version, revision):
    references(version, REPOSITORY)
    expected_checkout(revision)
    verify_sboms(directory)
    return verify_archives(directory, version, revision, deployment=directory / "deployment")


def hashlib_file(source):
    import hashlib
    return hashlib.file_digest(source, "sha256").hexdigest()


def verify_build_data(directory, release, graphs=None):
    info = read_json(directory / "build-info.json")
    required_go = re.search(r"^go (\S+)$", (ROOT / "go.mod").read_text(), re.M).group(1)
    require(info["version"] == release.version and info["revision"] == release.revision
            and info["dirty"] is False and info["platform"] == "linux/amd64"
            and info["go"] == "go" + required_go and info["repeated_build_equal"] is True
            and info["tools_lock_sha256"] == file_hash(ROOT / "scripts/ci/tools.lock.json")
            and info["build_flags"] == binary_flags(release.version)
            and info["sbom_sha256"] == {name: file_hash(directory / name) for name in ("go.cdx.json", "browser.cdx.json")},
            "build metadata disagrees with approved source")
    build = read_json(directory / "release-build.json")
    require(build["release"] == release.identity() and build["workflow"] == BUILD_WORKFLOW
            and build["job"] == "candidate" and build["materials"] == material_hashes(),
            "producer metadata/source mismatch")
    require(build["toolchain"]["go"] == info["go"]
            and build["toolchain"]["docker_images"] == read_json(ROOT / "scripts/ci/images.lock.json")
            and build["toolchain"]["platform"] == info["platform"]
            and build["toolchain"]["build_flags"] == binary_flags(release.version)
            and build["toolchain"]["cgo"] == "0" and build["toolchain"]["goamd64"] == "v1",
            "toolchain identity mismatch")
    require(isinstance(build["toolchain"]["docker"], str) and build["toolchain"]["docker"]
            and isinstance(build["toolchain"]["compose"], str) and build["toolchain"]["compose"],
            "missing Docker/Compose versions")
    require(build["security"]["gates"] == {"runtime": "PASS", "test": "PASS", "deployment-db": "PASS"}
            and set(build["security"]["reports"]) ==
            {"summary.json", "deployment-db-vulnerabilities.json", "trivy-db-metadata.json"}
            and all(re.fullmatch(r"[a-f0-9]{64}", digest) for digest in build["security"]["reports"].values()),
            "incomplete security evidence")
    verify_sboms(directory)
    if graphs is None:
        graphs = verify_archives(directory, release.version, release.revision)
    require(build["images"] == graphs and read_json(directory / "db-image.json") == graphs["db"],
            "signed archive graph mismatch")
    return build


def security_evidence(dist):
    source = dist / "security"
    summary = read_json(source / "summary.json")
    require(summary["completed"] is True and all(summary["gates"][gate]["status"] == "PASS"
                for gate in ("runtime", "test")), "runtime/test security gate did not pass")
    for name, digest in summary["report_sha256"].items():
        require(re.fullmatch(r"[A-Za-z0-9.-]+", name) and file_hash(source / name) == digest,
                "security evidence changed")
    db = read_json(source / "deployment-db-vulnerabilities.json")
    require({"alpine", "gobinary"} <= {r["Type"] for r in db["Results"] if r.get("Packages")}
            and not any(v.get("Severity") in ("HIGH", "CRITICAL")
                        for r in db["Results"] for v in (r.get("Vulnerabilities") or [])),
            "deployment DB security report failed")
    return {"gates": {"runtime": "PASS", "test": "PASS", "deployment-db": "PASS"},
            "reports": {name: file_hash(source / name) for name in
                        ("summary.json", "deployment-db-vulnerabilities.json", "trivy-db-metadata.json")}}


def assert_ci_context(release, workflow, event):
    require(os.environ.get("GITHUB_ACTIONS") == "true" and os.environ.get("GITHUB_REPOSITORY") == REPOSITORY
            and os.environ.get("GITHUB_SHA") == release.revision and os.environ.get("GITHUB_REF") == release.ref
            and os.environ.get("GITHUB_WORKFLOW_REF") == REPOSITORY + "/" + workflow + "@" + release.ref
            and os.environ.get("GITHUB_EVENT_NAME") == event and os.environ.get("GITHUB_ACTOR") == "yaretsuo"
            and os.environ.get("GITHUB_TRIGGERING_ACTOR") == "yaretsuo", "unexpected signing workflow context")
    if workflow == BUILD_WORKFLOW:
        require(os.environ.get("GITHUB_RUN_ID") == str(release.run)
                and os.environ.get("GITHUB_RUN_ATTEMPT") == str(release.attempt), "unexpected producer run")


def prepare(dist, directory, release):
    assert_ci_context(release, BUILD_WORKFLOW, "push")
    require(os.environ.get("GITHUB_JOB") == "candidate", "unexpected producer job")
    expected_source(release)
    directory.mkdir()
    for name in release.payload() - {"release-build.json", "db-image.json"}:
        source = dist / name
        if not source.exists():
            source = dist / "deployment" / name
        require(source.is_file() and not source.is_symlink(), "missing producer output: " + name)
        shutil.copyfile(source, directory / name)
    graphs = verify_archives(directory, release.version, release.revision)
    output_json(directory / "db-image.json", graphs["db"])
    output_json(directory / "release-build.json", {
        "release": release.identity(), "workflow": BUILD_WORKFLOW, "job": "candidate",
        "materials": material_hashes(), "images": graphs, "security": security_evidence(dist),
        "toolchain": {"go": command("go", "env", "GOVERSION"), "platform": "linux/amd64",
                      "build_flags": binary_flags(release.version), "cgo": "0", "goamd64": "v1",
                      "docker_images": read_json(ROOT / "scripts/ci/images.lock.json"),
                      "docker": command("docker", "version", "--format", "{{.Server.Version}}"),
                      "compose": command("docker", "compose", "version", "--short")},
    })
    verify_build_data(directory, release, graphs=graphs)
    write_manifest(directory, release)
    verify_manifest(directory, release)


def gh_json(endpoint):
    return decode(subprocess.check_output(["gh", "api", "repos/" + REPOSITORY + "/" + endpoint], timeout=120))


def workflow_path_matches(path, workflow, ref_name, ref_types):
    # REST run attempts can return a bare path or path@ref_name. A qualified
    # GitHub ref must have the same name and an allowed branch/tag namespace.
    if not isinstance(path, str):
        return False
    if path == workflow:
        return True
    if not isinstance(ref_name, str) or not ref_name or "@" in ref_name or ref_name.startswith("refs/"):
        return False
    refs = (ref_name, *(f"refs/{kind}/{ref_name}" for kind in ref_types))
    if path not in {f"{workflow}@{ref}" for ref in refs}:
        return False
    return subprocess.run(["git", "check-ref-format", f"refs/heads/{ref_name}"],
                          stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=30).returncode == 0


def verify_remote_tag(release):
    # A tag name may be annotated, and may have moved since the build.
    ref = gh_json("git/ref/tags/" + release.version)
    require(ref["ref"] == release.ref, "remote release ref differs")
    target = ref["object"]
    for _ in range(5):
        require(bool(re.fullmatch(r"[a-f0-9]{40}", target["sha"])), "invalid remote Git object")
        if target["type"] == "commit":
            require(target["sha"] == release.revision, "remote release tag moved")
            return
        require(target["type"] == "tag", "unexpected remote Git object type")
        target = gh_json("git/tags/" + target["sha"])["object"]
    raise ValueError("too many annotated tag indirections")


def audit_run(release, selected=None):
    """The separately approved security audit must cover this exact commit."""
    if selected is None:
        runs = gh_json("actions/workflows/security.yml/runs?event=workflow_dispatch"
                       "&head_sha=" + release.revision + "&per_page=100")["workflow_runs"]
        require(runs, "no standalone security audit for approved SHA")
        run_id, attempt = runs[0]["id"], runs[0]["run_attempt"]
    else:
        run_id, attempt = selected["run_id"], selected["run_attempt"]
    require(type(run_id) is int and run_id > 0 and type(attempt) is int and attempt > 0,
            "invalid security audit run")
    endpoint = f"actions/runs/{run_id}/attempts/{attempt}"
    run = gh_json(endpoint)
    require(run["id"] == run_id and run["run_attempt"] == attempt
            # The audit contract permits a branch or tag at the approved SHA.
            and workflow_path_matches(run["path"], SECURITY_WORKFLOW, run.get("head_branch"), ("heads", "tags"))
            and run["head_sha"] == release.revision and run["event"] == "workflow_dispatch"
            and run["head_repository"]["full_name"] == REPOSITORY and run["actor"]["login"] == "yaretsuo"
            and run["triggering_actor"]["login"] == "yaretsuo" and run["status"] == "completed"
            and run["conclusion"] == "success", "standalone security audit did not succeed on approved SHA")
    jobs = gh_json(endpoint + "/jobs?per_page=100")
    job, = jobs["jobs"]
    steps = {step["name"]: step["conclusion"] for step in job["steps"]}
    require(jobs["total_count"] == 1 and job["name"] == "audit" and job["head_sha"] == release.revision
            and job["run_id"] == run_id and job.get("run_attempt", attempt) == attempt
            and job["conclusion"] == "success" and all(steps.get(gate) == "success" for gate in AUDIT_GATES),
            "standalone security gates did not succeed")
    return {"run_id": run_id, "run_attempt": attempt, "job_id": job["id"],
            "gates": {gate: steps[gate] for gate in AUDIT_GATES}}


def producer_run(release, completed, audit=None):
    endpoint = f"actions/runs/{release.run}/attempts/{release.attempt}"
    run = gh_json(endpoint)
    require(run["id"] == release.run and run["run_attempt"] == release.attempt
            and run["head_sha"] == release.revision and run["head_branch"] == release.version
            and run["event"] == "push"
            and workflow_path_matches(run["path"], BUILD_WORKFLOW, release.version, ("tags",))
            and run["head_repository"]["full_name"] == REPOSITORY
            and run["actor"]["login"] == "yaretsuo" and run["triggering_actor"]["login"] == "yaretsuo",
            "GitHub producer run identity mismatch")
    if completed:
        require(run["status"] == "completed" and run["conclusion"] == "success", "producer workflow did not succeed")
    jobs = gh_json(endpoint + "/jobs?per_page=100")
    # The attempt-specific jobs endpoint identifies the attempt. The public
    # job schema guarantees run_id but does not require run_attempt.
    require(jobs["total_count"] == len(jobs["jobs"])
            and all(j["run_id"] == release.run and j["head_sha"] == release.revision
                    and j.get("run_attempt", release.attempt) == release.attempt for j in jobs["jobs"]),
            "incomplete or mismatched producer job inventory")
    candidates = [job for job in jobs["jobs"] if job["name"] == "candidate"]
    require(len(candidates) == 1, "missing producer job")
    job = candidates[0]
    require(job["status"] == "completed" and job["conclusion"] == "success",
            "producer job did not succeed")
    ci = {j["name"].removeprefix("verify / "): j["conclusion"] for j in jobs["jobs"]
          if j["name"].startswith("verify / ")}
    required_ci = dict.fromkeys(CI_JOBS, "success")
    require(ci == required_ci, "required CI jobs did not succeed")
    steps = {step["name"]: step["conclusion"] for step in job["steps"]}
    require(all(steps.get(name) == "success" for name in GATE_STEPS), "required producer gates did not succeed")
    return {"job_id": job["id"], "started": job["started_at"], "finished": job["completed_at"],
            "ci": ci, "gates": {name: steps[name] for name in GATE_STEPS},
            "audit": audit_run(release, audit)}


def download_artifact(release, kind, artifact_id, directory):
    metadata = gh_json(f"actions/artifacts/{artifact_id}")
    run = metadata["workflow_run"]
    require(metadata["id"] == artifact_id and metadata["name"] == release.artifact_name(kind)
            and metadata["expired"] is False and run["id"] == release.run
            and run["head_sha"] == release.revision and DIGEST.fullmatch(metadata["digest"]),
            "GitHub artifact identity mismatch")
    directory.mkdir()
    with tempfile.TemporaryDirectory(prefix="gce-release-download-") as temp:
        path = Path(temp) / "payload.zip"
        with path.open("wb") as target:
            execute(["gh", "api", f"repos/{REPOSITORY}/actions/artifacts/{artifact_id}/zip"], stdout=target)
        require("sha256:" + file_hash(path) == metadata["digest"], "GitHub artifact transport digest mismatch")
        names = release.payload() | {SUMS}
        if kind == "signed":
            names |= {SIGNATURE, PROVENANCE}
        with zipfile.ZipFile(path) as archive:
            entries = archive.infolist()
            require(len(entries) == len(names) and {e.filename for e in entries} == names
                    and all(not e.is_dir() and not stat.S_ISLNK(e.external_attr >> 16) for e in entries),
                    "unexpected GitHub artifact file set")
            for entry in entries:
                with archive.open(entry) as source, (directory / entry.filename).open("xb") as target:
                    shutil.copyfileobj(source, target, 1 << 20)
    return {"id": artifact_id, "digest": metadata["digest"]}


def predicate(release, build, producer, artifact):
    return {
        "buildDefinition": {
            "buildType": BUILD_TYPE,
            "externalParameters": release.identity(),
            "internalParameters": {"workflow": BUILD_WORKFLOW, "job": "candidate", "toolchain": build["toolchain"],
                                   "security": build["security"], "artifact": artifact},
            "resolvedDependencies": [{"uri": "git+https://github.com/" + REPOSITORY,
                                      "digest": {"gitCommit": release.revision}}] +
                                    [{"uri": name, "digest": {"sha256": digest}}
                                     for name, digest in sorted(build["materials"].items())],
        },
        "runDetails": {
            "builder": {"id": "https://github.com/" + REPOSITORY + "/" + BUILD_WORKFLOW + "@" + release.ref},
            "metadata": {"invocationId": f"https://github.com/{REPOSITORY}/actions/runs/{release.run}/attempts/{release.attempt}",
                         "startedOn": producer["started"], "finishedOn": producer["finished"]},
            "byproducts": [{"name": "producer-verdicts", "annotations": producer}],
        },
    }


def policy(release, workflow, event):
    require((workflow, event) in ((BUILD_WORKFLOW, "push"), (FINAL_WORKFLOW, "workflow_dispatch")),
            "unexpected release signing policy")
    # The historical GitHub-specific OIDs are deprecated. Cosign checks SAN
    # and issuer; verify_certificate_claims checks the modern Fulcio OIDs,
    # including repository, SHA, trigger, ref and immutable run invocation.
    return ["--certificate-identity", "https://github.com/" + REPOSITORY + "/" + workflow + "@" + release.ref,
            "--certificate-oidc-issuer", ISSUER, "--rekor-threshold=1"]


def der_utf8(value):
    data = value.encode("utf-8")
    n = len(data)
    if n < 128:
        length = bytes([n])
    else:
        raw = n.to_bytes((n.bit_length() + 7) // 8, "big")
        length = bytes([128 + len(raw)]) + raw
    return (b"\x0c" + length + data).hex().upper()


def verify_certificate_claims(bundle_path, workflow, ref, revision, event, run, attempt):
    """Match modern Fulcio CI extensions from the certificate Cosign verified."""
    bundle = read_json(bundle_path)
    require(bundle["mediaType"] == "application/vnd.dev.sigstore.bundle.v0.3+json",
            "expected Sigstore v0.3 bundle")
    cert = base64.b64decode(bundle["verificationMaterial"]["certificate"]["rawBytes"], validate=True)
    require(len(cert) <= 64 << 10, "oversized certificate")
    parsed = subprocess.check_output(["openssl", "asn1parse", "-inform", "DER", "-i"],
                                     input=cert, timeout=30).decode().splitlines()
    identity = "https://github.com/" + REPOSITORY + "/" + workflow + "@" + ref
    expected = {8: ISSUER, 9: identity, 10: revision, 11: "github-hosted",
                12: "https://github.com/" + REPOSITORY, 13: revision, 14: ref,
                18: identity, 19: revision, 20: event,
                21: f"https://github.com/{REPOSITORY}/actions/runs/{run}/attempts/{attempt}", 22: "private"}
    for number, value in expected.items():
        oid = "1.3.6.1.4.1.57264.1." + str(number)
        matches = [i for i, line in enumerate(parsed)
                   if re.search(r"d=5\s+.*prim:\s+OBJECT\s+:" + re.escape(oid) + r"$", line)]
        require(len(matches) == 1, "missing or repeated Fulcio claim " + oid)
        line = parsed[matches[0] + 1]
        require(bool(re.search(r"d=5\s+.*prim:\s+OCTET STRING\s+\[HEX DUMP\]:"
                               + der_utf8(value) + r"$", line)), "Fulcio claim mismatch " + oid)


def verify_keyless(directory, subject, bundle, release, workflow, event, attestation=False):
    for name in (subject, bundle):
        path = directory / name
        require(path.is_file() and not path.is_symlink(), "missing required proof: " + name)
    material = read_json(directory / bundle)
    require(material.get("mediaType") == "application/vnd.dev.sigstore.bundle.v0.3+json"
            and "certificate" in material["verificationMaterial"]
            and "publicKey" not in material["verificationMaterial"]
            and "x509CertificateChain" not in material["verificationMaterial"], "unexpected Sigstore key material")
    flags = policy(release, workflow, event)
    if attestation:
        flags += ["--type", SLSA, "--check-claims=true"]
    execute([str(install("cosign")), "verify-blob-attestation" if attestation else "verify-blob",
             *flags, "--bundle", bundle, subject], cwd=directory)
    if workflow == BUILD_WORKFLOW:
        run, attempt = release.run, release.attempt
    else:
        finalizer = read_json(directory / OCI_MAP)["finalizer"]
        run, attempt = finalizer["run_id"], finalizer["run_attempt"]
    verify_certificate_claims(directory / bundle, workflow, release.ref, release.revision, event, run, attempt)


def verify_predicate(directory, release, build, expected_producer=None, expected_artifact=None):
    # Parse only after Cosign verifies the DSSE envelope against the exact subject.
    bundle = read_json(directory / PROVENANCE)
    require(bundle["mediaType"] == "application/vnd.dev.sigstore.bundle.v0.3+json",
            "unexpected Sigstore bundle format")
    envelope = bundle["dsseEnvelope"]
    require(envelope["payloadType"] == "application/vnd.in-toto+json" and len(envelope["signatures"]) == 1,
            "unexpected DSSE envelope")
    statement = decode(base64.b64decode(envelope["payload"], validate=True))
    require(statement["_type"] in ("https://in-toto.io/Statement/v1", "https://in-toto.io/Statement/v0.1")
            and statement["predicateType"] == SLSA
            and statement["subject"] == [{"name": SUMS, "digest": {"sha256": file_hash(directory / SUMS)}}],
            "provenance type or subject mismatch")
    actual = statement["predicate"]
    producer = actual["runDetails"]["byproducts"][0]["annotations"]
    artifact = actual["buildDefinition"]["internalParameters"]["artifact"]
    require(set(producer) == {"job_id", "started", "finished", "ci", "gates", "audit"}
            and type(producer["job_id"]) is int and producer["job_id"] > 0
            and all(isinstance(producer[field], str) and producer[field].endswith("Z") for field in ("started", "finished"))
            and datetime.fromisoformat(producer["started"]) <= datetime.fromisoformat(producer["finished"])
            and producer["ci"] == dict.fromkeys(CI_JOBS, "success")
            and producer["gates"] == dict.fromkeys(GATE_STEPS, "success"), "missing successful producer gates")
    audit = producer["audit"]
    require(set(audit) == {"run_id", "run_attempt", "job_id", "gates"}
            and all(type(audit[name]) is int and audit[name] > 0 for name in ("run_id", "run_attempt", "job_id"))
            and audit["gates"] == dict.fromkeys(AUDIT_GATES, "success"), "missing standalone audit provenance")
    require(set(artifact) == {"id", "digest"} and type(artifact["id"]) is int
            and artifact["id"] > 0 and DIGEST.fullmatch(artifact["digest"]), "missing producer artifact digest")
    require(actual == predicate(release, build, producer, artifact), "provenance predicate mismatch")
    if expected_producer is not None:
        require(producer == expected_producer, "producer evidence differs from GitHub")
    if expected_artifact is not None:
        require(artifact == expected_artifact, "producer artifact differs from GitHub")
    return actual


def verify_build(directory, release, with_oci=False, expected_producer=None):
    layout(directory, release.payload() | {SUMS, SIGNATURE, PROVENANCE}
           | ({OCI_MAP, OCI_SIGNATURE} if with_oci else set()))
    verify_keyless(directory, SUMS, SIGNATURE, release, BUILD_WORKFLOW, "push")
    verify_keyless(directory, SUMS, PROVENANCE, release, BUILD_WORKFLOW, "push", attestation=True)
    verify_manifest(directory, release)
    build = verify_build_data(directory, release)
    verified = verify_predicate(directory, release, build, expected_producer)
    return build, verified


def verify_online_build(directory, release, completed, with_oci=False):
    verify_remote_tag(release)
    build, verified = verify_build(directory, release, with_oci=with_oci)
    producer = verified["runDetails"]["byproducts"][0]["annotations"]
    require(producer_run(release, completed, audit=producer["audit"]) == producer,
            "producer proof disagrees with actual GitHub job or security audit")
    artifact = verified["buildDefinition"]["internalParameters"]["artifact"]
    observed = gh_json(f"actions/artifacts/{artifact['id']}")
    require(observed["workflow_run"]["id"] == release.run and observed["name"] == release.artifact_name("payload")
            and observed["digest"] == artifact["digest"], "producer artifact proof disagrees with GitHub")
    return build


def sign_build(directory, release, artifact_id):
    assert_ci_context(release, BUILD_WORKFLOW, "push")
    require(os.environ.get("GITHUB_JOB") == "sign", "unexpected signer job")
    expected_source(release)
    verify_remote_tag(release)
    producer = producer_run(release, completed=False)
    artifact = download_artifact(release, "payload", artifact_id, directory)
    layout(directory, release.payload() | {SUMS})
    verify_manifest(directory, release)
    build = verify_build_data(directory, release)
    with tempfile.TemporaryDirectory(prefix="gce-provenance-") as temp:
        path = Path(temp) / "predicate.json"
        output_json(path, predicate(release, build, producer, artifact))
        cosign = str(install("cosign"))
        execute([cosign, "sign-blob", "--yes", "--oidc-provider", "github-actions",
                 "--bundle", SIGNATURE, SUMS], cwd=directory)
        execute([cosign, "attest-blob", "--yes", "--oidc-provider", "github-actions",
                 "--type", "slsaprovenance1", "--predicate", str(path),
                 "--bundle", PROVENANCE, SUMS], cwd=directory)
    verify_keyless(directory, SUMS, SIGNATURE, release, BUILD_WORKFLOW, "push")
    verify_keyless(directory, SUMS, PROVENANCE, release, BUILD_WORKFLOW, "push", attestation=True)
    verify_predicate(directory, release, build, producer, artifact)


def verify_registry(directory, release, build, digests, phase, registry):
    require(set(digests) == {"app", "db", "stack"}
            and all(isinstance(digest, str) and DIGEST.fullmatch(digest) for digest in digests.values()), "invalid OCI digest set")
    tag = release.stage if phase == "staged" else release.version
    repos = registry_names()
    result = {}
    for role in ("app", "db"):
        image = registry.image(repos[role], tag, digests[role])
        check_image_identity(image, release.version, release.revision, role)
        expected = build["images"][role]
        require(image["config"]["digest"] == expected["config"]["digest"]
                and image["config"]["size"] == expected["config"]["size"]
                and image["diff_ids"] == expected["diff_ids"],
                "registry image differs from signed archive: " + role)
        result[role] = image
    pins = (digests["app"], digests["db"])
    compose = pinned_compose((directory / "compose.yaml").read_bytes(), release.version, pins)
    result["stack"] = registry.stack(repos["stack"], tag, digests["stack"], compose, release.version, pins)
    # Detect a tag change during the longer graph verification.
    for role, repo in repos.items():
        registry.top(repo, tag, digests[role])
    return result


def registry_record(directory, release, images, finalizer):
    return {"release": release.identity(), "build_manifest_sha256": file_hash(directory / SUMS),
            "repositories": registry_names(), "staging_tag": release.stage, "version_tag": release.version,
            "images": images, "finalizer": finalizer}


def verified_compose(directory, release, record):
    images = record["images"]
    pins = tuple(images[role]["manifest_digest"] for role in ("app", "db"))
    compose = pinned_compose((directory / "compose.yaml").read_bytes(), release.version, pins)
    require(images["stack"]["layer"]["digest"] == sha(compose)
            and images["stack"]["layer"]["size"] == len(compose), "signed Stack bytes mismatch")
    return compose


def sign_registry(directory, release, signed_artifact_id, digests):
    assert_ci_context(release, FINAL_WORKFLOW, "workflow_dispatch")
    require(os.environ.get("GITHUB_JOB") == "finalize", "unexpected registry signer job")
    expected_source(release)
    artifact = download_artifact(release, "signed", signed_artifact_id, directory)
    build = verify_online_build(directory, release, completed=True)
    images = verify_registry(directory, release, build, digests, "staged", Registry())
    finalizer = {"workflow": FINAL_WORKFLOW, "run_id": int(os.environ["GITHUB_RUN_ID"]),
                 "run_attempt": int(os.environ["GITHUB_RUN_ATTEMPT"]), "signed_artifact": artifact}
    output_json(directory / OCI_MAP, registry_record(directory, release, images, finalizer))
    execute([str(install("cosign")), "sign-blob", "--yes", "--oidc-provider", "github-actions",
             "--bundle", OCI_SIGNATURE, OCI_MAP], cwd=directory)
    verify_keyless(directory, OCI_MAP, OCI_SIGNATURE, release, FINAL_WORKFLOW, "workflow_dispatch")


def verify_registry_map(directory, release, build=None):
    if build is None:
        build, _ = verify_build(directory, release, with_oci=True)
    verify_keyless(directory, OCI_MAP, OCI_SIGNATURE, release, FINAL_WORKFLOW, "workflow_dispatch")
    record = read_json(directory / OCI_MAP)
    finalizer = record["finalizer"]
    require(set(finalizer) == {"workflow", "run_id", "run_attempt", "signed_artifact"}
            and set(finalizer["signed_artifact"]) == {"id", "digest"}
            and finalizer["workflow"] == FINAL_WORKFLOW and type(finalizer["run_id"]) is int
            and finalizer["run_id"] > 0 and type(finalizer["run_attempt"]) is int
            and finalizer["run_attempt"] > 0 and type(finalizer["signed_artifact"]["id"]) is int
            and finalizer["signed_artifact"]["id"] > 0
            and DIGEST.fullmatch(finalizer["signed_artifact"]["digest"]), "invalid finalizer identity")
    images = record["images"]
    require(set(images) == {"app", "db", "stack"}, "incomplete signed OCI registry map")
    require(record == registry_record(directory, release, images, finalizer), "OCI map release linkage mismatch")
    for role in ("app", "db"):
        image = images[role]
        expected = build["images"][role]
        check_image_identity(image, release.version, release.revision, role)
        require(image["config"]["digest"] == expected["config"]["digest"]
                and image["config"]["size"] == expected["config"]["size"]
                and image["diff_ids"] == expected["diff_ids"], "OCI map differs from signed image archive")
    digests = {role: image["manifest_digest"] for role, image in images.items()}
    require(all(DIGEST.fullmatch(digest) for digest in digests.values()), "invalid signed OCI digest")
    pins = (digests["app"], digests["db"])
    verified_compose(directory, release, record)
    verify({"services": {name: {"image": ref} for name, ref in images["stack"]["services"].items()}},
           release.version, REPOSITORY, pins)
    return record, build


def verify_release(directory, release, phase, registry=None, build=None):
    record, build = verify_registry_map(directory, release, build)
    registry = registry or Registry()
    images = record["images"]
    digests = {role: image["manifest_digest"] for role, image in images.items()}
    actual = verify_registry(directory, release, build, digests, phase, registry)
    require(actual == images, "registry differs from signed OCI map")
    return record


def export_compose(directory, release, output, registry=None):
    require(not output.resolve().is_relative_to(directory.resolve()),
            "write the online Compose outside the signed payload directory")
    record = verify_release(directory, release, "published", registry)
    compose = verified_compose(directory, release, record)
    with output.open("xb") as target:
        target.write(compose)
    return sha(compose)


def release_confirmation(release, confirmation):
    require(confirmation == release.version + "@" + release.revision,
            "explicit owner confirmation must match version@revision")


def free_tags(registry, release, staged):
    for repository in registry_names().values():
        tags = registry.tags(repository)
        require(release.version not in tags and (not staged or release.stage not in tags),
                "refusing to overwrite an existing registry tag")


def stage_release(directory, release, confirmation):
    release_confirmation(release, confirmation)
    expected_source(release)
    build = verify_online_build(directory, release, completed=True)
    registry = Registry()
    free_tags(registry, release, staged=True)
    repos = registry_names()
    app, db = references(release.version, REPOSITORY)
    sources = {"app": ("gocloudengine:" + release.version,
                       f"gocloudengine-{release.version}-linux-amd64-image.tar.gz"),
               "db": (db, f"gocloudengine-db-{release.version}-linux-amd64.tar")}
    # This operator command uses a disposable Docker store. Do not silently
    # replace pre-existing local tags when loading the signed archives.
    local_tags = {tag for tag in command("docker", "image", "ls", "--format", "{{.Repository}}:{{.Tag}}").splitlines()}
    require(not local_tags.intersection({app, db, sources["app"][0],
                                         *(repo + ":" + release.stage for repo in repos.values())}),
            "use an empty local release tag namespace")
    digests = {}
    for role, (source, filename) in sources.items():
        execute(["docker", "image", "load", "-i", str(directory / filename)])
        info = decode(subprocess.check_output(["docker", "image", "inspect", source], timeout=120))[0]
        expected = build["images"][role]
        require(info["RootFS"]["Layers"] == expected["diff_ids"]
                and info["Config"]["Labels"] == expected["labels"], "loaded image differs from signed archive")
        ref = repos[role] + ":" + release.stage
        execute(["docker", "image", "tag", source, ref])
        execute(["docker", "image", "push", ref])
        digests[role] = sha(registry.manifest(ref))
        loaded = registry.image(repos[role], release.stage, digests[role])
        require(loaded["config"]["digest"] == expected["config"]["digest"]
                and loaded["config"]["size"] == expected["config"]["size"]
                and loaded["diff_ids"] == expected["diff_ids"],
                "staged image differs from signed archive")
    pins = (digests["app"], digests["db"])
    pinned = pinned_compose((directory / "compose.yaml").read_bytes(), release.version, pins)
    with tempfile.TemporaryDirectory(prefix="gce-release-stage-") as temp:
        path = Path(temp) / "compose.yaml"
        path.write_bytes(pinned)
        compose_model(path, release.version, pins)
        ref = repos["stack"] + ":" + release.stage
        # Compose gets the canonical pinned file with no caller .env overrides.
        env = {name: os.environ[name] for name in ("PATH", "HOME", "DOCKER_CONFIG") if name in os.environ}
        execute(["docker", "compose", "--env-file", "/dev/null", "-f", str(path),
                 "--profile", "ops", "publish", "--oci-version", "1.1", "--yes", ref], cwd=temp, env=env)
        digests["stack"] = sha(registry.manifest(ref))
        registry.stack(repos["stack"], release.stage, digests["stack"], pinned, release.version, pins)
    # Recheck all staged bytes and record the precise digests for owner dispatch.
    verify_registry(directory, release, build, digests, "staged", registry)
    print(json.dumps(digests, sort_keys=True))


def finalizer_run(release, record):
    finalizer = record["finalizer"]
    run = gh_json(f"actions/runs/{finalizer['run_id']}/attempts/{finalizer['run_attempt']}")
    require(run["id"] == finalizer["run_id"] and run["run_attempt"] == finalizer["run_attempt"]
            and workflow_path_matches(run["path"], FINAL_WORKFLOW, release.version, ("tags",))
            and run["event"] == "workflow_dispatch"
            and run["head_sha"] == release.revision and run["head_branch"] == release.version
            and run["head_repository"]["full_name"] == REPOSITORY and run["status"] == "completed"
            and run["conclusion"] == "success" and run["actor"]["login"] == "yaretsuo"
            and run["triggering_actor"]["login"] == "yaretsuo", "finalizer workflow did not succeed")
    artifact = gh_json(f"actions/artifacts/{finalizer['signed_artifact']['id']}")
    require(artifact["workflow_run"]["id"] == release.run and artifact["name"] == release.artifact_name("signed")
            and artifact["digest"] == finalizer["signed_artifact"]["digest"], "finalizer input artifact mismatch")


def release_notes(release):
    # Select only the approved version's section from the trusted source.
    # The complete historical notes remain in the signed installation kit.
    text = (ROOT / "docs/RELEASE_NOTES.md").read_text(encoding="utf-8")
    sections = [section.partition("\n")[2].strip()
                for section in re.split(r"^## ", text, flags=re.M)[1:]
                if section.partition("\n")[0] == release.version]
    require(len(sections) == 1 and sections[0], "missing or ambiguous release notes for approved version")
    return sections[0]


def publish_release(directory, release, confirmation):
    release_confirmation(release, confirmation)
    expected_source(release)
    notes = release_notes(release)
    build = verify_online_build(directory, release, completed=True, with_oci=True)
    registry = Registry()
    record = verify_release(directory, release, "staged", registry, build=build)
    finalizer_run(release, record)
    compose = verified_compose(directory, release, record)
    docs = f"https://github.com/{REPOSITORY}/blob/{release.revision}/docs"
    notes += ("\n\n### Online installation\n\n"
              f"[Verify the published release and OCI mapping]({docs}/RELEASE_VERIFICATION.md#online-installation-compose) "
              "before installation. "
              "Copy the following verified configuration into `compose.yaml` in a new directory "
              "and check its SHA-256 against the independently verified Stack layer digest. "
              f"Run `docker compose up -d`. Once ready, run `docker compose exec app /app setup-token`. See the [installation guide]({docs}/DOCKER_DEPLOYMENT.md#online-installation) "
              "for readiness and first setup.\n\n"
              f"Compose digest: `{sha(compose)}`\n\n```yaml\n{compose.decode('utf-8')}```\n")
    free_tags(registry, release, staged=False)
    # Require the release to be absent before moving any final tag. API errors
    # (including permission failures) propagate rather than mean "absent".
    releases = decode(subprocess.check_output(
        ["gh", "release", "list", "--repo", REPOSITORY, "--limit", "1000", "--json", "tagName"], timeout=120))
    require(len(releases) < 1000 and not any(item["tagName"] == release.version for item in releases),
            "release already exists or release enumeration is incomplete")
    for role, repo in registry_names().items():
        digest = record["images"][role]["manifest_digest"]
        registry.top(repo, release.stage, digest)
        require(release.version not in registry.tags(repo), "final version tag appeared during promotion")
        registry.tag(repo, digest, release.version)
        registry.top(repo, release.version, digest)
    verify_release(directory, release, "published", registry)
    delivery_names = release.payload() | {SUMS, SIGNATURE, PROVENANCE, OCI_MAP, OCI_SIGNATURE}
    layout(directory, delivery_names)
    assets = sorted(str(directory / name) for name in delivery_names)
    execute(["gh", "release", "create", release.version, "--repo", REPOSITORY, "--verify-tag",
             "--draft", "--title", release.version, "--notes", notes, *assets])
    with tempfile.TemporaryDirectory(prefix="gce-release-draft-") as temp:
        execute(["gh", "release", "download", release.version, "--repo", REPOSITORY, "--dir", temp])
        downloaded = Path(temp)
        layout(downloaded, delivery_names)
        for name in delivery_names:
            require(file_hash(directory / name) == file_hash(downloaded / name), "draft release asset mismatch")
        downloaded_record, _ = verify_registry_map(downloaded, release)
        require(downloaded_record == record, "draft release proof differs from approved registry map")
    # Keep the draft if any of the preceding checks failed. The caller has
    # explicitly approved final publication of this version and revision.
    for role, repo in registry_names().items():
        registry.top(repo, release.version, record["images"][role]["manifest_digest"])
    verify_remote_tag(release)
    execute(["gh", "release", "edit", release.version, "--repo", REPOSITORY, "--draft=false"])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation", choices=("verify-candidate", "prepare", "sign-build", "verify-build", "verify-signed-run", "sign-registry",
                                             "verify-release", "verify-offline", "stage", "publish"))
    parser.add_argument("--version", required=True)
    parser.add_argument("--revision", required=True)
    parser.add_argument("--run-id", required=True, type=int)
    parser.add_argument("--run-attempt", required=True, type=int)
    parser.add_argument("--directory", required=True, type=Path)
    parser.add_argument("--dist", type=Path)
    parser.add_argument("--artifact-id", type=int)
    parser.add_argument("--app-digest")
    parser.add_argument("--db-digest")
    parser.add_argument("--stack-digest")
    parser.add_argument("--phase", choices=("staged", "published"))
    parser.add_argument("--compose-output", type=Path,
                        help="export verified published Stack bytes outside the signed payload")
    parser.add_argument("--confirm")
    args = parser.parse_args()
    if args.compose_output is not None and (args.operation != "verify-release" or args.phase != "published"):
        parser.error("--compose-output requires verify-release --phase published")
    directory = args.directory.absolute()
    if args.operation == "verify-candidate":
        require(args.run_id > 0 and args.run_attempt > 0, "expected positive run and attempt")
        graphs = verify_candidate(directory, args.version, args.revision)
        print(json.dumps({"version": args.version, "revision": args.revision, "run_id": args.run_id,
                          "run_attempt": args.run_attempt, "images": graphs}, sort_keys=True))
        print("PASS: verify-candidate")
        return
    release = Release(args.version, args.revision, args.run_id, args.run_attempt)
    if args.operation == "prepare":
        require(args.dist is not None, "producer dist required")
        prepare(args.dist, directory, release)
    elif args.operation == "sign-build":
        require(args.artifact_id is not None and args.artifact_id > 0, "producer artifact ID required")
        sign_build(directory, release, args.artifact_id)
    elif args.operation == "verify-signed-run":
        require(args.artifact_id is not None and args.artifact_id > 0, "signed artifact ID required")
        expected_source(release)
        download_artifact(release, "signed", args.artifact_id, directory)
        verify_online_build(directory, release, completed=False)
    elif args.operation == "sign-registry":
        require(args.artifact_id is not None and args.artifact_id > 0, "signed artifact ID required")
        sign_registry(directory, release, args.artifact_id,
                      {"app": args.app_digest, "db": args.db_digest, "stack": args.stack_digest})
    elif args.operation == "verify-build":
        expected_source(release)
        verify_build(directory, release)
    elif args.operation == "verify-offline":
        expected_source(release)
        verify_registry_map(directory, release)
    elif args.operation == "verify-release":
        require(args.phase is not None, "registry verification phase required")
        expected_source(release)
        if args.compose_output is None:
            verify_release(directory, release, args.phase)
        else:
            digest = export_compose(directory, release, args.compose_output)
            print("Verified online Compose digest:", digest)
    elif args.operation == "stage":
        stage_release(directory, release, args.confirm)
    else:
        publish_release(directory, release, args.confirm)
    print("PASS:", args.operation)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, TypeError, IndexError, subprocess.SubprocessError, tarfile.TarError,
            zipfile.BadZipFile) as error:
        raise SystemExit("release trust check failed: " + str(error))
