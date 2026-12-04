#!/usr/bin/env python3
"""Raw evidence plus independent runtime/test gates: tool error=2, finding=10."""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import sys
from urllib.parse import quote

from tools import ROOT, install
from assets import check as check_assets
from docker_guard import inspect_docker


def documents(data):
    result, offset = [], 0
    decoder = json.JSONDecoder()
    while offset < len(data):
        while offset < len(data) and data[offset].isspace():
            offset += 1
        if offset == len(data):
            break
        value, offset = decoder.raw_decode(data, offset)
        result.append(value)
    return result


def module_version(module):
    """Inventory resolved source, retaining selected/replaced versions separately."""
    if module.get("Error"):
        raise RuntimeError("incomplete Go module metadata: "+str(module.get("Path")))
    replacement = module.get("Replace")
    if replacement:
        # A local checkout has no verifiable published advisory version. A
        # cross-path fork also needs a different package/scope inventory model.
        # Reject both rather than silently classify them as patched/test-only.
        if replacement.get("Error") or replacement.get("Path") != module["Path"] or not replacement.get("Version"):
            raise RuntimeError("cannot inventory local/cross-path or failed module replacement: "+module["Path"])
        return replacement["Version"]
    return module.get("Version", "")


def json_stream(data):
    result = documents(data)
    if not result or not any("config" in entry for entry in result) or any("error" in entry for entry in result):
        raise RuntimeError("govulncheck produced no valid completed scan")
    if not any("progress" in entry for entry in result):
        raise RuntimeError("govulncheck scan did not start")
    return result


def classify(report):
    if report.get("SchemaVersion") != 2 or "Results" not in report:
        raise RuntimeError("Trivy report missing results/schema")
    findings, blocking = [], []
    for target in report["Results"] or []:
        for vulnerability in target.get("Vulnerabilities", []) or []:
            item = {key:vulnerability.get(key) for key in ("VulnerabilityID", "PkgName", "InstalledVersion", "Severity")}
            item["risk_accepted"] = False
            findings.append(item)
            if item["Severity"] in ("HIGH", "CRITICAL"):
                blocking.append(item)
    return findings, blocking


def validate_coverage(name, report):
    results = report.get("Results") or []
    required = {"browser": {"node-pkg"}, "modules": {"gobinary"}, "image": {"gobinary", "debian"}}[name]
    actual = {item.get("Type") for item in results if item.get("Packages")}
    if not required.issubset(actual):
        raise RuntimeError("scanner did not inventory required packages: "+name)
    if name == "browser":
        packages = {p.get("Name") for item in results for p in item.get("Packages", [])}
        if not {"pdfjs-dist", "lucide", "tailwindcss"}.issubset(packages):
            raise RuntimeError("scanner omitted vendored JavaScript components")


def module_inventory(graph, runtime, tests):
    # A go.mod-only catalog can omit dependencies of dependencies offline.
    # MVS, not proxy/cache availability, defines the audit inventory.
    components = []
    for name, version in sorted(graph.items()):
        if not version:  # The main module has no dependency version.
            continue
        scope = "runtime" if name in runtime else ("compiled-tests" if name in tests else "module-graph-only")
        purl = "pkg:golang/"+name+"@"+quote(version,safe="")
        components.append({"type":"library","bom-ref":purl,"name":name,"version":version,"purl":purl,
                           "properties":[{"name":"gce:scope","value":scope}]})
    if not components:
        raise RuntimeError("empty selected Go module inventory")
    return {"bomFormat":"CycloneDX","specVersion":"1.6","version":1,"components":components}


def validate_module_coverage(report, graph):
    expected = {(name,version) for name,version in graph.items() if version}
    actual = {(p.get("Name"),p.get("Version")) for r in report.get("Results",[]) for p in r.get("Packages",[])}
    if expected-actual:
        raise RuntimeError("module scanner omitted MVS dependencies: "+str(sorted(expected-actual)[:5]))


def split_modules(findings, runtime, tests, graph):
    live, development = [], []
    for original in findings:
        item = dict(original)
        name = item["PkgName"]
        if name == "stdlib" or name in runtime:
            item["scope"] = "runtime"
            live.append(item)
        elif name in graph:
            item["scope"] = "compiled-tests" if name in tests else "module-graph-only"
            development.append(item)
        else:
            # An unknown module must not silently become test-only/nonblocking.
            raise RuntimeError("cannot establish scanner module scope: "+str(name))
    return live, development


def verdict(findings, reachable):
    blocked = [item for item in findings if item["Severity"] in ("HIGH", "CRITICAL")]
    status = "FAIL" if blocked or reachable else "PASS"
    return {"status":status,"findings":findings,"blocking":blocked,"reachable":reachable}


