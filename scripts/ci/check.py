#!/usr/bin/env python3
"""Formatting, dependency integrity and consistency of release pins."""
import json
from pathlib import Path
import re
import subprocess
import tempfile

from tools import ROOT


def check():
    files = subprocess.check_output(["git", "ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", "*.go"], cwd=ROOT).decode().split("\0")
    dirty = subprocess.check_output(["gofmt", "-l", *[f for f in files if f]], cwd=ROOT, text=True)
    if dirty:
        raise RuntimeError("Go formatting required:\n"+dirty)
    subprocess.run(["go", "mod", "verify"], cwd=ROOT, check=True, timeout=120)
    # A temporary modfile checks tidy without rewriting the checkout.
    with tempfile.TemporaryDirectory(prefix="gce-modcheck-", dir=ROOT) as temp:
        mod = Path(temp) / "go.mod"
        total = Path(temp) / "go.sum"
        mod.write_bytes((ROOT / "go.mod").read_bytes())
        total.write_bytes((ROOT / "go.sum").read_bytes())
        subprocess.run(["go", "mod", "tidy", "-modfile="+str(mod)], cwd=ROOT, check=True, timeout=180)
        if mod.read_bytes() != (ROOT / "go.mod").read_bytes() or total.read_bytes() != (ROOT / "go.sum").read_bytes():
            raise RuntimeError("go.mod/go.sum are not tidy")
    images = json.loads((ROOT / "scripts/ci/images.lock.json").read_text())
    for image in images.values():
        if not re.fullmatch(r"[^@]+@sha256:[a-f0-9]{64}", image):
            raise RuntimeError("image is not digest-pinned: "+image)
    for name in ("docker-compose.yml", "docker-compose.prod.yml", "docker-compose.lightweight.yml"):
        if images["postgres16"] not in (ROOT/name).read_text():
            raise RuntimeError("Compose PostgreSQL pin disagrees: "+name)
    if images["proxy"] not in (ROOT/"docker-compose.prod.yml").read_text():
        raise RuntimeError("Compose TLS proxy pin disagrees")
    dockerfile = (ROOT / "Dockerfile").read_text()
    if f'FROM {images["postgres16"]} AS deployment-db' not in dockerfile:
        raise RuntimeError("OCI PostgreSQL pin disagrees")
    version = re.search(r"^go (\S+)$", (ROOT / "go.mod").read_text(), re.M).group(1)
    if images["builder"] not in dockerfile or images["runtime"] not in dockerfile or not images["builder"].startswith("golang:"+version+"-"):
        raise RuntimeError("Docker/Go pins disagree")
    actions = json.loads((ROOT / "scripts/ci/actions.lock.json").read_text())
    allowed = {s["repository"]+"@"+s["sha"] for s in actions.values()}
    for path in (ROOT / ".github/workflows").glob("*.yml"):
        for action in re.findall(r"uses:\s*([^\s#]+)", path.read_text()):
            if not action.startswith("./") and action not in allowed:
                raise RuntimeError("unlocked action: "+action)
    print("PASS: gofmt, mod verify/tidy, Go/Docker/Actions pins")


if __name__ == "__main__":
    check()
