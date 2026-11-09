#!/usr/bin/env python3
"""Verify shipped browser bytes and emit their CycloneDX SBOM; no downloads."""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import tempfile

from tools import ROOT, install


def check(rebuild=False):
    manifest = json.loads((ROOT / "assets/vendor.lock.json").read_text())
    base = ROOT / "internal/web/static/vendor"
    expected = set()
    components = []
    for item in manifest["components"]:
        hashes = []
        for name, want in item["files"].items():
            data = (base / name).read_bytes()
            if hashlib.sha256(data).hexdigest() != want:
                raise RuntimeError("vendored asset checksum mismatch: " + name)
            expected.add(name)
            hashes.append({"name": "gce:asset:sha256:"+name, "value": want})
        components.append({"type": "library", "bom-ref": item["purl"], "name": item["name"],
                           "version": item["version"], "purl": item["purl"],
                           "licenses": [{"license": {"id": item["license"]}}], "properties": hashes,
                           "externalReferences": [{"type": "distribution", "url": item["source"]}]})
    actual = {str(p.relative_to(base)) for p in base.rglob("*") if p.is_file() and p.name != "README.md"}
    if actual != expected:
        raise RuntimeError("untracked/missing vendor assets: " + str(actual ^ expected))
    if rebuild:
        with tempfile.TemporaryDirectory(prefix="gce-tailwind-") as temp:
            output = Path(temp) / "tailwind.css"
            subprocess.run([str(install("tailwindcss")), "-c", "tailwind.config.js", "-i", "assets/tailwind.input.css", "-o", str(output), "--minify"], cwd=ROOT, check=True, timeout=60)
            if output.read_bytes() != (base / "tailwind.min.css").read_bytes():
                raise RuntimeError("Tailwind artifact differs; regenerate explicitly with make assets")
    return {"bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1, "components": components}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--rebuild", action="store_true")
    parser.add_argument("--sbom", type=Path)
    args = parser.parse_args()
    sbom = check(args.rebuild)
    if args.sbom:
        args.sbom.parent.mkdir(parents=True, exist_ok=True)
        args.sbom.write_text(json.dumps(sbom, indent=2)+"\n")
    print("PASS: vendored assets checksums" + (" and deterministic Tailwind rebuild" if args.rebuild else ""))
