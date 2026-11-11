#!/usr/bin/env python3
"""Install signed, exact Docker packages only on disposable GitHub Ubuntu runners."""
import json
import os
from pathlib import Path
import platform
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import time

from docker_guard import MINIMUM, validate_versions, version_tuple

ROOT = Path(__file__).resolve().parents[2]
SOURCE = "/etc/apt/sources.list.d/gce-docker.sources"
KEY = "/etc/apt/keyrings/gce-docker.gpg"
KEY_FINGERPRINT = "9DC858229FC7DD38854AE2D88D81803C0EBFCD88"
PACKAGES = {"docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"}
CONFLICTS = ("docker.io", "docker-compose", "docker-compose-v2", "docker-doc", "docker-buildx",
             "podman-docker", "containerd", "runc", "moby-engine", "moby-cli", "moby-containerd",
             "moby-runc", "moby-buildx", "moby-compose", "docker-ce-rootless-extras")
API_PROBE_ATTEMPTS = 8


def command(args, **kwargs):
    print("+ "+shlex.join(args), flush=True)
    try:
        return subprocess.run(args, check=True, text=True, timeout=240, **kwargs)
    except (subprocess.CalledProcessError, subprocess.TimeoutExpired) as error:
        # Captured version/dpkg errors must still reach the setup artifact.
        for value, stream in ((error.stdout, sys.stdout), (error.stderr, sys.stderr)):
            if value:
                print(value.decode(errors="replace") if isinstance(value, bytes) else value, file=stream, flush=True)
        raise


def require_hosted_runner():
    if any(os.environ.get(k) != v for k, v in {
        "GITHUB_ACTIONS":"true", "RUNNER_ENVIRONMENT":"github-hosted",
        "RUNNER_OS":"Linux", "RUNNER_ARCH":"X64",
    }.items()):
        raise RuntimeError("Docker provisioning requires a disposable GitHub-hosted Linux/X64 runner")
    release = platform.freedesktop_os_release()
    if (release.get("ID"), release.get("VERSION_ID"), release.get("VERSION_CODENAME")) != ("ubuntu", "24.04", "noble"):
        raise RuntimeError("Docker provisioning supports only Ubuntu 24.04 noble")
    for name in ("RUNNER_TEMP", "GITHUB_ENV", "GITHUB_PATH"):
        if not os.environ.get(name):
            raise RuntimeError("missing runner file/directory: "+name)
    for name in ("sudo", "apt-get", "apt-mark", "dpkg", "dpkg-query", "curl", "gpg", "systemctl"):
        if not shutil.which(name):
            raise RuntimeError("missing runner prerequisite: "+name)
    if command(["dpkg", "--print-architecture"], capture_output=True).stdout.strip() != "amd64":
        raise RuntimeError("unexpected dpkg architecture")


def load_spec():
    spec = json.loads((ROOT/"scripts/ci/docker.lock.json").read_text())
    if (spec["repository"], spec["suite"], spec["architecture"]) != ("https://download.docker.com/linux/ubuntu", "noble", "amd64"):
        raise RuntimeError("Docker repository/platform lock is invalid")
    if set(spec["packages"]) != PACKAGES or any(not re.fullmatch(r"[0-9][0-9A-Za-z.+:~_-]*", v) for v in spec["packages"].values()):
        raise RuntimeError("every Docker package must have an exact version")
    if version_tuple(spec["engine"]) < MINIMUM:
        raise RuntimeError("locked Docker version is below the security guard")
    expected = {
        "docker-ce":"5:"+spec["engine"], "docker-ce-cli":"5:"+spec["engine"],
        "docker-buildx-plugin":spec["buildx"], "docker-compose-plugin":spec["compose"],
    }
    if any(not spec["packages"][p].startswith(v+"-") for p,v in expected.items()):
        raise RuntimeError("Docker binary/package version locks disagree")
    return spec


def apt(*args):
    # Only Docker's signed index is refreshed/used, not unrelated runner repos.
    return command(["sudo", "env", "DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=l", "apt-get",
                    "-o", "DPkg::Lock::Timeout=60", "-o", "Acquire::Retries=3",
                    "-o", "Acquire::https::Timeout=30", "-o", "Dir::Etc::sourcelist="+SOURCE,
                    "-o", "Dir::Etc::sourceparts=-", *args])


