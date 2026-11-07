#!/usr/bin/env python3
"""Fail closed before Docker tests/scans on vulnerable or unknown Docker builds."""
import json
import re
import subprocess

MINIMUM = (29, 7, 0)  # Engine/CLI fixes for archive CVEs; see B7.1 advisory table.


def version_tuple(value):
    match = re.fullmatch(r"v?(\d+)\.(\d+)\.(\d+)(?:\+[0-9A-Za-z.-]+)?", value)
    if not match:
        raise RuntimeError("unverified Docker prerelease/vendor version: "+value)
    return tuple(int(part) for part in match.groups())


def validate_versions(report):
    for side in ("Client", "Server"):
        version = report.get(side, {}).get("Version", "")
        if version_tuple(version) < MINIMUM:
            raise RuntimeError("Docker "+side+" "+version+" needs >=29.7.0 for archive security fixes")
    return {side: report[side]["Version"] for side in ("Client", "Server")}


def inspect_docker():
    output = subprocess.check_output(["docker", "version", "--format", "{{json .}}"], text=True, timeout=15)
    return validate_versions(json.loads(output))


if __name__ == "__main__":
    print("PASS: Docker archive-security preflight "+json.dumps(inspect_docker()))
