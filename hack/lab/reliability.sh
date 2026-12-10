#!/usr/bin/env bash
# L7 reliability checks (milestone M13), run against the long-lived tenants of hack/lab/coldstart.sh (namespace arcology-coldstart).
#   leader   Kill the leading controller replica: the other must hold the lease within LEASE_BOUND seconds, and reconciliation must
#            resume (a new control plane becomes Ready).
#   static   A8 static stability: scale the controller to zero for HOLD seconds (default 600) under a continuous probe loop on every
#            tenant: zero failed requests. The controller is scaled back to its replica count afterwards.
# Usage: hack/lab/reliability.sh [leader] [static]   (default: both)    Needs `hack/lab/coldstart.sh setup` first. Not for CI before the owner agrees.
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
NS="${NS:-arcology-coldstart}"; SYS=arcology-system; DEP=arcology-controller-manager; POOL="${POOL:-lab-pool}"
LEASE_BOUND="${LEASE_BOUND:-45}"; HOLD="${HOLD:-600}"
LOG="results/reliability-$(date +%Y%m%d-%H%M%S).txt"; PASS=0; FAIL=0
say() { echo "$*" | tee -a "$LOG"; }
ok() { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
ctl() { kubectl --request-timeout=30s "$@"; }
holder() { ctl -n $SYS get lease f19ffbe2.skeptomai.com -o jsonpath='{.spec.holderIdentity}' 2>/dev/null | sed 's/_.*//'; }

leader() {
  say; say "---- leader failover"
  ctl -n $SYS rollout status deploy/$DEP --timeout=120s >/dev/null 2>&1 || { bad "controller not rolled out"; return; }
  local old; old=$(holder); say "     leader is $old"
  local s=$(date +%s); ctl -n $SYS delete pod "$old" --grace-period=0 --force >/dev/null 2>&1
  local new="" t
  while [ $(( $(date +%s) - s )) -lt 120 ]; do new=$(holder); [ -n "$new" ] && [ "$new" != "$old" ] && break; new=""; sleep 1; done
  t=$(( $(date +%s) - s ))
  [ -n "$new" ] && [ "$t" -le "$LEASE_BOUND" ] && ok "R1 the other replica ($new) took the lease in ${t}s (bound ${LEASE_BOUND}s)" || bad "R1 lease taken within ${LEASE_BOUND}s" "new='$new' after ${t}s"
  ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
  ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: rel-probe, namespace: $NS}
spec:
  version: v1.35.5
  replicas: 1
  virtualization: {backend: Plain, plain: {nodeSelector: {node-class: performance}}}
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
  ctl -n $NS wait --for=condition=Ready vcp/rel-probe --timeout=300s >/dev/null 2>&1 && ok "R1 reconciliation resumed under the new leader: a new control plane became Ready" || bad "R1 reconciliation resumed"
  ctl -n $NS delete vcp rel-probe --wait=true --timeout=180s >/dev/null 2>&1
  ctl -n $SYS wait --for=condition=Available deploy/$DEP --timeout=120s >/dev/null 2>&1
}

prober_pod() { # prober_pod <control-plane>
  local cp="$1" pod="rel-prober-$1"
  ctl -n $NS create configmap rel-scripts --from-file=prober.py --dry-run=client -o yaml | ctl apply -f - >/dev/null
  ctl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: $pod, namespace: $NS}
spec:
  containers:
    - name: c
      image: python:3.12-alpine
      command: [sleep, "7200"]
      volumeMounts: [{name: creds, mountPath: /creds}, {name: s, mountPath: /s}]
  volumes:
    - name: creds
      projected:
        sources:
          - secret: {name: $cp-admin, items: [{key: tls.crt, path: tls.crt}, {key: tls.key, path: tls.key}]}
          - secret: {name: $cp-ca, items: [{key: tls.crt, path: ca.crt}]}
    - {name: s, configMap: {name: rel-scripts}}
YAML
  ctl -n $NS wait --for=condition=Ready pod/$pod --timeout=180s >/dev/null
}

static() {
  say; say "---- A8 static stability: controller at zero for ${HOLD}s under a probe on every tenant"
  local cps; cps=$(ctl -n $NS get vcp -o jsonpath='{.items[*].metadata.name}'); [ -n "$cps" ] || { bad "no tenants (run coldstart.sh setup)"; return; }
  local reps; reps=$(ctl -n $SYS get deploy $DEP -o jsonpath='{.spec.replicas}'); reps="${reps:-2}"; [ "$reps" -ge 1 ] || reps=2
  local cp
  for cp in $cps; do prober_pod "$cp" || { bad "prober pod for $cp"; return; }; done
  local dur=$((HOLD + 90))
  for cp in $cps; do ctl -n $NS exec rel-prober-$cp -- sh -c "rm -f /tmp/probe.json; nohup python /s/prober.py $cp-apiserver.$NS.svc $dur > /tmp/probe.json 2>&1 &" >/dev/null; done
  sleep 30; ctl -n $SYS scale deploy/$DEP --replicas=0 >/dev/null; say "     controller scaled to zero at $(date -Is)"
  sleep "$HOLD"
  ctl -n $SYS scale deploy/$DEP --replicas="$reps" >/dev/null; say "     controller scaled back to $reps at $(date -Is)"
  sleep 70
  for cp in $cps; do
    local j="" f
    for _ in $(seq 1 24); do j=$(ctl -n $NS exec rel-prober-$cp -- cat /tmp/probe.json 2>/dev/null | tail -1); echo "$j" | python3 -c 'import json,sys; json.load(sys.stdin)' 2>/dev/null && break; j=""; sleep 5; done
    say "     probe [$cp]: $j"
    f=$(echo "$j" | python3 -c 'import json,sys; print(json.load(sys.stdin)["failed"])' 2>/dev/null)
    [ "$f" = 0 ] && ok "A8 $cp: zero failed requests while the controller was gone for ${HOLD}s" || bad "A8 $cp: zero failed requests" "$j"
  done
  ctl -n $SYS rollout status deploy/$DEP --timeout=180s >/dev/null 2>&1 && ok "A8 the controller came back" || bad "A8 the controller came back"
  for cp in $cps; do ctl -n $NS delete pod rel-prober-$cp --wait=false >/dev/null 2>&1; done; ctl -n $NS delete cm rel-scripts >/dev/null 2>&1
}

say "L7 reliability checks, $(date -Is)"
[ $# -gt 0 ] || set -- leader static
for t in "$@"; do "$t"; done
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"; [ "$FAIL" -eq 0 ]
