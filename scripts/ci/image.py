#!/usr/bin/env python3
"""Verify the final nonroot runtime; export image SBOM (no registry push)."""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import tempfile

from tools import ROOT, install


def run(args):
    return subprocess.check_output(args, cwd=ROOT, text=True, timeout=300).strip()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--output", type=Path, default=ROOT/"artifacts/image")
    parser.add_argument("--binary", type=Path)
    args = parser.parse_args()
    args.output.mkdir(parents=True, exist_ok=True)
    image = json.loads(run(["docker", "image", "inspect", args.image]))[0]
    config = image["Config"]
    if config["User"] != "65532:65532" or config["Entrypoint"] != ["/app"]:
        raise RuntimeError("unexpected nonroot runtime contract")
    version = run(["docker", "run", "--rm", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges",
                   "--pids-limit=64", "--memory=256m", "--cpus=1", args.image, "version"])
    if version != args.version:
        raise RuntimeError("container version stamp mismatch")
    if args.binary:
        container = run(["docker", "create", args.image, "version"])
        try:
            with tempfile.TemporaryDirectory(prefix="gce-image-") as directory:
                target = Path(directory)/"app"
                run(["docker", "cp", container+":/app", str(target)])
                if hashlib.sha256(target.read_bytes()).digest() != hashlib.sha256(args.binary.read_bytes()).digest():
                    raise RuntimeError("release/container binary bytes differ")
        finally:
            run(["docker", "rm", "-v", container])
    run([str(install("syft")), "scan", "docker:"+args.image, "-o", "cyclonedx-json="+str(args.output/"image.cdx.json")])
    (args.output/"runtime.json").write_text(json.dumps({"image_id":image["Id"],"version":version,"uid":config["User"],
        "labels":config.get("Labels",{}),"binary_equal":bool(args.binary)},indent=2)+"\n")
    print("PASS: nonroot/read-only/cap-drop runtime, version and image SBOM")