def verify_key_fingerprint(listing):
    # In GnuPG's colon format, field 10 of the fpr record following pub is
    # the full primary-key fingerprint. Subkey fingerprints are not identities
    # of the signing certificate; reject bundles containing additional keys.
    primary = []
    awaiting_primary = False
    for line in listing.splitlines():
        fields = line.split(":")
        if fields[0] == "pub":
            primary.append(None)
            awaiting_primary = True
        elif fields[0] in ("sec", "ssb"):
            raise RuntimeError("Docker signing key must contain only a public certificate")
        elif fields[0] == "sub":
            awaiting_primary = False
        elif fields[0] == "fpr" and awaiting_primary:
            value = fields[9] if len(fields) > 9 else ""
            if re.fullmatch(r"[0-9A-Fa-f]{40}", value):
                primary[-1] = value.upper()
            awaiting_primary = False
    if primary != [KEY_FINGERPRINT]:
        raise RuntimeError("Docker signing key primary fingerprint does not match the pinned identity")


def restart_diagnostics():
    """Collect bounded daemon evidence without replacing the startup failure."""
    checks = (
        ["sudo", "systemctl", "status", "--no-pager", "--full", "--lines=40",
         "containerd.service", "docker.service", "docker.socket"],
        ["sudo", "systemctl", "show", "--no-pager",
         "-p", "LoadState", "-p", "ActiveState", "-p", "SubState", "-p", "Result",
         "-p", "ExecMainCode", "-p", "ExecMainStatus", "-p", "FragmentPath",
         "-p", "DropInPaths", "-p", "ExecStart", "-p", "Listen",
         "containerd.service", "docker.service", "docker.socket"],
        ["sudo", "journalctl", "--boot", "--no-pager", "--lines=150",
         "-u", "containerd.service", "-u", "docker.service", "-u", "docker.socket"],
        ["sudo", "ls", "-ld", "/run/docker.sock", "/var/run/docker.sock",
         "/run/containerd/containerd.sock"],
    )
    for args in checks:
        print("+ "+shlex.join(args), flush=True)
        try:
            result = subprocess.run(args, capture_output=True, text=True, check=False, timeout=20)
        except (OSError, subprocess.TimeoutExpired) as error:
            print("diagnostic command unavailable: "+str(error), file=sys.stderr, flush=True)
            continue
        if result.stdout:
            print(result.stdout, end="" if result.stdout.endswith("\n") else "\n", flush=True)
        if result.stderr:
            print(result.stderr, end="" if result.stderr.endswith("\n") else "\n", file=sys.stderr, flush=True)
        print("diagnostic exit status: "+str(result.returncode), flush=True)


def docker_api_version():
    """Query the local daemon; a running systemd unit alone is not readiness."""
    environment = dict(os.environ, DOCKER_HOST="unix:///var/run/docker.sock", DOCKER_CONTEXT="default")
    try:
        result = subprocess.run(["/usr/bin/docker", "info", "--format", "{{.ServerVersion}}"],
                                capture_output=True, text=True, check=False, timeout=5, env=environment)
    except (OSError, subprocess.TimeoutExpired) as error:
        print("Docker API probe failed: "+str(error), flush=True)
        return None
    if result.returncode != 0:
        print("Docker API probe failed: "+result.stderr.strip(), flush=True)
        return None
    return result.stdout.strip() or None


def wait_for_docker_api(engine):
    for attempt in range(API_PROBE_ATTEMPTS):
        version = docker_api_version()
        if version == engine:
            return True
        print("Docker API version: "+str(version)+"; expected "+engine, flush=True)
        if attempt + 1 < API_PROBE_ATTEMPTS:
            time.sleep(2)
    return False


def ensure_docker_api(engine):
    # APT may already have started the exact daemon. Do not interrupt it.
    if wait_for_docker_api(engine):
        return
    try:
        # Quiesce Docker and socket activation before touching containerd.
        command(["sudo", "systemctl", "stop", "docker.socket"])
        command(["sudo", "systemctl", "stop", "docker.service"])
        command(["sudo", "systemctl", "restart", "containerd.service"])
        # A previous failed auto-start can have exhausted Docker's start limit.
        command(["sudo", "systemctl", "reset-failed", "docker.service", "docker.socket"])
        command(["sudo", "systemctl", "start", "docker.socket"])
        command(["sudo", "systemctl", "start", "docker.service"])
        if not wait_for_docker_api(engine):
            raise RuntimeError("Docker API did not become ready at the locked engine version")
    except (OSError, RuntimeError, subprocess.CalledProcessError, subprocess.TimeoutExpired):
        restart_diagnostics()
        raise


