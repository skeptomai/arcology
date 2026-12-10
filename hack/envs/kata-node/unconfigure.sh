#!/usr/bin/env bash
# Undo configure.sh on one node: delete the sized RuntimeClass, remove the slot resource, restore /dev/shm to size=50% (and the fstab backup if PERSIST was used).
# Usage: hack/envs/kata-node/unconfigure.sh <node>     (RC=<name> if configure.sh used another class name)
set -euo pipefail
NODE="${1:?usage: unconfigure.sh <node>}"; RC="${RC:-arcology-kata-sized}"
. "$(dirname "${BASH_SOURCE[0]}")/../../lab/backend.sh"
kubectl get pods -A -o jsonpath="{range .items[?(@.spec.runtimeClassName==\"$RC\")]}{.metadata.namespace}/{.metadata.name}{\"\\n\"}{end}" | grep . && { echo "pods still use $RC; delete them first" >&2; exit 1; } || true
kubectl delete runtimeclass "$RC" --ignore-not-found
kubectl patch node "$NODE" --subresource=status --type=json -p '[{"op":"remove","path":"/status/capacity/arcology.io~1kata-slots"}]' 2>&1 | tail -1 || true
ssh_node "$NODE" 'sudo mount -o remount,size=50% /dev/shm; df -B1M /dev/shm | tail -1; [ -f /etc/fstab.pre-arcology ] && sudo cp /etc/fstab.pre-arcology /etc/fstab && echo "fstab restored"; true'
