#!/usr/bin/env bash
# L5 scenario A13 in the nested environment (E3): a Cluster API Cluster uses a VirtualizedControlPlane as its control
# plane. Needs hack/envs/capi/up.sh, Cluster API core and Arcology installed there, and a ready pool named $POOL
# (hack/lab/setup-pool.sh with POOL_ANTI_AFFINITY=none). Uses CAPI_KUBECONFIG (default hack/envs/capi/.kubeconfig), not the ambient KUBECONFIG.
# Usage: hack/lab/capi.sh [runs]   Exits non-zero if any check fails.
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
# Always the nested environment. An ambient KUBECONFIG (the lab runner sets one for the lab cluster) must not win: the first acceptance run did that and
# ran A13 against the lab cluster. Override deliberately with CAPI_KUBECONFIG.
export KUBECONFIG="${CAPI_KUBECONFIG:-$HERE/../envs/capi/.kubeconfig}"
NS="${NS:-capi-test}"; CL=cp1; POOL="${POOL:-lab-pool}"; VERSION="${VERSION:-v1.35.5}"
RUNS="${1:-1}"
OUT="$HERE/results/capi-$(date +%Y%m%d-%H%M%S).txt"; mkdir -p "$HERE/results"
PASS=0; FAIL=0
say() { echo "$@" | tee -a "$OUT"; }
ok()  { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
cond() { kubectl -n $NS get cluster $CL -o jsonpath="{.status.conditions[?(@.type==\"$1\")].status}" 2>/dev/null; }
vcond() { kubectl -n $NS get vcp $CL -o jsonpath="{.status.conditions[?(@.type==\"$1\")].status}" 2>/dev/null; }
wait_for() { local t=$1; shift; local end=$(( $(date +%s) + t )); until "$@" >/dev/null 2>&1; do [ "$(date +%s)" -ge "$end" ] && return 1; sleep 3; done; }
is_true() { [ "$("$1" "$2")" = True ]; }

apply() {
  kubectl create ns $NS --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl apply -f - >/dev/null <<YAML
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: $CL, namespace: $NS}
spec:
  controlPlaneRef: {apiGroup: arcology.skeptomai.com, kind: VirtualizedControlPlane, name: $CL}
---
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $CL, namespace: $NS}
spec:
  version: $VERSION
  replicas: 1
  virtualization: {backend: Plain}
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
}

run_once() {
  say; say "===== run $1 of $RUNS ($(date -Is))"
  kubectl delete ns $NS --ignore-not-found --wait=true --timeout=300s >/dev/null 2>&1
  apply
  wait_for 400 is_true vcond Available && ok "the control plane is Available" || { bad "the control plane is Available"; return; }
  wait_for 120 is_true cond ControlPlaneInitialized && ok "Cluster ControlPlaneInitialized is True" || bad "Cluster ControlPlaneInitialized"
  [ "$(kubectl -n $NS get cluster $CL -o jsonpath='{.status.initialization.controlPlaneInitialized}')" = true ] && ok "Cluster status.initialization.controlPlaneInitialized is true" || bad "initialization.controlPlaneInitialized"
  wait_for 120 is_true cond ControlPlaneAvailable && ok "Cluster ControlPlaneAvailable is True (mirrors the control plane's Available)" || bad "Cluster ControlPlaneAvailable"
  host=$(kubectl -n $NS get cluster $CL -o jsonpath='{.spec.controlPlaneEndpoint.host}'); port=$(kubectl -n $NS get cluster $CL -o jsonpath='{.spec.controlPlaneEndpoint.port}')
  [ -n "$host" ] && [ "$port" = 6443 ] && ok "Cluster endpoint is populated ($host:$port)" || bad "Cluster endpoint" "$host:$port"
  [ "$(kubectl -n $NS get vcp $CL -o jsonpath='{.metadata.ownerReferences[0].kind}')" = Cluster ] && ok "the control plane is owned by the Cluster" || bad "owner reference"
  [ "$(kubectl -n $NS get vcp $CL -o jsonpath='{.metadata.labels.cluster\.x-k8s\.io/cluster-name}')" = $CL ] && ok "the control plane carries the cluster-name label" || bad "cluster-name label"
  clusterctl get kubeconfig $CL -n $NS 2>/dev/null | grep -q "server: https://$host:$port" && ok "clusterctl retrieves the kubeconfig" || bad "clusterctl get kubeconfig"
  wait_for 180 is_true cond RemoteConnectionProbe && ok "Cluster API connects to the tenant apiserver (RemoteConnectionProbe True)" || bad "RemoteConnectionProbe"
  n=$(kubectl -n $NS get cluster $CL -o jsonpath='{.status.controlPlane.replicas}{"/"}{.status.controlPlane.readyReplicas}' 2>/dev/null); say "     Cluster controlPlane replicas/ready: $n"

  # pause: the Cluster's spec.paused pauses the control plane; changes made while paused are not applied
  kubectl -n $NS patch cluster $CL --type=merge -p '{"spec":{"paused":true}}' >/dev/null
  wait_for 90 is_true vcond Paused && ok "pausing the Cluster pauses the control plane (Paused True)" || bad "Cluster pause reaches the control plane"
  kubectl -n $NS patch vcp $CL --type=merge -p '{"spec":{"replicas":2}}' >/dev/null; sleep 30
  [ "$(kubectl -n $NS get deploy $CL-controlplane -o jsonpath='{.spec.replicas}' 2>/dev/null)" = 1 ] && ok "no change is applied while paused" || bad "no change while paused" "$(kubectl -n $NS get deploy -o name)"
  kubectl -n $NS patch cluster $CL --type=merge -p '{"spec":{"paused":false}}' >/dev/null
  wait_for 120 eval '[ "$(kubectl -n '$NS' get deploy '$CL'-controlplane -o jsonpath="{.status.readyReplicas}")" = 2 ]' && ok "resuming applies the change (2 replicas ready)" || bad "resume applies the change"
  [ "$(vcond Paused)" = False ] && ok "Paused is False after resume" || bad "Paused cleared"

  # deletion: deleting the Cluster deletes the control plane, and nothing is left behind
  kubectl -n $NS delete cluster $CL --wait=false >/dev/null
  wait_for 300 eval '! kubectl -n '$NS' get vcp '$CL'' && ok "deleting the Cluster deletes the control plane" || bad "Cluster deletion deletes the control plane"
  wait_for 120 eval '! kubectl -n '$NS' get cluster '$CL'' && ok "the Cluster is gone" || bad "the Cluster is gone"
  # pods take a few seconds to terminate (the apiserver's shutdown delay), so wait for the namespace to empty
  wait_for 90 eval '[ "$(kubectl -n '$NS' get deploy,svc,pdb,secret,pod -o name 2>/dev/null | wc -l)" = 0 ]' && ok "no orphans in the namespace" || bad "no orphans" "$(kubectl -n $NS get deploy,svc,pdb,secret,pod -o name 2>/dev/null | tr '\n' ' ')"
  t=$(kubectl get virtualizedcontrolplanedatastores $POOL -o jsonpath='{.status.tenants}' 2>/dev/null); [ -z "$t" ] || [ "$t" = 0 ] && ok "the pool has released the tenant" || bad "pool tenant released" "$t"
}
say "L5 Cluster API suite (A13), $(date -Is), $(clusterctl version -o short 2>/dev/null)"
for i in $(seq 1 "$RUNS"); do run_once "$i"; done
say; say "== summary: $PASS passed, $FAIL failed (log: results/$(basename "$OUT"))"
[ "$FAIL" -eq 0 ]
