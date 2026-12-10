#!/usr/bin/env bash
# Make E3 (the nested Cluster API environment for A13) ready, idempotently, from the lab runner on lab-host or from any machine with the
# lab kubeconfig. Steps: the guest VM and its SSH tunnel (up.sh), Cluster API core, the Arcology manager at $IMG, and the etcd pool
# the A13 suite uses. Leaves hack/envs/capi/.kubeconfig (tunnel on 127.0.0.1:$LOCAL_API_PORT). Tear the tunnel down with `ensure.sh stop`.
# Env: IMG (manager image for the guest; required), JUMP (default user@198.51.100.55: the runner's known_hosts is keyed by IP),
#      SSH_KEY (private key whose public half goes into the guest; default ~/.ssh/id_ed25519), CAPI_VERSION (default v1.14.4).
set -euo pipefail
cd "$(dirname "$0")/../../.."
HERE=hack/envs/capi; PORT="${LOCAL_API_PORT:-16443}"; CAPI_VERSION="${CAPI_VERSION:-v1.14.4}"
log() { printf '[%s] ensure-capi: %s\n' "$(date +%T)" "$*"; }
if [ "${1:-}" = stop ]; then pkill -f "ssh .*-L $PORT:127.0.0.1:6443" 2>/dev/null || true; exit 0; fi
: "${IMG:?manager image for the guest}"
KEY="${SSH_KEY:-$HOME/.ssh/id_ed25519}"; PUB="$(mktemp)"; trap 'rm -f "$PUB"' EXIT
ssh-keygen -y -f "$KEY" > "$PUB"
log "guest VM, tunnel, kubeconfig (up.sh)"
JUMP="${JUMP:-user@198.51.100.55}" SSH_PUBKEY_FILE="$PUB" LOCAL_API_PORT="$PORT" bash $HERE/up.sh
export KUBECONFIG="$PWD/$HERE/.kubeconfig"
if ! kubectl get crd clusters.cluster.x-k8s.io >/dev/null 2>&1; then
  log "installing Cluster API core $CAPI_VERSION (clusterctl init --core; also installs the unused kubeadm providers)"
  clusterctl init --core "cluster-api:$CAPI_VERSION"
fi
for d in capi-controller-manager; do kubectl -n capi-system rollout status deploy/$d --timeout=300s; done
log "Arcology manager $IMG"
make deploy IMG="$IMG"
kubectl -n arcology-system rollout status deploy/arcology-controller-manager --timeout=300s
log "etcd pool lab-pool (single node: no anti-affinity)"
POOL_ANTI_AFFINITY=none bash hack/lab/setup-pool.sh lab-pool
kubectl get virtualizedcontrolplanedatastores -A 2>/dev/null | head -5 || true
log "ready"
