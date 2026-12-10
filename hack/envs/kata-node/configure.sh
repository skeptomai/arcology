#!/usr/bin/env bash
# Configure a Kata node so its capacity is a number the scheduler knows, instead of a limit found by failure (design review, docs/kata-design-review.md, option A).
# Kata's runtime-rs backs each microVM's guest RAM with a file in the host's /dev/shm (a tmpfs) whenever virtio-fs is on; the tmpfs size is a node-wide
# ceiling the scheduler cannot see. This script (1) sizes /dev/shm, (2) advertises one "slot" per guest the tmpfs can hold as the node extended resource
# arcology.io/kata-slots, and (3) publishes a RuntimeClass whose overhead.podFixed declares what the microVM costs outside the containers: the memory
# and CPU of the microVM (memory as Kata's own chart declares for qemu-runtime-rs, CPU as measured) and one slot. Each Kata pod then consumes one slot.
# Usage: hack/envs/kata-node/configure.sh <node>
#   SHM_PERCENT=70   size of /dev/shm as a share of RAM (live remount; reverts at reboot unless PERSIST=1)
#   SLOTS=32         slots to advertise (measured: about 640 MB touched per control plane; keep SLOTS * 0.65 GB under the tmpfs size)
#   RC=arcology-kata-sized   RuntimeClass name (RuntimeClass overhead is immutable, so a changed class needs a new name or a delete)
#   OVERHEAD_MEM=320Mi, OVERHEAD_CPU=50m   what the microVM costs outside the containers. Memory: Kata's chart default, matching the measured 332-344 MiB. CPU: measured about
#                    30m (Kata pod minus plain pod, idle and light load); Kata's generic 250m cost capacity (23 per node, stopped on CPU requests) and was lowered.
#   PERSIST=0        1 = also write /etc/fstab so the size survives a reboot (backs up fstab first); 0 = live only
# Reverse: hack/envs/kata-node/unconfigure.sh <node>.
set -euo pipefail
NODE="${1:?usage: configure.sh <node>}"
[ "$NODE" = lab-node7 ] && { echo "refusing: lab-node7 is off limits" >&2; exit 2; }
SHM_PERCENT="${SHM_PERCENT:-70}"; SLOTS="${SLOTS:-32}"; RC="${RC:-arcology-kata-sized}"; PERSIST="${PERSIST:-0}"; OVERHEAD_CPU="${OVERHEAD_CPU:-50m}"; OVERHEAD_MEM="${OVERHEAD_MEM:-320Mi}"
. "$(dirname "${BASH_SOURCE[0]}")/../../lab/backend.sh"

echo "== /dev/shm on $NODE: size=${SHM_PERCENT}%"
ssh_node "$NODE" "sudo mount -o remount,size=${SHM_PERCENT}% /dev/shm; df -B1M /dev/shm | tail -1"
if [ "$PERSIST" = 1 ]; then
  ssh_node "$NODE" "set -e; sudo cp -n /etc/fstab /etc/fstab.pre-arcology; sudo sed -i '\\#^tmpfs[[:space:]]\\+/dev/shm#d' /etc/fstab; echo 'tmpfs /dev/shm tmpfs defaults,nosuid,nodev,size=${SHM_PERCENT}% 0 0' | sudo tee -a /etc/fstab >/dev/null; grep shm /etc/fstab"
fi

echo "== advertise $SLOTS arcology.io/kata-slots on $NODE"
kubectl patch node "$NODE" --subresource=status --type=json -p "[{\"op\":\"add\",\"path\":\"/status/capacity/arcology.io~1kata-slots\",\"value\":\"$SLOTS\"}]" >/dev/null
kubectl get node "$NODE" -o jsonpath='{.status.allocatable.arcology\.io/kata-slots}{"\n"}'

echo "== RuntimeClass $RC (overhead $OVERHEAD_MEM, $OVERHEAD_CPU, one slot)"
kubectl apply -f - <<YAML
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: $RC
  labels: {app.kubernetes.io/managed-by: arcology-lab}
handler: kata
overhead:
  podFixed:
    memory: $OVERHEAD_MEM
    cpu: $OVERHEAD_CPU
    arcology.io/kata-slots: "1"
scheduling:
  nodeSelector:
    kubernetes.io/hostname: $NODE
YAML
