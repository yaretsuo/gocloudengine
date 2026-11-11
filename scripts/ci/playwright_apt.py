#!/usr/bin/env python3
"""Select the signed official Ubuntu archive before Playwright invokes APT."""
from pathlib import Path
import re

SOURCES = Path("/etc/apt/sources.list.d/ubuntu.sources")
MIRRORS = Path("/etc/apt/apt-mirrors.txt")
AZURE = "http://azure.archive.ubuntu.com/ubuntu/"
OFFICIAL = "https://archive.ubuntu.com/ubuntu/"
SECURITY = "https://security.ubuntu.com/ubuntu/"
SECURITY_HTTP = "http://security.ubuntu.com/ubuntu/"
UBUNTU_KEY = "/usr/share/keyrings/ubuntu-archive-keyring.gpg"


def select_official_mirror(sources=SOURCES, mirrors=MIRRORS):
    source_text = sources.read_text()
    mirror_uri = "mirror+file:" + str(mirrors)
    stanzas = re.split(r"\n\s*\n", source_text.strip())
    ubuntu_uris = []
    for stanza in stanzas:
        uri_lines = [line.removeprefix("URIs:").split() for line in stanza.splitlines()
                     if line.startswith("URIs:")]
        for uris in uri_lines:
            if (not any(line == "Signed-By: " + UBUNTU_KEY for line in stanza.splitlines())
                    or any(line.startswith("Trusted:") for line in stanza.splitlines())):
                raise ValueError("Ubuntu source must retain the archive Signed-By keyring")
            ubuntu_uris.extend(uris)
    if (not any(uri in (mirror_uri, AZURE, OFFICIAL) for uri in ubuntu_uris)
            or not set(ubuntu_uris) <= {mirror_uri, AZURE, OFFICIAL, SECURITY, SECURITY_HTTP}):
        raise ValueError("unrecognized Ubuntu archive source")

    if mirror_uri in ubuntu_uris:
        lines = mirrors.read_text().splitlines(keepends=True)
        urls = [line.split()[0] for line in lines if line.split()]
        if OFFICIAL not in urls or not set(urls) <= {AZURE, OFFICIAL, SECURITY}:
            raise ValueError("unexpected Ubuntu mirror list")
        if AZURE in urls:
            mirrors.write_text("".join(line for line in lines if not line.split() or line.split()[0] != AZURE))

    if AZURE in ubuntu_uris:
        source_text = "".join(
            line.replace(AZURE, OFFICIAL) if line.startswith("URIs:") else line
            for line in source_text.splitlines(keepends=True)
        )
        sources.write_text(source_text)

    print("Playwright APT source: signed official Ubuntu archive selected", flush=True)


if __name__ == "__main__":
    select_official_mirror()
