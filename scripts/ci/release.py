#!/usr/bin/env python3
"""Local release-candidate build, never publishes. CI must use a clean checkout."""
import argparse
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile

from tools import ROOT, install
from assets import check as check_assets


def command(args, **kwargs):
    return subprocess.check_output(args, cwd=ROOT, text=True, timeout=300, **kwargs).strip()


def digest(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def checksums(output):
    entries = []
    for path in sorted(output.rglob("*")):
        if path.is_file() and path != output/"SHA256SUMS":
            entries.append(digest(path)+"  "+str(path.relative_to(output)))
    (output/"SHA256SUMS").write_text("\n".join(entries)+"\n")
    for line in entries:
        want, name = line.split("  ",1)
        if digest(output/name) != want:
            raise RuntimeError("release checksum verification failed")


def binary_flags(version):
    return ["-mod=readonly", "-trimpath", "-buildvcs=false",
            "-ldflags=-s -w -buildid= -X main.Version="+version]


def build(args):
    version = re.search(r"^go (\S+)$", (ROOT/"go.mod").read_text(), re.M).group(1)
    actual = command(["go", "env", "GOVERSION"])
    if actual != "go"+version:
        raise RuntimeError("release requires official go"+version+", got "+actual)
    revision = command(["git", "rev-parse", "HEAD"])
    dirty = bool(command(["git", "status", "--porcelain"]))
    if dirty and not args.allow_dirty:
        raise RuntimeError("release requires a clean checkout; --allow-dirty is local dry-run only")
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._+-]{0,100}", args.version):
        raise RuntimeError("invalid release version")
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=True)
    if any(output.iterdir()):
        raise RuntimeError("release output must be empty (prevents stale artifact checksums)")
    epoch = int(command(["git", "show", "-s", "--format=%ct", revision]))
    environment = dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH="amd64", GOAMD64="v1", GOEXPERIMENT="", GOENV="off", GOWORK="off", GOFLAGS="-mod=readonly", GOTOOLCHAIN="local", SOURCE_DATE_EPOCH=str(epoch))
    binary = output/"app-linux-amd64"
    command(["go", "build", *binary_flags(args.version),
             "-o", str(binary), "./cmd/app"], env=environment)
    if command([str(binary), "version"]) != args.version:
        raise RuntimeError("binary version stamp mismatch")
    # Build a second time, comparing bytes. Reproducibility is scoped to the
    # same source/platform/toolchain, not future vulnerability DB snapshots.
    second = output/".second"
    command(["go", "build", *binary_flags(args.version),
             "-o", str(second), "./cmd/app"], env=environment)
    if binary.read_bytes() != second.read_bytes():
        raise RuntimeError("repeated binary builds differ")
    second.unlink()
    with (output/("gocloudengine-"+args.version+"-linux-amd64.tar.gz")).open("wb") as raw:
        with gzip.GzipFile(filename="", fileobj=raw, mode="wb", mtime=0) as compressed:
            with tarfile.open(fileobj=compressed, mode="w", format=tarfile.USTAR_FORMAT) as archive:
                for name, data, mode in [("app", binary.read_bytes(),0o755), ("LICENSE", (ROOT/"LICENSE").read_bytes(),0o644)]:
                    entry = tarfile.TarInfo(name)
                    entry.size,entry.mode,entry.mtime = len(data),mode,epoch
                    archive.addfile(entry, io.BytesIO(data))
    (output/"browser.cdx.json").write_text(json.dumps(check_assets(),indent=2)+"\n")
    command([str(install("syft")), "scan", "file:"+str(binary), "-o", "cyclonedx-json="+str(output/"go.cdx.json")])
    (output/"build-info.json").write_text(json.dumps({"version":args.version,"revision":revision,"dirty":dirty,
        "go":actual,"source_date_epoch":epoch,"platform":"linux/amd64","repeated_build_equal":True,
        "build_flags":binary_flags(args.version),
        "sbom_sha256":{name:digest(output/name) for name in ("go.cdx.json","browser.cdx.json")},
        "tools_lock_sha256":digest(ROOT/"scripts/ci/tools.lock.json")},indent=2)+"\n")
    checksums(output)
    print("PASS: reproducible linux/amd64 binary, archive, build metadata, Go/browser SBOM and checksums")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True)
    parser.add_argument("--output", type=Path, default=ROOT/"dist")
    parser.add_argument("--allow-dirty", action="store_true")
    args = parser.parse_args()
    build(args)