def setup():
    require_hosted_runner()  # Before privileged operations or service changes.
    spec = load_spec()
    with tempfile.TemporaryDirectory(prefix="gce-docker-") as directory:
        temp = Path(directory)
        asc, key, source = temp/"docker.asc", temp/"docker.gpg", temp/"docker.sources"
        command(["curl", "--fail", "--show-error", "--silent", "--location", "--proto", "=https",
                 "--proto-redir", "=https", "--tlsv1.2", "--retry", "2", "--max-time", "30",
                 "--output", str(asc), spec["repository"]+"/gpg"])
        listing = command(["gpg", "--batch", "--no-options", "--homedir", str(temp),
                           "--show-keys", "--with-colons", str(asc)], capture_output=True).stdout
        verify_key_fingerprint(listing)
        command(["gpg", "--batch", "--no-options", "--homedir", str(temp), "--dearmor", "--output", str(key), str(asc)])
        source.write_text("Types: deb\nURIs: "+spec["repository"]+"\nSuites: noble\nComponents: stable\nArchitectures: amd64\nSigned-By: "+KEY+"\n")
        command(["sudo", "install", "-d", "-m", "0755", "/etc/apt/keyrings"])
        command(["sudo", "install", "-m", "0644", str(key), KEY])
        # Known Docker source files on runner images can use another Signed-By.
        # Never delete Docker storage, volumes, credentials or daemon config.
        command(["sudo", "rm", "-f", "/etc/apt/sources.list.d/docker.list", "/etc/apt/sources.list.d/docker.sources"])
        command(["sudo", "install", "-m", "0644", str(source), SOURCE])
    apt("-o", "APT::Update::Error-Mode=any", "update")
    installed = []
    for name in CONFLICTS:
        status = subprocess.run(["dpkg-query", "--show", "--showformat=${db:Status-Status}", name],
                                capture_output=True, text=True, timeout=15, check=False)
        if status.returncode not in (0, 1):
            raise RuntimeError("cannot inspect conflicting package: "+name)
        if status.returncode == 0 and status.stdout.strip() == "installed":
            installed.append(name)
    if installed:
        apt("remove", "-y", "--allow-change-held-packages", *installed)
    pins = [name+"="+version for name,version in spec["packages"].items()]
    # Reinstall also replaces manually overwritten packaged CLI plugin files.
    apt("install", "-y", "--no-install-recommends", "--reinstall", "--allow-downgrades", "--allow-change-held-packages", *pins)
    command(["sudo", "apt-mark", "hold", *spec["packages"]])
    actual = command(["dpkg-query", "--show", "--showformat=${Package}=${Version}\\n", *spec["packages"]], capture_output=True).stdout
    if dict(line.split("=", 1) for line in actual.splitlines()) != spec["packages"]:
        raise RuntimeError("installed Docker package versions differ from lock")
    print(actual, flush=True)
    command(["sudo", "systemctl", "daemon-reload"])
    ensure_docker_api(spec["engine"])

    # Select the packaged CLI/plugins without shadowing setup-python/setup-go.
    config = Path(os.environ["RUNNER_TEMP"])/"gce-docker-config"
    config.mkdir(exist_ok=True)
    (config/"config.json").write_text(json.dumps({"cliPluginsExtraDirs":["/usr/libexec/docker/cli-plugins"]})+"\n")
    shim = Path(os.environ["RUNNER_TEMP"])/"gce-docker-bin"
    shim.mkdir(exist_ok=True)
    (shim/"docker").unlink(missing_ok=True)
    (shim/"docker").symlink_to("/usr/bin/docker")
    values = {"DOCKER_CONFIG":str(config), "DOCKER_HOST":"unix:///var/run/docker.sock", "DOCKER_CONTEXT":"default"}
    os.environ.update(values)
    report = json.loads(command(["/usr/bin/docker", "version", "--format", "{{json .}}"], capture_output=True).stdout)
    versions = validate_versions(report)  # Both client and daemon; no guard bypass.
    if any(v != spec["engine"] for v in versions.values()):
        raise RuntimeError("Docker client/server do not match the locked engine version")
    compose = command(["/usr/bin/docker", "compose", "version", "--short"], capture_output=True).stdout.strip().removeprefix("v")
    buildx = command(["/usr/bin/docker", "buildx", "version"], capture_output=True).stdout.split()
    if compose != spec["compose"] or len(buildx) < 2 or buildx[1] != "v"+spec["buildx"]:
        raise RuntimeError("active Compose/Buildx plugin does not match the lock")
    with Path(os.environ["GITHUB_ENV"]).open("a") as file:
        file.write("".join(k+"="+v+"\n" for k,v in values.items()))
    with Path(os.environ["GITHUB_PATH"]).open("a") as file:
        file.write(str(shim)+"\n")
    print("PASS: pinned Docker "+json.dumps({**versions,"compose":compose,"buildx":buildx[1]}), flush=True)


if __name__ == "__main__":
    setup()
