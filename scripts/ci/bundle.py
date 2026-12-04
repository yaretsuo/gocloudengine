#!/usr/bin/env python3
"""Package a local linux/amd64 image and the installation kit."""
import argparse
import gzip
import json
from pathlib import Path
import re
import shutil
import subprocess
import tarfile

from docker_guard import inspect_docker
from release import checksums
from tools import ROOT


KIT_FILES = (
    "LICENSE",
    "SECURITY.md",
    "CHANGELOG.md",
    "docker-compose.prod.yml",
    "docker-compose.lightweight.yml",
    "deploy/haproxy.cfg",
    "deploy/haproxy.lightweight.cfg",
    "deploy/production.env.example",
    "deploy/lightweight.env.example",
    "deploy/oci/compose.yaml",
    "deploy/postgres",
    "scripts/backup.py",
    "scripts/prod-secrets.py",
    "docs/INSTALL.md",
    "docs/LIGHTWEIGHT.md",
    "docs/DOCKER_DEPLOYMENT.md",
    "docs/UPGRADE.md",
    "docs/RC3_DESIGN.md",
    "docs/RC3_ACCEPTANCE.md",
    "docs/RELEASE_NOTES.md",
    "docs/BETA6_BENCHMARKS.md",
    "docs/BETA7_LARGE_FILES.md",
    "docs/CHUNKED_UPLOAD_DESIGN.md",
    "docs/B2_IMPLEMENTATION.md",
    "docs/A02_STAGE7.md",
)


def git(*args):
    return subprocess.check_output(["git", *args], cwd=ROOT, text=True).strip()


def archive_metadata(path):
    with tarfile.open(path, "r:gz") as archive:
        descriptor, = json.load(archive.extractfile("index.json"))["manifests"]
        digest = descriptor["digest"]
        manifest = json.load(archive.extractfile("blobs/" + digest.replace(":", "/")))
    return {
        "archive_manifest_digest": digest,
        "config_digest": manifest["config"]["digest"],
        "content_size_bytes": sum(layer["size"] for layer in manifest["layers"]),
    }


def build(version, output):
    if not re.fullmatch(r"[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}", version):
        raise ValueError("use a fixed Docker tag such as v1.0.0-rc.1")
    inspect_docker()
    if git("status", "--porcelain"):
        raise ValueError("package the image from a clean checkout")
    revision = git("rev-parse", "HEAD")
    tag = "gocloudengine:" + version
    image, = json.loads(subprocess.check_output(["docker", "image", "inspect", tag]))
    config = image["Config"]
    labels = config.get("Labels") or {}
    if (image["Os"], image["Architecture"], config["User"]) != ("linux", "amd64", "65532:65532"):
        raise ValueError("unexpected image platform or runtime user")
    if (labels.get("org.opencontainers.image.version"), labels.get("org.opencontainers.image.revision")) != (version, revision):
        raise ValueError("image version/revision does not match the clean checkout")

    output.mkdir(parents=True, exist_ok=True)
    if any(output.iterdir()):
        raise ValueError("use an empty output directory")
    name = f"gocloudengine-{version}-linux-amd64"
    image_archive = output / (name + "-image.tar.gz")
    with image_archive.open("wb") as target:
        with gzip.GzipFile(filename="", fileobj=target, mode="wb", mtime=0) as compressed:
            with subprocess.Popen(["docker", "image", "save", "--platform", "linux/amd64", tag],
                                  stdout=subprocess.PIPE) as archive:
                shutil.copyfileobj(archive.stdout, compressed)
                if archive.wait():
                    raise RuntimeError("Docker image export failed")
    subprocess.run(["git", "archive", "--format=tar.gz", "--prefix=gocloudengine/",
                    "--output=" + str(output / (name + "-install.tar.gz")), revision, *KIT_FILES],
                   cwd=ROOT, check=True)
    (output / "image.json").write_text(json.dumps({
        "version": version,
        "revision": revision,
        "platform": "linux/amd64",
        "tag": tag,
        **archive_metadata(image_archive),
        "source_image_id": image["Id"],
        "local_repo_digests": image.get("RepoDigests") or [],
        "size_bytes": image["Size"],
    }, indent=2) + "\n")
    checksums(output)
    print(f"Packaged {tag} in {output}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    build(args.version, args.output.resolve())
