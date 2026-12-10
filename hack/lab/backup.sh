#!/usr/bin/env bash
# L7 backup drill, A11, tenant part (milestone M13). Two Plain tenants on the lab pool in namespace arcology-drill-bk:
#   B1  back up tenant A (annotation backup-now); the backup file appears in the backup store on lab-host
#   B2  delete a namespace INSIDE tenant A (and wait until it is gone)
#   B3  restore tenant A from the backup (annotation restore-from): the workload stops, the data is replaced, the workload starts again
#   B4  the deleted namespace is back with its ConfigMap, and tenant B kept its own data and served every request throughout (probe, zero failures)
# Usage: hack/lab/backup.sh     Needs the manager deployed with the backup store (make deploy-lab).
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
NS=arcology-drill-bk; POOL=lab-pool; VERSION="${VERSION:-v1.35.5}"; if [ -z "${STORE_URL:-}" ]; then getent hosts lab-host.example.ts.net >/dev/null 2>&1 && STORE_URL=http://lab-host.example.ts.net:8480 || STORE_URL=http://192.0.2.2:8480; fi   # tailnet names do not resolve from the lab runner (hack/lab/backend.sh)
LOG="results/backup-$(date +%Y%m%d-%H%M%S).txt"; PASS=0; FAIL=0
say() { echo "$*" | tee -a "$LOG"; }
ok() { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
ctl() { kubectl --request-timeout=30s "$@"; }
wait_for() { local limit="$1"; shift; local s; s=$(date +%s); while [ $(( $(date +%s) - s )) -lt "$limit" ]; do "$@" >/dev/null 2>&1 && { echo $(( $(date +%s) - s )); return 0; }; sleep 2; done; echo "$limit+"; return 1; }
tc() { ctl -n $NS exec lab-prober-$1 -- python /s/tenant_client.py "$1-apiserver.$NS.svc" "${@:2}"; }
vready() { [ "$(ctl -n $NS get vcp $1 -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = True ]; }
prober_pod() {
  local cp="$1" pod="lab-prober-$1"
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
cleanup() { ctl -n $NS delete vcp --all --wait=true --timeout=300s >/dev/null 2>&1; ctl delete ns $NS --wait=true --timeout=300s >/dev/null 2>&1; }

say "L7 backup drill A11 (tenant), $(date -Is)"
ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
ctl -n $NS create configmap lab-scripts --from-file=prober.py --from-file=tenant_client.py --dry-run=client -o yaml | ctl apply -f - >/dev/null
for t in bk-a bk-b; do ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $t, namespace: $NS}
spec:
  version: $VERSION
  replicas: 1
  virtualization: {backend: Plain, plain: {nodeSelector: {node-class: performance}}}
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
done
for t in bk-a bk-b; do wait_for 300 vready $t >/dev/null && ok "$t Ready" || { bad "$t Ready"; cleanup; exit 1; }; done
for t in bk-a bk-b; do prober_pod $t || { bad "prober for $t"; cleanup; exit 1; }; done
tc bk-a mkns keepme >/dev/null; tc bk-a mkcm keepme data k "precious-A" >/dev/null
tc bk-b mkns other >/dev/null;  tc bk-b mkcm other data k "precious-B" >/dev/null
ctl -n $NS exec lab-prober-bk-b -- sh -c "rm -f /tmp/probe.json; nohup python /s/prober.py bk-b-apiserver.$NS.svc 110 > /tmp/probe.json 2>&1 &" >/dev/null
sleep 10

# B1 backup
ctl -n $NS annotate vcp bk-a arcology.skeptomai.com/backup-now="$(date +%s)" --overwrite >/dev/null
bk() { ctl -n $NS get vcp bk-a -o jsonpath='{.status.backup.lastBackupID}'; }
taken() { [ -n "$(bk)" ]; }
t=$(wait_for 120 taken) && ok "B1 backup taken in ${t}s: $(bk)" || { bad "B1 backup taken" "$(ctl -n $NS get vcp bk-a -o jsonpath='{.status.backup.message}')"; cleanup; exit 1; }
ID=$(bk)
STORE_TOKEN=$(ctl -n arcology-system get secret arcology-backup-store -o jsonpath='{.data.token}' | base64 -d)
bytes=$(curl -fsS --max-time 30 -H @<(printf 'Authorization: Bearer %s\n' "$STORE_TOKEN") "$STORE_URL/backups/$ID" 2>/dev/null | wc -c)
[ "$bytes" -gt 0 ] && ok "B1 the backup is in the store on lab-host ($bytes bytes, read through $STORE_URL)" || bad "B1 backup file on lab-host"

# B2 delete a namespace inside the tenant
tc bk-a delns keepme >/dev/null
gone() { ! tc bk-a getns keepme; }
t=$(wait_for 120 gone) && ok "B2 namespace keepme deleted inside tenant A (${t}s)" || bad "B2 namespace deleted" "$t"

# B3 restore
S=$(date +%s)
ctl -n $NS annotate vcp bk-a arcology.skeptomai.com/restore-from="$ID" --overwrite >/dev/null
phase() { ctl -n $NS get vcp bk-a -o jsonpath='{.status.restore.phase}'; }
restored() { [ "$(phase)" = Completed ]; }
t=$(wait_for 300 restored) && ok "B3 restore Completed in ${t}s" || { bad "B3 restore Completed" "phase=$(phase) $(ctl -n $NS get vcp bk-a -o jsonpath='{.status.restore.message}')"; }
t=$(wait_for 300 vready bk-a) && ok "B3 tenant A Ready again $(( $(date +%s) - S ))s after the request" || bad "B3 tenant A Ready again"

# B4 verify
sleep 5
tc bk-a getns keepme >/dev/null && ok "B4 namespace keepme is back in tenant A" || bad "B4 namespace keepme is back"
[ "$(tc bk-a getcm keepme data 2>/dev/null)" = '{"k": "precious-A"}' ] && ok "B4 its ConfigMap has the original content" || bad "B4 ConfigMap content" "$(tc bk-a getcm keepme data 2>&1)"
[ "$(tc bk-b getcm other data 2>/dev/null)" = '{"k": "precious-B"}' ] && ok "B4 tenant B still has its own data" || bad "B4 tenant B's data" "$(tc bk-b getcm other data 2>&1)"
sleep 20
j=""; for _ in $(seq 1 36); do j=$(ctl -n $NS exec lab-prober-bk-b -- cat /tmp/probe.json 2>/dev/null | tail -1); echo "$j" | python3 -c 'import json,sys; json.load(sys.stdin)' 2>/dev/null && break; j=""; sleep 5; done
say "     probe [tenant B during the drill]: $j"
f=$(echo "$j" | python3 -c 'import json,sys; print(json.load(sys.stdin)["failed"])' 2>/dev/null)
[ "$f" = 0 ] && ok "B4 tenant B served every request while A was backed up, damaged and restored (0 failed)" || bad "B4 tenant B unaffected" "$j"
cleanup
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"; [ "$FAIL" -eq 0 ]
