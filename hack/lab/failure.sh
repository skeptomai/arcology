#!/usr/bin/env bash
# L5 failure injection (milestone M7): break the datastore credentials, then the workload, then the
# endpoint path, one at a time. For each: the status must turn unhealthy within a bound with a specific
# reason, never show Ready=True while the broken part is down, recover when fixed, and Stalled must not
# appear (nothing here needs an operator beyond undoing the injection).
# Usage: RUNS=3 hack/lab/failure.sh        Needs the manager and the lab pool (see setup-pool.sh).
set -uo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/backend.sh"
cd "$(dirname "$0")"
POOL="${POOL:-lab-pool}"; NS=lab-e2e-f; CP=cp-f; MGR_NS="${ARCOLOGY_NAMESPACE:-arcology-system}"
PASS=0; FAIL=0; mkdir -p results; LOG="results/failure-$(date +%Y%m%d-%H%M%S).txt"
say() { echo "$*" | tee -a "$LOG"; }
ok() { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
ctl() { kubectl --request-timeout=30s "$@"; }
cstat() { ctl -n $NS get vcp $CP -o jsonpath="{.status.conditions[?(@.type==\"$1\")].status}" 2>/dev/null; }
creason() { ctl -n $NS get vcp $CP -o jsonpath="{.status.conditions[?(@.type==\"$1\")].reason}" 2>/dev/null; }
# wait_status <type> <wanted> <seconds>: poll every 2 s; prints seconds taken; also records Ready=True optimism.
OPTIMISTIC=0
wait_status() {
  local t="$1" want="$2" limit="$3" start; start=$(date +%s)
  while [ $(( $(date +%s) - start )) -lt "$limit" ]; do
    [ "$(cstat "$t")" = "$want" ] && { echo $(( $(date +%s) - start )); return 0; }
    sleep 2
  done
  echo "$limit+"; return 1
}
inject() { # inject <name> <broken condition> <bound seconds> <break cmd> <fix cmd> <recover bound>
  local name="$1" cond="$2" bound="$3" brk="$4" fix="$5" rec="$6" took
  say; say "== $name: break"
  eval "$brk"
  if took=$(wait_status "$cond" False "$bound"); then ok "$name: $cond went False in ${took}s (bound ${bound}s), reason $(creason "$cond")"; else bad "$name: $cond went False within ${bound}s"; fi
  [ "$(cstat Ready)" != True ] && ok "$name: Ready is not True while broken" || bad "$name: Ready is not True while broken"
  [ -z "$(cstat Stalled)" ] && ok "$name: Stalled is absent (no operator needed beyond undoing the injection)" || bad "$name: Stalled absent" "$(creason Stalled)"
  [ -n "${EXPECT_AVAILABLE_TRUE:-}" ] && { [ "$(cstat Available)" = True ] && ok "$name: Available stays True (the apiserver really is still serving)" || bad "$name: Available stays True" "$(creason Available)"; }
  say "     conditions now: $(ctl -n $NS get vcp $CP -o jsonpath='{range .status.conditions[*]}{.type}={.status}({.reason}) {end}')"
  say "== $name: fix"
  eval "$fix"
  if took=$(wait_status "$cond" True "$rec"); then ok "$name: $cond recovered in ${took}s (bound ${rec}s)"; else bad "$name: $cond recovered within ${rec}s"; fi
  if took=$(wait_status Ready True "$rec"); then ok "$name: Ready recovered in ${took}s"; else bad "$name: Ready recovered within ${rec}s"; fi
}

say "L5 failure injection (backend $BACKEND, ${RUNS:-1} run(s)), $(date -Is)"
RUNS="${RUNS:-1}"
run_once() {
say; say "===== run $1 of $RUNS"
ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $CP, namespace: $NS}
spec:
  version: v1.35.5
  replicas: 1
  virtualization: $(virt_block)
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
ctl -n $NS wait --for=condition=Ready vcp/$CP --timeout=300s >/dev/null 2>&1 && ok "baseline: Ready" || { bad "baseline: Ready"; return 1; }

# F1: the pool credentials the controller uses are broken (the tenant's own etcd access is untouched).
GOOD=$(ctl -n $MGR_NS get secret ${POOL}-credentials -o jsonpath='{.data.root\.key}')
EXPECT_AVAILABLE_TRUE=1 inject "F1 datastore credentials" DataStoreBound 120 \
  "ctl -n $MGR_NS patch secret ${POOL}-credentials -p '{\"data\":{\"root.key\":\"$(echo junk | base64)\"}}' >/dev/null" \
  "ctl -n $MGR_NS patch secret ${POOL}-credentials -p '{\"data\":{\"root.key\":\"$GOOD\"}}' >/dev/null" 180

# F2: the workload is lost (the pod is deleted).
inject "F2 workload" WorkloadAvailable 90 \
  "ctl -n $NS delete pod -l arcology.skeptomai.com/control-plane=$CP --wait=false >/dev/null" \
  ":" 150
# F3: the endpoint path is cut (a default-deny ingress policy), which the controller cannot repair.
inject "F3 endpoint path" Available 120 \
  "ctl apply -n $NS -f - >/dev/null <<YAML
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: lab-deny-all, namespace: $NS}
spec: {podSelector: {}, policyTypes: [Ingress]}
YAML" \
  "ctl -n $NS delete networkpolicy lab-deny-all >/dev/null" 240

ctl delete vcp -n $NS $CP --wait=true --timeout=180s >/dev/null 2>&1; ctl delete ns $NS --wait=true --timeout=300s >/dev/null 2>&1
}
for i in $(seq 1 "$RUNS"); do run_once "$i"; [ "$i" -lt "$RUNS" ] && sleep 20; done
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"
[ "$FAIL" = 0 ]
