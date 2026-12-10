#!/usr/bin/env bash
# L7 node drain drill, A9 (milestone M13): a REAL `kubectl drain` of a lab node under two-replica tenants of both backends (Plain and KubeVirt), with a continuous
# probe on each tenant. Both replicas of each tenant start on the target node (it is the only node carrying the label arcology-drill=yes); a second node
# gets the label before the drain so the evicted replicas have somewhere to go. The drain evicts everything else on the target node too, so use a node the
# owner has released for this (lab-node7 by default). The label is removed and the node uncordoned at the end.
# Usage: DRAIN_NODE=lab-node7 SPARE_NODE=lab-node8 hack/lab/drain.sh
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
NODE="${DRAIN_NODE:-lab-node7}"; SPARE="${SPARE_NODE:-lab-node8}"; NS=arcology-drill-drain; POOL=lab-pool; VERSION="${VERSION:-v1.35.5}"; DRAIN_TIMEOUT="${DRAIN_TIMEOUT:-420}"
MAX_OUTAGE_S="${MAX_OUTAGE_S:-3}"; MAX_FAILED="${MAX_FAILED:-20}"
LOG="results/drain-$(date +%Y%m%d-%H%M%S).txt"; PASS=0; FAIL=0
say() { echo "$*" | tee -a "$LOG"; }
ok() { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
ctl() { kubectl --request-timeout=60s "$@"; }
wait_for() { local limit="$1"; shift; local s; s=$(date +%s); while [ $(( $(date +%s) - s )) -lt "$limit" ]; do "$@" >/dev/null 2>&1 && { echo $(( $(date +%s) - s )); return 0; }; sleep 2; done; echo "$limit+"; return 1; }
two_ready() { [ "$(ctl -n $NS get vcp $1 -o jsonpath='{.status.readyReplicas}')" = 2 ]; }
tenant_pod_nodes() { # tenant_pod_nodes <name>: nodes of its pods (Plain pods and KubeVirt launcher pods)
  ctl -n $NS get pods -o jsonpath='{range .items[*]}{.metadata.name} {.spec.nodeName}{"\n"}{end}' | grep -E "^($1-controlplane-|virt-launcher-$1-)" | awk '{print $2}' | sort | uniq -c | tr '\n' ' '; }
cleanup() { ctl -n $NS delete vcp --all --wait=true --timeout=300s >/dev/null 2>&1; ctl delete ns $NS --wait=true --timeout=300s >/dev/null 2>&1
  ctl uncordon "$NODE" >/dev/null 2>&1; ctl label node "$NODE" "$SPARE" arcology-drill- >/dev/null 2>&1; }
prober_pod() {
  local cp="$1" pod="drain-prober-$1"
  ctl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: $pod, namespace: $NS}
spec:
  nodeSelector: {kubernetes.io/hostname: ${PROBER_NODE:-lab-node5}}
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
    - {name: s, configMap: {name: drain-scripts}}
YAML
  ctl -n $NS wait --for=condition=Ready pod/$pod --timeout=180s >/dev/null
}

say "L7 node drain drill A9, node $NODE (spare $SPARE), $(date -Is)"
[ "$(ctl get nodes --no-headers | awk '$2!="Ready"' | wc -l)" = 0 ] || say "note: a node is not Ready before the drill: $(ctl get nodes --no-headers | awk '$2!="Ready"{print $1}' | tr '\n' ' ')"
ctl label node "$NODE" arcology-drill=yes --overwrite >/dev/null
ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
ctl -n $NS create configmap drain-scripts --from-file=prober.py --dry-run=client -o yaml | ctl apply -f - >/dev/null
mk() { ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $1, namespace: $NS}
spec:
  version: $VERSION
  replicas: 2
  virtualization: $2
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
}
mk dd-plain "{backend: Plain, plain: {nodeSelector: {arcology-drill: \"yes\"}}}"
mk dd-kubevirt "{backend: KubeVirt, kubeVirt: {image: 192.0.2.2:5004/arcology/guest, nodeSelector: {arcology-drill: \"yes\"}}}"
for t in dd-plain dd-kubevirt; do
  x=$(wait_for 600 two_ready $t) && ok "$t: two replicas Ready in ${x}s on $(tenant_pod_nodes $t)" || { bad "$t two replicas Ready" "$x $(tenant_pod_nodes $t)"; cleanup; exit 1; }
done
for t in dd-plain dd-kubevirt; do prober_pod $t || { bad "prober for $t"; cleanup; exit 1; }
  ctl -n $NS exec drain-prober-$t -- sh -c "rm -f /tmp/probe.json; nohup python /s/prober.py $t-apiserver.$NS.svc $((DRAIN_TIMEOUT + 240)) > /tmp/probe.json 2>&1 &" >/dev/null; done
ctl label node "$SPARE" arcology-drill=yes --overwrite >/dev/null
sleep 20

say "     draining $NODE ($(date +%T))"
S=$(date +%s)
ctl drain "$NODE" --ignore-daemonsets --delete-emptydir-data --timeout=${DRAIN_TIMEOUT}s > /tmp/drain.out 2>&1; rc=$?
d=$(( $(date +%s) - S ))
tail -4 /tmp/drain.out | sed 's/^/     /' | tee -a "$LOG"
[ $rc = 0 ] && ok "drain of $NODE finished in ${d}s" || bad "drain of $NODE finished" "rc=$rc after ${d}s"
for t in dd-plain dd-kubevirt; do
  x=$(wait_for 600 two_ready $t) && ok "$t: two replicas Ready again ${x}s after the drain on $(tenant_pod_nodes $t)" || bad "$t two replicas Ready after the drain" "$x $(tenant_pod_nodes $t)"
  case "$(tenant_pod_nodes $t)" in *"$NODE"*) bad "$t has a replica left on $NODE";; *) ok "$t has no replica on $NODE";; esac
done
sleep 30
for t in dd-plain dd-kubevirt; do
  j=""; for _ in $(seq 1 60); do j=$(ctl -n $NS exec drain-prober-$t -- cat /tmp/probe.json 2>/dev/null | tail -1); echo "$j" | python3 -c 'import json,sys; json.load(sys.stdin)' 2>/dev/null && break; j=""; sleep 5; done
  say "     probe [$t]: $j"
  f=$(echo "$j" | python3 -c 'import json,sys; print(json.load(sys.stdin)["failed"])' 2>/dev/null); o=$(echo "$j" | python3 -c 'import json,sys; print(json.load(sys.stdin)["longest_failure_s"])' 2>/dev/null)
  [ -n "$f" ] && python3 -c "import sys; sys.exit(0 if $f <= $MAX_FAILED and $o <= $MAX_OUTAGE_S else 1)" && ok "$t during the drain: $f failed requests, longest outage ${o}s (bounds $MAX_FAILED, ${MAX_OUTAGE_S}s)" || bad "$t during the drain within bounds" "$j"
done
cleanup
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"; [ "$FAIL" -eq 0 ]
