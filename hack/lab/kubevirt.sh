#!/usr/bin/env bash
# L6 KubeVirt-specific checks (milestone M12); BACKEND=KubeVirt is forced.
#   V1  silent failure (the paper's D2): the apiserver dies inside a VM that stays Running. Available must go False within the bound
#       with a specific reason, Ready must not stay True, and everything recovers when the component is back. The apiserver is
#       stopped with the debug-stop key of the guest's ConfigMap (the guest agent acts on it), since nobody can log into the guest.
#   V2  VM kill: delete the VM's launcher pod; the VM restarts by itself and the control plane recovers without manual action.
#   V3  CloudInit delivery: a tenant whose material is attached as disks (no virtiofs) becomes Available.
# Not covered: node drain (it would disturb the other workloads on the lab nodes); a drain is expected to behave like V2 (a restart),
# because the lab has no shared read-write storage for live migration.
# Usage: RUNS=3 hack/lab/kubevirt.sh     Needs the manager, the lab pool and the guest image for $VERSION (make guest-image).
set -uo pipefail
export BACKEND=KubeVirt
. "$(dirname "${BASH_SOURCE[0]}")/backend.sh"
cd "$(dirname "$0")"
RUNS="${RUNS:-1}"; POOL="${POOL:-lab-pool}"; NS=lab-e2e-kv; CP=cp-v; VERSION="${VERSION:-v1.35.5}"
MAX_DETECT_S="${MAX_DETECT_S:-120}"; MAX_RECOVER_S="${MAX_RECOVER_S:-300}"
PASS=0; FAIL=0; mkdir -p results; LOG="results/kubevirt-$(date +%Y%m%d-%H%M%S).txt"
say() { echo "$*" | tee -a "$LOG"; }
ok() { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
ctl() { kubectl --request-timeout=30s "$@"; }
cond() { ctl -n $NS get vcp "$1" -o jsonpath="{.status.conditions[?(@.type==\"$2\")].$3}" 2>/dev/null; }
wait_until() { # wait_until <seconds> <command...>: prints the seconds taken
  local limit="$1"; shift; local s; s=$(date +%s)
  while [ $(( $(date +%s) - s )) -lt "$limit" ]; do "$@" >/dev/null 2>&1 && { echo $(( $(date +%s) - s )); return 0; }; sleep 2; done
  echo "$limit+"; return 1
}
apply_vcp() { # apply_vcp <name> <virtualization block> [replicas]
  ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $1, namespace: $NS}
spec:
  version: $VERSION
  replicas: ${3:-1}
  virtualization: $2
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
}
avail() { [ "$(cond $1 Available status)" = "$2" ]; }
ready() { [ "$(cond $1 Ready status)" = "$2" ]; }
vm_status() { ctl -n $NS get vm "$1-cp-0" -o jsonpath='{.status.printableStatus}' 2>/dev/null; }

run_once() {
  say; say "===== run $1 of $RUNS"
  ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
  apply_vcp $CP "$(virt_block)"
  ctl -n $NS wait --for=condition=Ready vcp/$CP --timeout=420s >/dev/null 2>&1 && ok "baseline Ready" || { bad "baseline Ready"; return; }

  # ---- V1 silent failure
  ctl -n $NS patch cm $CP-guest-config --type merge -p '{"data":{"debug-stop":"kube-apiserver"}}' >/dev/null
  t=$(wait_until $MAX_DETECT_S avail $CP False) && ok "V1 apiserver stopped inside the VM: Available False in ${t}s (bound ${MAX_DETECT_S}s)" || bad "V1 Available goes False" "$t"
  st=$(vm_status $CP); [ "$st" = Running ] && ok "V1 the VM is still Running ($st): a silent failure, only the probe sees it" || bad "V1 VM still Running" "$st"
  reason=$(cond $CP Available reason); [ -n "$reason" ] && [ "$reason" != Pending ] && ok "V1 Available False has a specific reason: $reason" || bad "V1 specific reason" "$reason"
  [ "$(cond $CP Ready status)" != True ] && ok "V1 Ready is not True while the apiserver is down" || bad "V1 Ready not True"
  ctl -n $NS patch cm $CP-guest-config --type merge -p '{"data":{"debug-stop":null}}' >/dev/null
  t=$(wait_until $MAX_RECOVER_S avail $CP True) && ok "V1 apiserver started again: Available True in ${t}s" || bad "V1 recovery" "$t"

  # ---- V2 VM kill
  ctl -n $NS delete pod -l kubevirt.io=virt-launcher --wait=false >/dev/null 2>&1
  t=$(wait_until 120 avail $CP False) && ok "V2 launcher pod deleted: Available went False in ${t}s" || bad "V2 Available goes False after the VM is killed" "$t"
  t=$(wait_until $MAX_RECOVER_S avail $CP True) && ok "V2 the VM restarted by itself: Available True in ${t}s" || bad "V2 recovery after the VM kill" "$t"

  # ---- V3 CloudInit delivery
  apply_vcp cp-ci "$(virt_block | sed 's/kubeVirt: {/kubeVirt: {materialDelivery: CloudInit, /')"
  t=$(wait_until 420 avail cp-ci True) && ok "V3 a CloudInit-delivery tenant is Available in ${t}s" || bad "V3 CloudInit tenant Available" "$(cond cp-ci Available reason)"
  fs=$(ctl -n $NS get vm cp-ci-cp-0 -o jsonpath='{.spec.template.spec.domain.devices.filesystems}' 2>/dev/null)
  [ -z "$fs" ] && ok "V3 it uses no virtiofs (material attached as disks)" || bad "V3 no virtiofs in CloudInit mode" "$fs"

  ctl -n $NS delete vcp --all --wait=true --timeout=300s >/dev/null 2>&1
  ctl delete ns $NS --wait=true --timeout=300s >/dev/null 2>&1
}

say "L6 KubeVirt checks, $RUNS run(s), $(date -Is)"
for i in $(seq 1 "$RUNS"); do run_once "$i"; done
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"
[ "$FAIL" -eq 0 ]