def command(args, log):
    with log.open("w") as output:
        result = subprocess.run(args, cwd=ROOT, stdout=output, stderr=subprocess.STDOUT, timeout=300, check=False)
    if result.returncode:
        raise RuntimeError("scanner execution failed: "+args[0]+"; see "+str(log))


def source_fingerprint():
    names = subprocess.check_output(["git", "ls-files", "--cached", "--others", "--exclude-standard", "-z", "--",
                                     "*.go", "internal/web/static/js", "internal/web/static/css", "internal/web/templates",
                                     "assets/lucide-sprite.cjs"], cwd=ROOT, text=True).split("\0")
    names += ["go.mod","go.sum","assets/vendor.lock.json",
              "scripts/ci/tools.lock.json","scripts/ci/scan.py","scripts/ci/docker_guard.py","scripts/ci/vulnerability-policy.json"]
    return {name:hashlib.sha256((ROOT/name).read_bytes()).hexdigest() for name in sorted(set(names)-{""})}


def evaluate_reports(output):
    scopes = json.loads((output/"dependency-scope.json").read_text())
    findings, go_findings = {}, {}
    for name in ("browser", "modules", "image"):
        report = json.loads((output/(name+"-vulnerabilities.json")).read_text())
        validate_coverage(name, report)
        if name == "modules":
            validate_module_coverage(report, scopes["module_graph"])
        findings[name], _ = classify(report)
    for name in ("runtime", "test"):
        entries = json_stream((output/(name+"-govulncheck.jsonl")).read_text())
        go_findings[name] = [entry["finding"] for entry in entries if "finding" in entry]
    live, development = split_modules(findings["modules"],scopes["runtime"],scopes["tests"],scopes["module_graph"])
    reachable = {name:[item for item in items if any(frame.get("function") for frame in item.get("trace",[]))] for name,items in go_findings.items()}
    gates = {"runtime":verdict(live+findings["image"]+findings["browser"],reachable["runtime"]),
             "test":verdict(development,reachable["test"])}
    return findings, go_findings, gates


def check_gate(output, gate):
    summary = json.loads((output/"summary.json").read_text())
    if summary.get("format") != 2 or summary.get("completed") is not True or summary.get("source_sha256") != source_fingerprint():
        raise RuntimeError("missing, incomplete or stale security evidence")
    reports = summary.get("report_sha256", {})
    required = {"runtime-govulncheck.jsonl","test-govulncheck.jsonl","browser-vulnerabilities.json","modules-vulnerabilities.json","image-vulnerabilities.json","dependency-scope.json","trivy-db-metadata.json"}
    if set(reports) != required:
        raise RuntimeError("security evidence missing required reports")
    for name, want in reports.items():
        if hashlib.sha256((output/name).read_bytes()).hexdigest() != want:
            raise RuntimeError("security evidence checksum mismatch: "+name)
    # Recheck the host even for a previously completed scan. Browser and graph
    # HIGHs are blocking; no mitigation or saved acceptance can waive them.
    inspect_docker()
    # Recompute verdicts from checked raw reports, never from saved statuses.
    _, _, gates = evaluate_reports(output)
    result = gates[gate]
    if result.get("status") not in ("PASS","FAIL"):
        raise RuntimeError("invalid security verdict")
    print(json.dumps({"gate":gate,**result}),flush=True)
    return 10 if result["status"] == "FAIL" else 0


def package_modules(flags):
    output = subprocess.check_output(["go","list","-mod=readonly","-json",*flags], cwd=ROOT, text=True, timeout=180)
    modules = {}
    for package in documents(output):
        if package.get("Error") or package.get("DepsErrors") or package.get("Incomplete"):
            raise RuntimeError("incomplete Go import graph")
        module = package.get("Module")
        if module:
            modules.setdefault(module["Path"], {"version":module_version(module),"packages":[]})["packages"].append(package["ImportPath"])
    if not modules:
        raise RuntimeError("empty Go import graph")
    return modules


