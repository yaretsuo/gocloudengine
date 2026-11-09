#!/usr/bin/env python3
"""Install checksum-pinned Linux/amd64 tools; never execute a remote installer."""
import hashlib
import io
import json
import os
from pathlib import Path
import platform
import sys
import subprocess
import tarfile
import urllib.request

ROOT = Path(__file__).resolve().parents[2]


def install(name):
    if (platform.system(), platform.machine()) != ("Linux", "x86_64"):
        raise RuntimeError("pinned tool binaries support Linux/amd64 only")
    spec = json.loads((ROOT / "scripts/ci/tools.lock.json").read_text())[name]
    cache = ROOT / ".tools"
    cache.mkdir(exist_ok=True)
    if "module" in spec:
        environment = dict(os.environ, GOBIN=str(cache), GOTOOLCHAIN="local", GOSUMDB="sum.golang.org")
        downloaded = json.loads(subprocess.check_output(["go", "mod", "download", "-json", spec["module"]+"@"+spec["version"]], env=environment, text=True))
        if downloaded.get("Sum") != spec["sum"]:
            raise RuntimeError("Go tool module checksum mismatch: " + name)
        subprocess.run(["go", "install", spec["package"]+"@"+spec["version"]], env=environment, check=True, timeout=300)
        return cache / spec["binary"]
    archive = cache / spec["sha256"]
    if not archive.exists():
        data = urllib.request.urlopen(spec["url"], timeout=120).read()
        if hashlib.sha256(data).hexdigest() != spec["sha256"]:
            raise RuntimeError("download checksum mismatch: " + name)
        archive.write_bytes(data)
    data = archive.read_bytes()
    if hashlib.sha256(data).hexdigest() != spec["sha256"]:
        raise RuntimeError("cached download checksum mismatch: " + name)
    if spec["archive"]:
        with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as package:
            matches = [m for m in package if m.isfile() and Path(m.name).name == spec["binary"]]
            if len(matches) != 1:
                raise RuntimeError("ambiguous executable in archive: " + name)
            data = package.extractfile(matches[0]).read()
    target = cache / spec["binary"]
    if not target.exists() or target.read_bytes() != data:
        target.write_bytes(data)
        target.chmod(0o755)
    return target


if __name__ == "__main__":
    try:
        for tool in sys.argv[1:]:
            print(install(tool))
    except (KeyError, OSError, ValueError, tarfile.TarError, RuntimeError) as error:
        sys.exit(str(error))
