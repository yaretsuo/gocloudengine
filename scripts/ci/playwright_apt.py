#!/usr/bin/env python3
"""Select the signed official Ubuntu archive before Playwright invokes APT."""
from pathlib import Path
import re

SOURCES = Path("/etc/apt/sources.list.d/ubuntu.sources")
MIRRORS = Path("/etc/apt/apt-mirrors.txt")
AZURE = "http://azure.archive.ubuntu.com/ubuntu/"
OFFICIAL = "https://archive.ubuntu.com/ubuntu/"
SECURITY = "https://security.ubuntu.com/ubuntu/"
UBUNTU_KEY = "/usr/share/keyrings/ubuntu-archive-keyring.gpg"
FIELD = re.compile(r"^([a-z][a-z0-9-]*):[ \t]*([^\n]*(?:\n[ \t]+[^\n]*)*)", re.I | re.M)
UNSAFE_FIELDS = {"trusted", "allow-insecure", "allow-weak", "allow-downgrade-to-insecure"}
ARCHIVE_URIS = {uri.rstrip("/") for uri in (
    AZURE, AZURE.replace("http:", "https:"), OFFICIAL, OFFICIAL.replace("https:", "http:"))}
SECURITY_URIS = {SECURITY.rstrip("/"), SECURITY.replace("https:", "http:").rstrip("/")}


def select_official_mirror(sources=SOURCES, mirrors=MIRRORS):
    source_text = sources.read_text()
    mirror_uri = "mirror+file:" + str(mirrors)
    parts = re.split(r"(\n[ \t]*\n)", source_text)
    has_archive = False
    for index in range(0, len(parts), 2):
        stanza = parts[index]
        fields = {}
        for field in FIELD.finditer(stanza):
            name = field[1].lower()
            if name in fields:
                raise ValueError("duplicate Ubuntu source field: " + name)
            fields[name] = field
        if not fields:
            continue
        if (fields.keys() & UNSAFE_FIELDS or "signed-by" not in fields
                or fields["signed-by"][2].split() != [UBUNTU_KEY]):
            raise ValueError("Ubuntu source must retain the archive Signed-By keyring")
        if "uris" not in fields or not fields["uris"][2].split():
            raise ValueError("unrecognized Ubuntu archive source")

        uri_field = fields["uris"]
        suites = fields["suites"][2].split() if "suites" in fields else []
        security_only = suites and all(suite.endswith("-security") for suite in suites)
        destinations = []
        for uri in uri_field[2].split():
            if uri == mirror_uri or uri.rstrip("/") in ARCHIVE_URIS:
                # Runner mirror lists can change independently of this job.
                # Keep the signed stanza and select our fixed HTTPS endpoint.
                destinations.append(SECURITY if security_only else OFFICIAL)
            elif uri.rstrip("/") in SECURITY_URIS:
                destinations.append(SECURITY)
            else:
                raise ValueError("unrecognized Ubuntu archive source")
        has_archive |= OFFICIAL in destinations
        parts[index] = (stanza[:uri_field.start()] + "URIs: " + " ".join(dict.fromkeys(destinations))
                        + stanza[uri_field.end():])
    if not has_archive:
        raise ValueError("unrecognized Ubuntu archive source")

    updated = "".join(parts)
    if updated != source_text:
        sources.write_text(updated)

    print("Playwright APT source: signed official Ubuntu archive selected", flush=True)


if __name__ == "__main__":
    select_official_mirror()