def scan(args):
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=True)
    for name in ("summary.json", "scan-error.txt", "modules.cdx.json"):
        (output/name).unlink(missing_ok=True)
    source = source_fingerprint()
    docker = inspect_docker()
    browser = check_assets()
    (output/"browser.cdx.json").write_text(json.dumps(browser,indent=2)+"\n")
    policy = json.loads((ROOT/"scripts/ci/vulnerability-policy.json").read_text())
    (output/"vulnerability-policy.json").write_text(json.dumps(policy,indent=2)+"\n")
    runtime = package_modules(["-deps","./cmd/app"])
    tests = package_modules(["-deps","-test","-tags=integration","./..."])
    selected = documents(subprocess.check_output(["go","list","-mod=readonly","-m","-json","all"],cwd=ROOT,text=True,timeout=120))
    graph = {item["Path"]:module_version(item) for item in selected}
    replacements = {item["Path"]:{"selected_version":item.get("Version",""),"resolved_version":module_version(item)} for item in selected if item.get("Replace")}
    (output/"dependency-scope.json").write_text(json.dumps({"runtime":runtime,"tests":tests,"module_graph":graph,"module_replacements":replacements,"docker":docker},indent=2)+"\n")
    govuln = install("govulncheck")
    go_findings = {}
    for name, flags in (("runtime",["./cmd/app"]),("test",["-test","-tags=integration","./..."])):
        with (output/(name+"-govulncheck.jsonl")).open("w") as log, (output/(name+"-govulncheck.stderr")).open("w") as errors:
            result = subprocess.run([str(govuln), "-json", *flags], cwd=ROOT, stdout=log, stderr=errors, timeout=300, check=False)
        if result.returncode not in (0,3):
            raise RuntimeError(name+" govulncheck tool failed: "+str(result.returncode))
        entries = json_stream((output/(name+"-govulncheck.jsonl")).read_text())
        go_findings[name] = [entry["finding"] for entry in entries if "finding" in entry]
    syft, trivy = install("syft"), install("trivy")
    command([str(syft), "scan", "file:"+str(ROOT/"go.mod"), "-o", "cyclonedx-json="+str(output/"syft-modules.cdx.json")], output/"syft-modules.log")
    (output/"modules.cdx.json").write_text(json.dumps(module_inventory(graph,runtime,tests),indent=2)+"\n")
    sources = [("browser", ["sbom",str(output/"browser.cdx.json")]),("modules", ["sbom",str(output/"modules.cdx.json")]),("image", ["image","--scanners=vuln",args.image])]
    all_findings = {}
    for name, target in sources:
        report = output/(name+"-vulnerabilities.json")
        report.unlink(missing_ok=True)
        command([str(trivy), *target, "--ignorefile=", "--cache-dir="+str(ROOT/".tools/trivy-cache"), "--no-progress", "--format=json", "--output="+str(report)],output/("trivy-"+name+".log"))
        inventory = json.loads(report.read_text())
        validate_coverage(name, inventory)
        all_findings[name], _ = classify(inventory)
    database = ROOT/".tools/trivy-cache/db"
    db_metadata = json.loads((database/"metadata.json").read_text())
    with (database/"trivy.db").open("rb") as file:
        db_metadata["sha256"] = hashlib.file_digest(file,"sha256").hexdigest()
    (output/"trivy-db-metadata.json").write_text(json.dumps(db_metadata,indent=2)+"\n")
    all_findings, go_findings, gates = evaluate_reports(output)
    report_names = ("runtime-govulncheck.jsonl","test-govulncheck.jsonl","browser-vulnerabilities.json","modules-vulnerabilities.json","image-vulnerabilities.json","dependency-scope.json","trivy-db-metadata.json")
    if source_fingerprint() != source:
        raise RuntimeError("source changed during security scan")
    summary = {"format":2,"completed":True,"gates":gates,"findings":all_findings,"govulncheck_findings":go_findings,
               "source_sha256":source,
               "report_sha256":{name:hashlib.sha256((output/name).read_bytes()).hexdigest() for name in report_names},
               "note":"HIGH/CRITICAL browser, runtime and test/graph findings block their scope. No risk acceptance or exclusions."}
    (output/"summary.json").write_text(json.dumps(summary,indent=2)+"\n")
    print(json.dumps({"gates":gates}),flush=True)
    return 0 if args.collect_only else (10 if any(item["status"]=="FAIL" for item in gates.values()) else 0)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image")
    parser.add_argument("--output",type=Path,default=ROOT/"artifacts/security")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--collect-only",action="store_true",help="collect evidence; evaluate BOTH named gates separately")
    mode.add_argument("--check-gate",choices=("runtime","test"),help="evaluate verified completed evidence without rescanning")
    args = parser.parse_args()
    if not args.check_gate and not args.image:
        parser.error("--image is required when collecting scans")
    try:
        sys.exit(check_gate(args.output.resolve(),args.check_gate) if args.check_gate else scan(args))
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError) as error:
        args.output.mkdir(parents=True,exist_ok=True)
        (args.output/"scan-error.txt").write_text(str(error)+"\n")
        print("SCANNER_ERROR: "+str(error),file=sys.stderr)
        sys.exit(2)
