#!/bin/sh
set -eu

# Compose restart can start a one-shot service before Docker has reattached
# PostgreSQL to the network. The regular up path also waits on Compose health.
if ! timeout 30 sh -c 'until pg_isready -q -t 2; do sleep 1; done'; then
    echo "PostgreSQL did not become reachable within 30 seconds" >&2
    exit 1
fi

exec "$@"
