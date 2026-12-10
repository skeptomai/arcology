#!/usr/bin/env bash
# Make one lab node a Kata node: install the Kata static release, enable the Pelagos CRI shim handler, and publish the
# RuntimeClass "arcology-kata" (handler kata) pinned to that node. Reversible with remove.sh. This is how lab-node9 was set up (the canary).
# Usage: hack/envs/kata-node/install.sh <node>      e.g. lab-node9
# Needs: Pelagos >= 0.65.114 on the node (pelagos-cri-shim-handlers installed by the package), /dev/kvm, x86_64, ~2 GB free in /opt.
# Refuses lab-node7 (another project's node). The download is checked against a pinned SHA-256.
set -euo pipefail
NODE="${1:?usage: install.sh <node>}"
[ "$NODE" = lab-node7 ] && { echo "refusing: lab-node7 is off limits" >&2; exit 2; }
KATA_VER="${KATA_VER:-4.4.0}"
KATA_SHA256="${KATA_SHA256:-ccbc0cbc591089d0c57012b78da64b23ef43e0bac0f869dc7bfebe8588c33986}"   # kata-static-4.4.0-amd64.tar.zst (from pelagos scripts/ci-shim-e2e.sh)
SHIM=/opt/kata/runtime-rs/bin/containerd-shim-kata-v2   # note: under runtime-rs/, not /opt/kata/bin/
. "$(dirname "${BASH_SOURCE[0]}")/../../lab/backend.sh"
SSH=(ssh_node "$NODE")

echo "== preflight on $NODE"
"${SSH[@]}" 'set -e; [ "$(uname -m)" = x86_64 ] || { echo "not x86_64"; exit 1; }; [ -c /dev/kvm ] || { echo "no /dev/kvm"; exit 1; }
  command -v pelagos-cri-shim-handlers >/dev/null || { echo "pelagos-cri-shim-handlers missing (Pelagos older than 0.65.111?)"; exit 1; }
  grep -q "cri.env" /etc/systemd/system/pelagos-cri.service || { echo "pelagos-cri.service lacks EnvironmentFile=-/etc/pelagos/cri.env"; exit 1; }
  pelagos --version; df -h /opt | tail -1'

echo "== install Kata $KATA_VER (checksum-verified)"
"${SSH[@]}" "set -e; W=\$(mktemp -d); cd \$W
  curl -sfL -o kata.tar.zst https://github.com/kata-containers/kata-containers/releases/download/$KATA_VER/kata-static-$KATA_VER-amd64.tar.zst
  echo '$KATA_SHA256  kata.tar.zst' | sha256sum -c -
  sudo tar --zstd -xf kata.tar.zst -C /; rm -rf \$W; ls $SHIM"

echo "== enable the handler (restarts pelagos-cri on $NODE; running pods survive)"
"${SSH[@]}" "sudo pelagos-cri-shim-handlers add kata=$SHIM; sleep 5; systemctl is-active pelagos-cri k3s-agent 2>/dev/null || systemctl is-active pelagos-cri k3s"

echo "== RuntimeClass arcology-kata (handler kata), pinned to $NODE; a dedicated name so Pelagos test scripts that create and delete the generic \"kata\" class never touch it"
kubectl apply -f - <<YAML
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: arcology-kata
  labels: {app.kubernetes.io/managed-by: arcology-lab}
handler: kata
overhead:
  podFixed: {memory: 320Mi, cpu: 50m}   # memory: Kata's chart default for qemu-runtime-rs; cpu: measured VM cost about 30m (Kata's default is 250m, about 8x too high for this workload); configure.sh adds the slot resource and sizes /dev/shm (docs/kata-design-review.md)
scheduling:
  nodeSelector:
    kubernetes.io/hostname: $NODE
YAML
echo "done. Verify: NODE=$NODE KUBECTL=kubectl RUNTIMES=kata <pelagos repo>/scripts/test-shim-runtimeclass-e2e.sh (it deletes the RuntimeClass afterwards; re-run this script's last step)"
