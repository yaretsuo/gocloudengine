"""Generate versioned Compose bytes and verify all deployment roles, including ops."""
import argparse
import json
import re
import sys


REPOSITORY = "yaretsuo/gocloudengine"
COMPOSE = "deploy/oci/compose.yaml"


def references(version, repository):
    if not re.fullmatch(r"[a-z0-9][a-z0-9_.-]*/[a-z0-9][a-z0-9_.-]*", repository):
        raise ValueError("expected owner/repository")
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9]+(?:[.-][A-Za-z0-9]+)*)?|dry-run-[0-9a-f]{40}", version) or len(version) > 101:
        raise ValueError("expected a versioned release or dry-run SHA")
    return f"ghcr.io/{repository}:{version}", f"ghcr.io/{repository}-db:{version}"


def render(template, version, repository):
    app, db = references(version, repository)
    for name, image in (("GCE_APP_IMAGE", app), ("GCE_DB_IMAGE", db)):
        marker = "${" + name + ":?set " + name + "}"
        if template.count(marker) != 1:
            raise ValueError("expected exactly one " + name + " placeholder")
        template = template.replace(marker, image)
    return template


def verify(model, version, repository, pins=None):
    app, db = references(version, repository)
    if pins is not None:
        app_digest, db_digest = pins
        if app_digest == db_digest or not all(re.fullmatch(r"sha256:[0-9a-f]{64}", d) for d in pins):
            raise ValueError("invalid or identical manifest digests")
        app += "@" + app_digest
        db += "@" + db_digest
    expected = dict.fromkeys(("app", "secrets-init", "setup-token", "bootstrap-gateway"), app)
    expected.update(dict.fromkeys(("db", "db-bootstrap", "db-grants", "migrate", "backup", "restore"), db))
    actual = {name: service["image"] for name, service in model["services"].items()}
    if actual != expected:
        raise ValueError("unexpected deployment services, image versions or manifest digests")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Check published Compose config JSON on stdin")
    parser.add_argument("--version", required=True)
    parser.add_argument("--repository", default=REPOSITORY)
    parser.add_argument("--app-digest", required=True)
    parser.add_argument("--db-digest", required=True)
    args = parser.parse_args()
    verify(json.load(sys.stdin), args.version, args.repository, (args.app_digest, args.db_digest))
    print("PASS: verified all ten service pins")
