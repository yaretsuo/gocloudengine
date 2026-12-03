#!/usr/bin/env python3
"""Read-only EXPLAIN against the catalog seeded by beta6_load.py."""
import argparse
import json
from pathlib import Path
import subprocess
import uuid

ROOT = Path(__file__).resolve().parents[2]


def query(name, path):
    return (ROOT / "internal/files" / path).read_text().split(f"const {name} = `", 1)[1].split("`", 1)[0]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env-file", type=Path, required=True)
    parser.add_argument("--compose-file", type=Path, required=True)
    args = parser.parse_args()
    base = ["docker", "compose", "--env-file", str(args.env_file), "-f", str(args.compose_file)]
    config = json.loads(subprocess.check_output(base + ["config", "--format", "json"]))
    if not config["name"].startswith("gce-b6"):
        raise ValueError("use a disposable gce-b6* measurement fixture")
    admin = config["services"]["db"]["environment"]["POSTGRES_USER"]
    command = base + ["exec", "-T", "db", "psql", "-X", "-qAt", "-U", admin, "-d", "gocloudengine",
                      "-v", "ON_ERROR_STOP=1"]
    owner = uuid.UUID(subprocess.check_output(command + ["-c", """
        SELECT owner_id FROM files GROUP BY owner_id HAVING count(*) >= 30000
        ORDER BY count(*) DESC LIMIT 1
        """], text=True).strip())
    search = query("searchSQL", "search.go")
    trash = query("trashSQL", "trash.go")
    setup = f"""
        BEGIN READ ONLY;
        PREPARE gce_search(uuid,text,timestamptz,uuid,text,integer) AS {search};
        PREPARE gce_trash(uuid,timestamptz,uuid,text,integer) AS {trash};
    """
    settings = subprocess.check_output(command + ["-c", """
        SELECT json_object_agg(name, current_setting(name)) FROM pg_settings
        WHERE name IN ('shared_buffers','work_mem','maintenance_work_mem','max_connections','effective_cache_size',
                       'autovacuum','autovacuum_max_workers','autovacuum_work_mem','checkpoint_timeout',
                       'min_wal_size','max_wal_size','fsync','synchronous_commit','full_page_writes')
        """], text=True)
    plans = []
    position = "NULL,'00000000-0000-0000-0000-000000000000','',51"
    explain = "EXPLAIN (ANALYZE, BUFFERS, SETTINGS, FORMAT JSON) EXECUTE"
    for work_mem in ("2MB", "4MB"):
        for term in ("needle", "document", "x", "trash"):
            call = f"gce_search('{owner}','%{term}%',{position})" if term != "trash" else f"gce_trash('{owner}',{position})"
            plan = subprocess.check_output(command, input=f"{setup} SET LOCAL work_mem='{work_mem}'; {explain} {call};", text=True)
            plans.append(dict(work_mem=work_mem, term=term, plan=json.loads(plan)[0]))
    print(json.dumps({"settings": json.loads(settings), "queries": plans}, indent=2))


if __name__ == "__main__":
    main()
