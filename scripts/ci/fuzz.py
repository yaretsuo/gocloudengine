#!/usr/bin/env python3
"""Small fixed fuzz budget; seeds also run in ordinary go test."""
import subprocess
from tools import ROOT

TARGETS = [("files", "FuzzFolderCursor"), ("files", "FuzzName"), ("users", "FuzzPHC"),
           ("httpx", "FuzzDecodeJSON"), ("upload", "FuzzUploadBudgets")]
for package, target in TARGETS:
    subprocess.run(["go", "test", "-mod=readonly", "./internal/"+package, "-run=^$", "-fuzz=^"+target+"$",
                    "-fuzztime=3s", "-parallel=2", "-timeout=30s"], cwd=ROOT, check=True, timeout=90)
