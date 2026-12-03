#!/usr/bin/env python3
"""Sample an isolated Linux Docker fixture. Run on the Docker host with /proc access."""
import argparse
import json
from os import statvfs
from pathlib import Path
import subprocess
import time

CGROUP = Path("/sys/fs/cgroup")


def counters(path):
    result = {}
    for line in path.read_text().splitlines():
        fields = line.split()
        if len(fields) > 1 and fields[1].isdecimal():
            result[fields[0].rstrip(":")] = int(fields[1])
    return result


def group(pid):
    unified = Path(f"/proc/{pid}/cgroup").read_text().split("0::", 1)[1].strip()
    return CGROUP / unified.lstrip("/")


def memory(path):
    stats = counters(path / "memory.stat")
    return dict(
        charged=int((path / "memory.current").read_text()),
        peak=int((path / "memory.peak").read_text()),
        swap=int((path / "memory.swap.current").read_text()),
        inactive_file=stats["inactive_file"],
        anon=stats["anon"], file=stats["file"], shmem=stats["shmem"],
        cpu_usec=counters(path / "cpu.stat")["usage_usec"],
        events=counters(path / "memory.events"),
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--seconds", type=float, required=True)
    parser.add_argument("--interval", type=float, default=5)
    parser.add_argument("--container", action="append", default=[], metavar="NAME=ID")
    parser.add_argument("--unit", action="append", default=[], metavar="SYSTEMD-UNIT")
    parser.add_argument("--filesystem", type=Path, default=Path("/"))
    args = parser.parse_args()
    if args.seconds <= 0 or args.interval <= 0:
        parser.error("seconds and interval must be positive")

    containers = {}
    for binding in args.container:
        name, _, container = binding.partition("=")
        raw = subprocess.check_output(["docker", "inspect", "--format", "{{.State.Pid}}", container], text=True)
        pid = int(raw)
        containers[name] = pid, group(pid)
    units = {}
    for name in args.unit:
        path = subprocess.check_output(["systemctl", "show", "-p", "ControlGroup", "--value", name], text=True).strip()
        if not path.startswith("/"):
            raise ValueError(f"{name} has no running systemd cgroup")
        units[name] = CGROUP / path.lstrip("/")

    started = time.monotonic()
    while True:
        seconds = time.monotonic() - started
        sample = dict(seconds=seconds, host=counters(Path("/proc/meminfo")))
        with Path("/proc/stat").open() as stat:
            sample["cpu_ticks"] = [int(field) for field in stat.readline().split()[1:]]
        sample["containers"] = {
            name: dict(memory(path), rss_kib=counters(Path(f"/proc/{pid}/status"))["VmRSS"])
            for name, (pid, path) in containers.items()
        }
        sample["units"] = {name: memory(path) for name, path in units.items()}
        disk = statvfs(args.filesystem)
        sample["disk_available_bytes"] = disk.f_bavail * disk.f_frsize
        sample["disk_available_inodes"] = disk.f_favail
        print(json.dumps(sample, separators=(",", ":")), flush=True)
        if seconds >= args.seconds:
            break
        time.sleep(args.interval)


if __name__ == "__main__":
    main()
