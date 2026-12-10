#!/usr/bin/env bash
# Remove the Arcology CI runner from lab-host. Run from the workstation.
#
# Stops and removes the service and the local image. Runner state and caches under
# /srv/lab-storage/arcology-ci are kept unless you pass --purge.
# Afterwards, delete the runner entry in the Forgejo web UI (repository settings, Actions, Runners).
set -euo pipefail

NAZGUL="${NAZGUL:-root@lab-host.example.ts.net}"
STATE=/srv/lab-storage/arcology-ci
OPT=/srv/lab-storage/opt/arcology-ci
IMAGE=arcology-ci-runner:13.2.2-go1.26

r() { ssh -o BatchMode=yes "${NAZGUL}" "$@"; }

r "systemctl disable --now arcology-runner.service 2>/dev/null || true; rm -f /etc/systemd/system/arcology-runner.service; systemctl daemon-reload; pelagos image rm ${IMAGE} 2>/dev/null || true"
echo "Service and image removed."

if [[ "${1:-}" == "--purge" ]]; then
  r "rm -rf -- '${STATE:?}' '${OPT:?}'"
  echo "Runner state, caches and installed files removed."
else
  echo "Runner state and caches kept under ${STATE} (use --purge to delete them)."
fi
