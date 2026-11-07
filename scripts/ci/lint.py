#!/usr/bin/env python3
"""Run the existing full lint config, gating only explicitly baselined B6 debt."""
from collections import Counter
import json
from pathlib import Path
import subprocess

from tools import ROOT, install


def key(issue):
    return json.dumps([issue["Pos"]["Filename"], issue["FromLinter"], issue["Text"],
                       [line.strip() for line in issue.get("SourceLines", [])]], ensure_ascii=False)


def run():
    output = ROOT / "artifacts/lint"
    output.mkdir(parents=True, exist_ok=True)
    report = output / "full.json"
    report.unlink(missing_ok=True)
    (output/"summary.json").unlink(missing_ok=True)
    result = subprocess.run([str(install("golangci-lint")), "run", "--timeout=5m", "--max-issues-per-linter=0", "--max-same-issues=0",
                             "--output.json.path="+str(report), "--output.text.path="+str(output/"full.txt")], cwd=ROOT, timeout=360, check=False)
    if result.returncode not in (0, 1) or not report.exists():
        raise RuntimeError("lint tool failed (not a finding): exit "+str(result.returncode))
    issues = json.loads(report.read_text()).get("Issues", []) or []
    actual = Counter(key(i) for i in issues)
    baseline = Counter(json.loads((ROOT/"scripts/ci/lint-baseline.json").read_text())["issues"])
    new = actual-baseline
    summary = {"full_lint_exit": result.returncode, "known_findings": sum((actual & baseline).values()),
               "new_findings": sum(new.values()), "new": list(new)}
    (output/"summary.json").write_text(json.dumps(summary, indent=2)+"\n")
    print(json.dumps(summary))
    if new or (result.returncode == 1 and not issues):
        raise SystemExit(1)
    print("PASS: no new lint findings. Full legacy findings remain in artifacts/lint/full.txt.")


if __name__ == "__main__":
    run()
