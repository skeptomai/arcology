#!/usr/bin/env bash
# Delete leftover end-to-end test namespaces (arcology-e2e-*) on the lab cluster.
#
# Every lab test runs in its own namespace named arcology-e2e-<random> (see
# docs/implementation-plan.md, "Blast-radius rules for lab tests"). If a test run is killed, the
# namespace is left behind; this removes it. It only ever matches that exact prefix.
#
# Usage: hack/sweep-e2e.sh          list leftovers and exit
#        hack/sweep-e2e.sh --yes    delete them
set -euo pipefail

PREFIX="arcology-e2e-"

mapfile -t LEFTOVERS < <(kubectl get namespaces -o name | sed 's#^namespace/##' | grep "^${PREFIX}" || true)

if [[ ${#LEFTOVERS[@]} -eq 0 ]]; then
  echo "No leftover ${PREFIX}* namespaces."
  exit 0
fi

echo "Leftover ${PREFIX}* namespaces:"
printf '  %s\n' "${LEFTOVERS[@]}"

if [[ "${1:-}" != "--yes" ]]; then
  echo "Re-run with --yes to delete them."
  exit 0
fi

for ns in "${LEFTOVERS[@]}"; do
  kubectl delete namespace "${ns}" --wait=false
done
echo "Deletion requested for ${#LEFTOVERS[@]} namespace(s)."
