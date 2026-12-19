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
    parser.add_argument("--deployment-db", action="store_true")
    args = parser.parse_args()
    args.output.mkdir(parents=True, exist_ok=True)
    image = json.loads(run(["docker", "image", "inspect", args.image]))[0]
    config = image["Config"]
    expected_user = "70:70" if args.deployment_db else "65532:65532"
    if config["User"] != expected_user or (not args.deployment_db and config["Entrypoint"] != ["/app"]):
        raise RuntimeError("unexpected nonroot runtime contract")
    limits = ["docker", "run", "--rm", "--network=none", "--read-only", "--cap-drop=ALL",
              "--security-opt=no-new-privileges", "--pids-limit=64", "--memory=256m", "--cpus=1"]
    version = run(limits + ["--entrypoint", "/app", args.image, "version"])
    if args.deployment_db and not run(limits + ["--entrypoint", "postgres", args.image, "--version"]).endswith("16.16"):
        raise RuntimeError("deployment DB version mismatch")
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
    prefix = "deployment-db" if args.deployment_db else "image"
    run([str(install("syft")), "scan", "docker:"+args.image, "-o", "cyclonedx-json="+str(args.output/(prefix+".cdx.json"))])
    if json.loads(run(["docker", "image", "inspect", args.image]))[0]["Id"] != image["Id"]:
        raise RuntimeError("image changed while producing SBOM")
    metadata = "deployment-db-runtime.json" if args.deployment_db else "runtime.json"
    (args.output/metadata).write_text(json.dumps({"image_id":image["Id"],"version":version,"uid":config["User"],
        "labels":config.get("Labels",{}),"binary_equal":bool(args.binary),
        "diff_ids":image["RootFS"]["Layers"],
        "sbom_sha256":hashlib.sha256((args.output/(prefix+".cdx.json")).read_bytes()).hexdigest()},indent=2)+"\n")
    print("PASS: nonroot/read-only/cap-drop runtime, version and image SBOM")
