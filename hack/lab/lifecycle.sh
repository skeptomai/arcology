#!/usr/bin/env bash
# L5 lifecycle suite (milestone M8), Plain backend. A continuous probe loop (every 100 ms, from a pod in the
# cluster) runs against the tenant API through each operation and records failed requests and the longest outage.
#   A5   scale 1 -> 3 -> 2
#   A6   patch upgrade, minor upgrade, then a bad image (rollout pauses, old version keeps serving, Stalled, recovery)
#   A7   live certificate rotation (validity at its minimum, rotation due within minutes)
#   A12  deletion: Retain keeps the tenant's data in the pool, Delete removes it; no orphans
# Usage: RUNS=3 hack/lab/lifecycle.sh. Needs the manager and the lab pool. Tenant calls run in-cluster (pelagos#617).
set -uo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/backend.sh"
cd "$(dirname "$0")"
RUNS="${RUNS:-1}"; POOL="${POOL:-lab-pool}"; POOL_NS="${POOL}-etcd"; NS=lab-e2e-l; CP=cp-l
V0="${V0:-v1.34.1}"; VPATCH="${VPATCH:-v1.34.3}"; VMINOR="${VMINOR:-v1.35.5}"
# Bounds (seconds of consecutive failed requests and number of failed requests) set from the measurements in docs/outcomes/M8.md.
ROTATE_AFTER="${ROTATE_AFTER:-120}"   # seconds after issue at which certificates rotate (A7); backend.sh raises it for backends whose roll is slow
MAX_OUTAGE_S="${MAX_OUTAGE_S:-3}"; MAX_FAILED="${MAX_FAILED:-10}"
PASS=0; FAIL=0; mkdir -p results; LOG="results/lifecycle-$(date +%Y%m%d-%H%M%S).txt"
say() { echo "$*" | tee -a "$LOG"; }
ok() { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
ctl() { kubectl --request-timeout=30s "$@"; }
c() { ctl -n $NS get vcp $CP -o jsonpath="{.status.conditions[?(@.type==\"$1\")].status}" 2>/dev/null; }
creason() { ctl -n $NS get vcp $CP -o jsonpath="{.status.conditions[?(@.type==\"$1\")].reason}" 2>/dev/null; }
versions() { ctl -n $NS get vcp $CP -o jsonpath='{range .status.versions[*]}{.version}{"\n"}{end}' 2>/dev/null | paste -sd, | sed 's/.*/["&"]/; s/,/","/g'; }
wait_for() { # wait_for <seconds> <description> <command...>
  local limit="$1" desc="$2"; shift 2; local s; s=$(date +%s)
  while [ $(( $(date +%s) - s )) -lt "$limit" ]; do "$@" >/dev/null 2>&1 && { echo $(( $(date +%s) - s )); return 0; }; sleep 2; done
  echo "$limit+"; return 1
}
ready_replicas_of() { [ "$(ctl -n $NS get vcp $1 -o jsonpath='{.status.readyReplicas}')" = "$2" ] && [ "$(ctl -n $NS get vcp $1 -o jsonpath='{.status.upToDateReplicas}')" = "$2" ]; }
ready_true_of() { [ "$(ctl -n $NS get vcp $1 -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = True ]; }
ready_true() { [ "$(c Ready)" = True ]; }
ready_replicas() { [ "$(ctl -n $NS get vcp $CP -o jsonpath='{.status.readyReplicas}')" = "$1" ] && [ "$(ctl -n $NS get vcp $CP -o jsonpath='{.status.upToDateReplicas}')" = "$1" ] && ready_true; }
rolled() { [ "$(versions)" = "[\"$1\"]" ] && ready_replicas 2; }
stalled_is() { [ "$(creason Stalled)" = "$1" ]; }
apply_vcp() { # apply_vcp <version> <replicas> <policy> [pki-block]  (control plane $CPX, default $CP)
  local cp="${CPX:-$CP}"
  ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $cp, namespace: $NS}
spec:
  version: $1
  replicas: $2
  virtualization: $(virt_block)
  dataStoreRef: {name: $POOL, deletePolicy: ${3:-Delete}}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
${4:-}
YAML
}
prober_pod() { # prober_pod [control-plane]: a pod with that control plane's admin credentials
  local cp="${1:-$CP}" pod="lab-prober${1:+-$1}"
  ctl -n $NS create configmap lab-scripts --from-file=prober.py --from-file=tenant_client.py --dry-run=client -o yaml | ctl apply -f - >/dev/null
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
    - {name: s, configMap: {name: lab-scripts}}
YAML
  ctl -n $NS wait --for=condition=Ready pod/$pod --timeout=180s >/dev/null
}
PROBE_POD=""; PROBE_END=0
start_probe() { # start_probe <seconds> [control-plane]: the prober runs detached in its pod and writes a result file,
  # so a dropped long-lived kubectl exec stream cannot lose the measurement; the result is read with a short exec.
  local cp="${2:-$CP}"; PROBE_POD="lab-prober${2:+-$2}"; PROBE_END=$(( $(date +%s) + $1 + 5 ))
  ctl -n $NS exec $PROBE_POD -- sh -c "rm -f /tmp/probe.json; nohup python /s/prober.py $cp-apiserver.$NS.svc $1 > /tmp/probe.json 2>&1 &" >/dev/null
}
stop_probe() { # stop_probe <label>: wait for the prober to finish, read its result, judge it against the bounds
  local now j=""; now=$(date +%s); [ "$PROBE_END" -gt "$now" ] && sleep $(( PROBE_END - now ))
  for _ in $(seq 1 24); do j=$(ctl -n $NS exec $PROBE_POD -- cat /tmp/probe.json 2>/dev/null | tail -1); echo "$j" | python3 -c 'import json,sys; json.load(sys.stdin)' 2>/dev/null && break; j=""; sleep 5; done
  say "     probe [$1]: $j"
  local f o; f=$(echo "$j" | python3 -c 'import json,sys; print(json.load(sys.stdin)["failed"])' 2>/dev/null); o=$(echo "$j" | python3 -c 'import json,sys; print(json.load(sys.stdin)["longest_failure_s"])' 2>/dev/null)
  [ -n "$f" ] && python3 -c "import sys; sys.exit(0 if $f <= $MAX_FAILED and $o <= $MAX_OUTAGE_S else 1)" && ok "$1: $f failed requests, longest outage ${o}s (bounds $MAX_FAILED, ${MAX_OUTAGE_S}s)" || bad "$1: within bounds" "$j"
}
etcd() { ctl -n $POOL_NS exec etcd-0 -- etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key "$@"; }

run_once() {
  say; say "===== run $1 of $RUNS"
  ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
  apply_vcp $V0 1
  ctl -n $NS wait --for=condition=Ready vcp/$CP --timeout=400s >/dev/null 2>&1 && ok "baseline Ready at $V0" || { bad "baseline Ready"; return; }
  prober_pod

  # ---- A5 scale
  start_probe 240
  apply_vcp $V0 3; t=$(wait_for 240 scale-up ready_replicas 3) && ok "A5 scaled to 3 in ${t}s" || bad "A5 scaled to 3"
  apply_vcp $V0 2; t=$(wait_for 240 scale-down ready_replicas 2) && ok "A5 scaled to 2 in ${t}s" || bad "A5 scaled to 2"
  sleep 20; stop_probe "A5 scale 1->3->2"

  # ---- A6 patch and minor upgrade
  start_probe 360
  apply_vcp $VPATCH 2; t=$(wait_for 300 patch rolled $VPATCH) && ok "A6 patch upgrade $V0 -> $VPATCH in ${t}s" || bad "A6 patch upgrade" "$(versions)"
  apply_vcp $VMINOR 2; t=$(wait_for 300 minor rolled $VMINOR) && ok "A6 minor upgrade $VPATCH -> $VMINOR in ${t}s" || bad "A6 minor upgrade" "$(versions)"
  sleep 10; stop_probe "A6 patch and minor upgrade"

  # ---- A6 skew refusal
  apply_vcp v1.37.0 2; sleep 8
  [ "$(creason Stalled)" = UpgradeSkipsVersions ] && ok "A6 a two-minor jump is refused (Stalled UpgradeSkipsVersions)" || bad "A6 skip refused" "$(creason Stalled)"
  apply_vcp $VMINOR 2; wait_for 60 clear stalled_is "" >/dev/null; [ -z "$(creason Stalled)" ] && ok "A6 Stalled clears when the spec is put back" || bad "A6 Stalled clears"

  # ---- A6 bad image
  start_probe 330
  apply_vcp v1.35.99 2
  t=$(wait_for 300 stalled stalled_is UpgradeStalled) && ok "A6 bad image: rollout reported stalled in ${t}s (UpgradeStalled)" || bad "A6 bad image stalls" "$(creason Stalled)"
  [ "$(c Available)" = True ] && ok "A6 bad image: the old version keeps serving (Available True)" || bad "A6 old version keeps serving"
  [ "$(versions)" = "[\"$VMINOR\"]" ] && ok "A6 bad image: running version is still $VMINOR" || bad "A6 running version" "$(versions)"
  apply_vcp $VMINOR 2; t=$(wait_for 240 recovered ready_true) && [ -z "$(creason Stalled)" ] && ok "A6 bad image: recovered when fixed in ${t}s" || bad "A6 bad image recovery"
  sleep 5; stop_probe "A6 bad image"

  # ---- A7 rotation, on a control plane whose certificates are short-lived from the start (validity at its minimum of
  # 3600 s, rotation due 120 s after issue), so rotation happens within minutes. (Changing the validity does not reissue
  # certificates that are already valid; rotation is about certificates that are issued with a short life.)
  CPX=cp-r apply_vcp $VMINOR 2 Delete "  pki: {certificateValiditySeconds: 3600, rotateBeforeSeconds: $((3600 - ROTATE_AFTER))}"
  ctl -n $NS wait --for=condition=Ready vcp/cp-r --timeout=400s >/dev/null 2>&1 && ok "A7 short-lived control plane Ready" || bad "A7 short-lived control plane Ready"
  prober_pod cp-r
  s0=$(ctl -n $NS get secret cp-r-admin -o jsonpath='{.data.tls\.crt}' | base64 -d | openssl x509 -noout -serial)
  start_probe $((ROTATE_AFTER + 210)) cp-r
  rotated() { [ "$(ctl -n $NS get secret cp-r-admin -o jsonpath='{.data.tls\.crt}' | base64 -d | openssl x509 -noout -serial)" != "$s0" ]; }
  t=$(wait_for $((ROTATE_AFTER + 180)) rotation rotated) && ok "A7 certificates rotated in ${t}s" || bad "A7 certificates rotated"
  wait_for $((ROTATE_AFTER < 300 ? 200 : 420)) settle ready_replicas_of cp-r 2 >/dev/null
  kc_cert=$(ctl -n $NS get secret cp-r-kubeconfig -o jsonpath='{.data.value}' | base64 -d | grep client-certificate-data | awk '{print $2}' | base64 -d | openssl x509 -noout -serial)
  adm_cert=$(ctl -n $NS get secret cp-r-admin -o jsonpath='{.data.tls\.crt}' | base64 -d | openssl x509 -noout -serial)
  [ "$kc_cert" = "$adm_cert" ] && ok "A7 the kubeconfig in the Secret carries the new certificate" || bad "A7 kubeconfig refreshed"
  # With rotation due every two minutes the control plane is often mid-roll, so wait for a moment when it is Ready.
  wait_for 240 ready-between-rotations ready_true_of cp-r >/dev/null && ok "A7 Ready again after rotation" || bad "A7 Ready again after rotation"
  stop_probe "A7 rotation"
  ctl delete vcp -n $NS cp-r --wait=true --timeout=180s >/dev/null 2>&1

  # ---- A12 deletion
  ctl -n $NS exec lab-prober -- python /s/tenant_client.py "$CP-apiserver.$NS.svc" mkns keepme >/dev/null
  ctl -n $NS exec lab-prober -- python /s/tenant_client.py "$CP-apiserver.$NS.svc" mkcm keepme data k v >/dev/null
  apply_vcp $VMINOR 2 Retain
  ctl delete vcp -n $NS $CP --wait=true --timeout=180s >/dev/null 2>&1
  keys=$(etcd get /tenants/$NS/$CP/ --prefix --keys-only 2>/dev/null | grep -c .)
  [ "$keys" -gt 0 ] && ok "A12 Retain keeps the tenant's data in the pool ($keys keys)" || bad "A12 Retain keeps data"
  [ "$(etcd user list 2>/dev/null | grep -c "tenant-$NS-$CP")" = 0 ] && ok "A12 Retain still revokes the tenant's credentials" || bad "A12 credentials revoked"
  left=$(ctl -n $NS get deploy,svc,pdb,secret,vm,cm -o name 2>/dev/null | grep -v -e "^configmap/kube-root-ca.crt" -e "^configmap/lab-scripts" | wc -l); [ "$left" = 0 ] && ok "A12 no orphans in the namespace" || { bad "A12 no orphans" "$left"; ctl -n $NS get deploy,svc,pdb,secret,vm,cm -o name 2>/dev/null | grep -v -e "^configmap/kube-root-ca.crt" -e "^configmap/lab-scripts" | sed "s/^/       left: /" | tee -a "$LOG"; }
  etcd del /tenants/$NS/$CP/ --prefix >/dev/null 2>&1
  ctl delete ns $NS --wait=true >/dev/null 2>&1
  # Delete policy is covered in e2e.sh S4 (no keys, no users left).
}

say "L5 lifecycle suite (Plain), $RUNS run(s), $(date -Is); bounds: <= $MAX_FAILED failed requests and <= ${MAX_OUTAGE_S}s outage per operation"
for n in $(seq 1 "$RUNS"); do run_once "$n"; done
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"
[ "$FAIL" = 0 ]
