"""Release-only OCI graph verification. Never trusts a Docker ID as a registry digest."""
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile

from compose_release import REPOSITORY, references, verify
from tools import install

DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
OCI_MANIFEST = "application/vnd.oci.image.manifest.v1+json"
OCI_INDEX = "application/vnd.oci.image.index.v1+json"
DOCKER_MANIFEST = "application/vnd.docker.distribution.manifest.v2+json"
DOCKER_INDEX = "application/vnd.docker.distribution.manifest.list.v2+json"
TAR = "application/vnd.oci.image.layer.v1.tar"
GZIP = {TAR + "+gzip", "application/vnd.docker.image.rootfs.diff.tar.gzip"}
COMPOSE_TYPE = "application/vnd.docker.compose.project"
COMPOSE_LAYER = "application/vnd.docker.compose.file+yaml"
MAX_JSON = 4 << 20


def require(condition, message):
    if not condition:
        raise ValueError(message)


def unique_pairs(items):
    result = {}
    for key, value in items:
        require(key not in result, "duplicate JSON key")
        result[key] = value
    return result


def invalid_constant(value):
    raise ValueError("invalid JSON constant: " + value)


def decode(data):
    require(len(data) <= MAX_JSON, "oversized JSON")
    return json.loads(data, object_pairs_hook=unique_pairs, parse_constant=invalid_constant)


