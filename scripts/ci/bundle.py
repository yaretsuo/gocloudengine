#!/usr/bin/env python3
"""Package a local linux/amd64 image and the installation kit."""
import argparse
import gzip
import io
import json
from pathlib import Path
import posixpath
import re
import shutil
import subprocess
import tarfile

from compose_release import COMPOSE, REPOSITORY, references, render, verify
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
    COMPOSE,
    "deploy/postgres/lightweight.conf",
    "deploy/postgres/roles.sh",
    "deploy/postgres/roles.sql",
    "scripts/ci/compose_release.py",
    "docs/RC1_ACCEPTANCE.md",
    "scripts/backup.py",
    "scripts/prod-secrets.py",
    "docs/INSTALL.md",
    "docs/RELEASE_VERIFICATION.md",
    "docs/LIGHTWEIGHT.md",
    "docs/DOCKER_DEPLOYMENT.md",
    "VERSION",
    "docs/ADVANCED_SEARCH.md",
    "docs/FILE_VERSIONS.md",
    "docs/API_KEYS.md",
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


def documentation(name, text, repository, revision):
    # Keep operational links local. Historical source, benchmark and screenshot
    # references outside the kit must point at the matching checkout.
    def link(match):
        label, target = match.groups()
        path, _, fragment = target.partition("#")
        if not path or ":" in path:
            return match.group()
        relative = posixpath.normpath(posixpath.join(posixpath.dirname(name), path))
        if relative in KIT_FILES:
            return match.group()
        if relative.startswith(("/", "../")) or not (ROOT / relative).exists():
            raise ValueError(f"broken kit link in {name}: {target}")
        kind = "tree" if (ROOT / relative).is_dir() else "blob"
        url = f"https://github.com/{repository}/{kind}/{revision}/{relative}"
        if fragment:
            url += "#" + fragment
        return f"[{label} (GitHub)]({url})"

    return re.sub(r"!?\[([^\]\n]*)\]\(([^)\s]+)\)", link, text)


def installation(version, repository, revision, output):
    compose = render((ROOT / COMPOSE).read_text(), version, repository).encode()
    standalone = output / "compose.yaml"
    standalone.write_bytes(compose)
    model = subprocess.check_output(["docker", "compose", "--env-file", "/dev/null", "-f",
                                     str(standalone), "--profile", "ops", "config", "--format", "json"])
    verify(json.loads(model), version, repository)

    epoch = int(git("show", "-s", "--format=%ct", revision))
    path = output / f"gocloudengine-{version}-linux-amd64-install.tar.gz"
    with path.open("xb") as raw, gzip.GzipFile(filename="", fileobj=raw, mode="wb", mtime=0) as compressed:
        with tarfile.open(fileobj=compressed, mode="w", format=tarfile.USTAR_FORMAT) as archive:
            for name in KIT_FILES:
                source = ROOT / name
                if source.is_symlink() or not source.is_file():
                    raise ValueError("expected regular kit file: " + name)
                data = source.read_bytes()
                if name == COMPOSE:
                    data = compose
                elif name == "VERSION":
                    data = (version + "\n").encode()
                elif name.endswith(".env.example"):
                    data = data.replace(b"APP_IMAGE=\n", f"APP_IMAGE=gocloudengine:{version}\n".encode())
                    data = data.replace(b"VERSION=\n", f"VERSION={version}\n".encode())
                elif name.endswith(".md"):
                    data = documentation(name, data.decode(), repository, revision).encode()
                entry = tarfile.TarInfo("gocloudengine/" + name)
                entry.mode = 0o755 if source.stat().st_mode & 0o111 else 0o644
                entry.size, entry.mtime = len(data), epoch
                archive.addfile(entry, io.BytesIO(data))
    with tarfile.open(path) as archive:
        if archive.extractfile("gocloudengine/" + COMPOSE).read() != standalone.read_bytes():
            raise ValueError("install archive and standalone Compose differ")
    return path


def build(version, output, repository):
    references(version, repository)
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
    installation(version, repository, revision, output)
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
    parser.add_argument("--repository", default=REPOSITORY)
    args = parser.parse_args()
    build(args.version, args.output.resolve(), args.repository)
