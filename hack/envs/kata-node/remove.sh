#!/usr/bin/env bash
# Undo install.sh on one node: delete the RuntimeClass, remove the handler, delete /opt/kata. Usage: remove.sh <node>
set -euo pipefail
NODE="${1:?usage: remove.sh <node>}"
[ "$NODE" = lab-node7 ] && { echo "refusing: lab-node7 is off limits" >&2; exit 2; }
. "$(dirname "${BASH_SOURCE[0]}")/../../lab/backend.sh"
SSH=(ssh_node "$NODE")
kubectl get pods -A -o jsonpath='{range .items[?(@.spec.runtimeClassName=="arcology-kata")]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}' | grep . && { echo "Kata pods still exist; delete them first" >&2; exit 1; } || true
kubectl delete runtimeclass arcology-kata --ignore-not-found
"${SSH[@]}" 'sudo pelagos-cri-shim-handlers remove kata; sudo rm -rf /opt/kata; ps -eo pid,args | grep -E "[q]emu-system|[v]irtiofsd" || true; ls /run/kata 2>/dev/null'
echo "done. Orphan qemu/virtiofsd processes or /run/kata entries listed above (if any) are left from killed VMs: remove by hand."