def sha(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def file_hash(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def blob_name(digest):
    require(isinstance(digest, str) and DIGEST.fullmatch(digest), "invalid OCI digest")
    return "blobs/" + digest.replace(":", "/")


def descriptor(entry):
    require(isinstance(entry, dict) and isinstance(entry.get("mediaType"), str)
            and type(entry.get("size")) is int and entry["size"] >= 0
            and not entry.get("urls"), "invalid or external OCI descriptor")
    blob_name(entry.get("digest"))
    return {key: entry[key] for key in ("mediaType", "digest", "size")}


def checked_bytes(data, entry):
    entry = descriptor(entry)
    require(len(data) == entry["size"] and sha(data) == entry["digest"], "OCI descriptor bytes mismatch")
    return data


def layer_diff(path, entry):
    entry = descriptor(entry)
    require(path.stat().st_size == entry["size"] and "sha256:" + file_hash(path) == entry["digest"],
            "OCI layer digest/size mismatch")
    if entry["mediaType"] == TAR:
        return entry["digest"]
    require(entry["mediaType"] in GZIP, "unsupported OCI layer compression")
    with gzip.open(path, "rb") as layer:
        return "sha256:" + hashlib.file_digest(layer, "sha256").hexdigest()


def image_graph(top, fetch_manifest, fetch_blob, verify_layer):
    """Walk the single supported linux/amd64 image, including a possible index."""
    doc = decode(top)
    require(doc.get("schemaVersion") == 2, "unsupported OCI manifest schema")
    top_digest = sha(top)
    if doc.get("mediaType") in (OCI_INDEX, DOCKER_INDEX):
        entries = doc["manifests"]
        require(len(entries) == 1, "expected exactly one platform manifest")
        child = entries[0]
        require(child.get("platform", {}).get("os") == "linux"
                and child.get("platform", {}).get("architecture") == "amd64",
                "unexpected OCI index platform")
        raw = checked_bytes(fetch_manifest(child), child)
        doc = decode(raw)
        require(doc.get("mediaType") == child["mediaType"] and doc.get("schemaVersion") == 2,
                "OCI child manifest type mismatch")
        manifest_digest = child["digest"]
    else:
        manifest_digest = top_digest
    require(doc.get("mediaType") in (OCI_MANIFEST, DOCKER_MANIFEST) and not doc.get("artifactType")
            and not doc.get("subject"), "expected executable OCI image manifest")
    config_descriptor = descriptor(doc["config"])
    require(config_descriptor["mediaType"] in ("application/vnd.oci.image.config.v1+json",
                                               "application/vnd.docker.container.image.v1+json"),
            "unexpected image config media type")
    config = decode(checked_bytes(fetch_blob(config_descriptor), config_descriptor))
    require((config.get("os"), config.get("architecture")) == ("linux", "amd64"),
            "unexpected image config platform")
    layers = [descriptor(layer) for layer in doc["layers"]]
    require(layers and config["rootfs"]["type"] == "layers", "missing image layers")
    diff_ids = [verify_layer(layer) for layer in layers]
    require(diff_ids == config["rootfs"]["diff_ids"], "image layer diff IDs mismatch")
    return {
        "manifest_digest": top_digest, "platform_manifest_digest": manifest_digest,
        "config": config_descriptor, "layers": layers, "diff_ids": diff_ids,
        "labels": config["config"]["Labels"], "user": config["config"]["User"],
    }


def archive_image(path, tag):
    """Verify Docker save's OCI graph and its loader-facing manifest.json mapping."""
    with tarfile.open(path, "r:*") as archive, tempfile.TemporaryDirectory(prefix="gce-oci-layer-") as temp:
        members = {}
        for member in archive:
            directory = member.name in ("blobs", "blobs/sha256")
            require(member.name not in members and (member.isdir() if directory else member.isfile()),
                    "duplicate or nonregular OCI archive member")
            require(member.name in ("index.json", "manifest.json", "oci-layout", "repositories", "blobs", "blobs/sha256")
                    or re.fullmatch(r"blobs/sha256/[0-9a-f]{64}", member.name),
                    "unexpected OCI archive entry")
            members[member.name] = member

        def read(name):
            member = members[name]
            require(member.isfile() and member.size <= MAX_JSON, "oversized OCI metadata")
            with archive.extractfile(member) as source:
                return source.read()

        require(decode(read("oci-layout")) == {"imageLayoutVersion": "1.0.0"}, "invalid OCI layout version")
        index = decode(read("index.json"))
        require(index.get("schemaVersion") == 2 and len(index["manifests"]) == 1,
                "expected one exported image")
        top = index["manifests"][0]

        def fetch(entry):
            return read(blob_name(entry["digest"]))

        def verify_layer(entry):
            member = members[blob_name(entry["digest"])]
            require(member.isfile() and member.size == entry["size"], "archive layer size mismatch")
            if entry["mediaType"] == TAR:
                with archive.extractfile(member) as source:
                    actual = "sha256:" + hashlib.file_digest(source, "sha256").hexdigest()
                require(actual == entry["digest"], "archive layer hash mismatch")
                return actual
            layer = Path(temp) / "layer"
            with archive.extractfile(member) as source, layer.open("wb") as target:
                while data := source.read(1 << 20):
                    target.write(data)
            try:
                return layer_diff(layer, entry)
            finally:
                layer.unlink()

        raw_top = checked_bytes(fetch(top), top)
        require(decode(raw_top).get("mediaType") == top["mediaType"], "archive descriptor media type mismatch")
        result = image_graph(raw_top, fetch, fetch, verify_layer)
        legacy, = decode(read("manifest.json"))
        require(legacy["Config"] == blob_name(result["config"]["digest"])
                and legacy["Layers"] == [blob_name(layer["digest"]) for layer in result["layers"]]
                and legacy["RepoTags"] == [tag], "Docker load manifest differs from OCI graph or expected tag")
        # Docker save may also emit the backward-compatible repository/tag
        # map. Its layer ID must identify the verified final image layer.
        if "repositories" in members:
            repository, version = tag.rsplit(":", 1)
            layer_id = result["layers"][-1]["digest"].removeprefix("sha256:")
            require(decode(read("repositories")) == {repository: {version: layer_id}},
                    "Docker repositories differs from OCI graph or expected tag")
        return result


def check_image_identity(image, version, revision, role):
    labels = image["labels"]
    require(labels.get("org.opencontainers.image.source") == "https://github.com/" + REPOSITORY
            and labels.get("org.opencontainers.image.version") == version
            and labels.get("org.opencontainers.image.revision") == revision
            and image["user"] == ("65532:65532" if role == "app" else "70:70"),
            "image revision, version, source or UID mismatch")


def registry_names():
    base = "ghcr.io/" + REPOSITORY
    return {"app": base, "db": base + "-db", "stack": base + "-stack"}


def pinned_compose(source, version, pins):
    app, db = references(version, REPOSITORY)
    require(len(pins) == 2 and pins[0] != pins[1] and all(DIGEST.fullmatch(pin) for pin in pins),
            "invalid Compose image pins")
    result = source
    for ref, pin in zip((app, db), pins):
        line = ref.encode()
        require(result.count(line) == 1, "expected exactly one canonical Compose reference")
        result = result.replace(line, line + b"@" + pin.encode())
    return result


def compose_model(path, version, pins):
    # A clean working directory and allowlisted environment avoid .env or
    # caller interpolation changing the expected model.
    import os
    result = subprocess.check_output(
        ["docker", "compose", "--env-file", "/dev/null", "-p", "gce-release-verify",
         "-f", str(path.resolve()), "--profile", "ops", "config", "--format", "json"],
        cwd=path.parent, env={"PATH": os.environ["PATH"]}, timeout=60)
    model = decode(result)
    verify(model, version, REPOSITORY, pins)
    return model


class Registry:
    """Read immutable OCI bytes via pinned ORAS. No credentials in arguments."""
    def __init__(self):
        self.oras = str(install("oras"))
        # Honor the isolated Docker login used by the finalizer explicitly.
        # ORAS receives the config path, never a credential in its arguments.
        config = os.environ.get("DOCKER_CONFIG")
        self.auth = ["--registry-config", str(Path(config) / "config.json")] if config else []

    def manifest(self, ref):
        return subprocess.check_output([self.oras, "manifest", "fetch", *self.auth, ref], timeout=120)

    def blob(self, repository, entry, output):
        entry = descriptor(entry)
        output.unlink(missing_ok=True)
        subprocess.run([self.oras, "blob", "fetch", *self.auth, "--output", str(output),
                        repository + "@" + entry["digest"]], check=True, timeout=300)
        require(output.stat().st_size == entry["size"]
                and "sha256:" + file_hash(output) == entry["digest"], "registry blob digest/size mismatch")

    def top(self, repository, tag, digest):
        blob_name(digest)
        raw = self.manifest(repository + "@" + digest)
        require(sha(raw) == digest and self.manifest(repository + ":" + tag) == raw,
                "registry tag or immutable manifest mismatch")
        return raw

    def image(self, repository, tag, digest):
        raw = self.top(repository, tag, digest)
        with tempfile.TemporaryDirectory(prefix="gce-oci-read-") as temp:
            path = Path(temp) / "blob"

            def fetch(entry):
                require(entry["size"] <= MAX_JSON, "oversized image metadata")
                self.blob(repository, entry, path)
                return path.read_bytes()

            def layer(entry):
                self.blob(repository, entry, path)
                return layer_diff(path, entry)

            return image_graph(raw, lambda entry: self.manifest(repository + "@" + entry["digest"]),
                               fetch, layer)

    def stack(self, repository, tag, digest, expected, version, pins):
        raw = self.top(repository, tag, digest)
        doc = decode(raw)
        require(doc.get("schemaVersion") == 2 and doc.get("mediaType") == OCI_MANIFEST
                and doc.get("artifactType") == COMPOSE_TYPE and not doc.get("subject"),
                "expected OCI 1.1 Compose artifact")
        layer, = doc["layers"]
        require(layer["mediaType"] == COMPOSE_LAYER
                and layer.get("annotations", {}).get("com.docker.compose.file") == "compose.yaml",
                "unexpected Compose layer")
        require(layer["size"] == len(expected) and layer["digest"] == sha(expected),
                "Stack differs from signed canonical pinned Compose")
        config = doc["config"]
        require(config["mediaType"] == "application/vnd.oci.empty.v1+json"
                and config["digest"] == sha(b"{}") and config["size"] == 2, "unexpected Stack config")
        with tempfile.TemporaryDirectory(prefix="gce-stack-read-") as temp:
            path = Path(temp)
            self.blob(repository, config, path / "config")
            self.blob(repository, layer, path / "compose.yaml")
            require((path / "compose.yaml").read_bytes() == expected, "Stack Compose bytes mismatch")
            model = compose_model(path / "compose.yaml", version, pins)
        return {"manifest_digest": digest, "config": descriptor(config), "layer": descriptor(layer),
                "services": {name: service["image"] for name, service in model["services"].items()}}

    def tags(self, repository):
        return subprocess.check_output([self.oras, "repo", "tags", *self.auth, repository],
                                       text=True, timeout=120).splitlines()

    def tag(self, repository, digest, tag):
        subprocess.run([self.oras, "tag", *self.auth, repository + "@" + digest, tag], check=True, timeout=120)
