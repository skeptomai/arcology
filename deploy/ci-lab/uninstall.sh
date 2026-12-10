#!/usr/bin/env bash
# Remove the lab-suite runner from lab-host (keeps state, caches and secrets unless --purge). Delete the runner row in the Forgejo web UI afterwards.
set -euo pipefail
NAZGUL="${NAZGUL:-root@lab-host.example.ts.net}"
r() { ssh -o BatchMode=yes "${NAZGUL}" "$@"; }
r 'systemctl disable --now arcology-lab-runner.service 2>/dev/null || true; rm -f /etc/systemd/system/arcology-lab-runner.service; systemctl daemon-reload; pelagos image rm arcology-lab-runner:13.2.2-kubectl1.35.5 2>/dev/null || true; rm -rf /srv/lab-storage/opt/arcology-ci-lab'
if [ "${1:-}" = "--purge" ]; then r 'rm -rf /srv/lab-storage/arcology-ci-lab'; echo "purged state, caches and secrets"; else echo "kept /srv/lab-storage/arcology-ci-lab (state, caches, secrets); --purge removes it"; fi
