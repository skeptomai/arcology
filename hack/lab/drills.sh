#!/usr/bin/env bash
# L7 failure drills (milestone M13). Usage: hack/lab/drills.sh [pool] [disruption]   (default: both). Own namespaces only.
#   pool        A10: kill one etcd pool member, then the pool's leader, under a continuous probe on every long-lived tenant (arcology-coldstart,
#               `hack/lab/coldstart.sh setup`). Tenant failures stay in bounds, the pool returns to three healthy members, and the time to
#               recover is recorded (runbooks/pool-failure.md).
#   disruption  A9: on a Plain and a KubeVirt tenant with two replicas (namespace arcology-drill): evict one replica through the Eviction API
#               (what a node drain does, so the PodDisruptionBudget applies), then kill one (force delete the pod, or the VM's launcher pod) under a
#               probe. Bounds as in the lifecycle suite. NOT a real node drain: that would disturb the other workloads on the lab nodes
#               (needs the owner's yes); the eviction path and the kill path are what a drain and a node loss reduce to.
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
POOL=lab-pool; POOL_NS=lab-pool-etcd; CS=arcology-coldstart; DR=arcology-drill; VERSION="${VERSION:-v1.35.5}"
MAX_OUTAGE_S="${MAX_OUTAGE_S:-3}"; MAX_FAILED="${MAX_FAILED:-20}"
PASS=0; FAIL=0; LOG="results/drills-$(date +%Y%m%d-%H%M%S).txt"
say() { echo "$*" | tee -a "$LOG"; }
ok() { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
ctl() { kubectl --request-timeout=30s "$@"; }
now() { date +%s; }
wait_for() { local limit="$1"; shift; local s; s=$(now); while [ $(( $(now) - s )) -lt "$limit" ]; do "$@" >/dev/null 2>&1 && { echo $(( $(now) - s )); return 0; }; sleep 2; done; echo "$limit+"; return 1; }

prober_pod() { # prober_pod <ns> <control-plane>
  local ns="$1" cp="$2" pod="drill-prober-$2"
  ctl -n "$ns" create configmap drill-scripts --from-file=prober.py --dry-run=client -o yaml | ctl apply -f - >/dev/null
  ctl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: $pod, namespace: $ns}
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
    - {name: s, configMap: {name: drill-scripts}}
YAML
  ctl -n "$ns" wait --for=condition=Ready pod/$pod --timeout=180s >/dev/null
}
start_probe() { ctl -n "$1" exec drill-prober-$2 -- sh -c "rm -f /tmp/probe.json; nohup python /s/prober.py $2-apiserver.$1.svc $3 > /tmp/probe.json 2>&1 &" >/dev/null; }
judge_probe() { # judge_probe <ns> <cp> <label> <bound multiplier>
  local j="" f o
  for _ in $(seq 1 70); do j=$(ctl -n "$1" exec drill-prober-$2 -- cat /tmp/probe.json 2>/dev/null | tail -1); echo "$j" | python3 -c 'import json,sys; json.load(sys.stdin)' 2>/dev/null && break; j=""; sleep 5; done
  say "     probe [$3 / $2]: $j"
  f=$(echo "$j" | python3 -c 'import json,sys; print(json.load(sys.stdin)["failed"])' 2>/dev/null); o=$(echo "$j" | python3 -c 'import json,sys; print(json.load(sys.stdin)["longest_failure_s"])' 2>/dev/null)
  [ -n "$f" ] && python3 -c "import sys; sys.exit(0 if $f <= $MAX_FAILED and $o <= $MAX_OUTAGE_S else 1)" && ok "$3 / $2: $f failed requests, longest outage ${o}s (bounds $MAX_FAILED, ${MAX_OUTAGE_S}s)" || bad "$3 / $2: within bounds" "$j"
}
etcdctl_on() { ctl -n $POOL_NS exec "$1" -- etcdctl --endpoints=https://etcd-0.etcd-pool.$POOL_NS.svc:2379,https://etcd-1.etcd-pool.$POOL_NS.svc:2379,https://etcd-2.etcd-pool.$POOL_NS.svc:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key "${@:2}"; }
healthy_members() { local n=0 p; for p in etcd-0 etcd-1 etcd-2; do ctl -n $POOL_NS exec $p -- etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key endpoint health >/dev/null 2>&1 && n=$((n+1)); done; [ $n = 3 ]; }
pool_ready() { [ "$(ctl get virtualizedcontrolplanedatastore $POOL -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = True ]; }
leader_pod() { local p; for p in etcd-0 etcd-1 etcd-2; do
    out=$(ctl -n $POOL_NS exec $p -- etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key endpoint status -w json 2>/dev/null) || continue
    echo "$out" | python3 -c 'import json,sys; d=json.load(sys.stdin)[0]["Status"]; sys.exit(0 if d["leader"]==d["header"]["member_id"] else 1)' && { echo $p; return; }
  done; }

pool() {
  say; say "---- A10 pool failure (members of $POOL_NS, probe on every tenant in $CS)"
  local cps; cps=$(ctl -n $CS get vcp -o jsonpath='{.items[*].metadata.name}'); [ -n "$cps" ] || { bad "no tenants in $CS (coldstart.sh setup)"; return; }
  pool_ready && healthy_members || { bad "pool healthy before the drill"; return; }
  local cp; for cp in $cps; do prober_pod $CS "$cp" || { bad "prober for $cp"; return; }; start_probe $CS "$cp" 330; done
  sleep 20
  local lead follower; lead=$(leader_pod); follower=$(for p in etcd-0 etcd-1 etcd-2; do [ "$p" != "$lead" ] && { echo $p; break; }; done); say "     leader is ${lead:-unknown}"
  local s=$(now); ctl -n $POOL_NS delete pod "$follower" --grace-period=0 --force >/dev/null 2>&1
  t=$(wait_for 240 healthy_members) && ok "A10 follower $follower killed: pool back to three healthy members in ${t}s" || bad "A10 follower recovery" "$t"
  sleep 20; lead=$(leader_pod)
  [ -n "$lead" ] || { bad "A10 find the leader"; } 
  ctl -n $POOL_NS delete pod "$lead" --grace-period=0 --force >/dev/null 2>&1
  t=$(wait_for 240 healthy_members) && ok "A10 leader $lead killed: pool back to three healthy members in ${t}s" || bad "A10 leader recovery" "$t"
  t=$(wait_for 120 pool_ready) && ok "A10 pool condition Ready again in ${t}s" || bad "A10 pool Ready" "$t"
  sleep $(( 330 - ( $(now) - s ) > 0 ? 330 - ( $(now) - s ) + 10 : 5 ))
  for cp in $cps; do judge_probe $CS "$cp" "A10 pool member and leader kill"; done
  for cp in $cps; do ctl -n $CS delete pod drill-prober-$cp --wait=false >/dev/null 2>&1; done; ctl -n $CS delete cm drill-scripts >/dev/null 2>&1
}

apply_dr() { # apply_dr <name> <virtualization block>
  ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $1, namespace: $DR}
spec:
  version: $VERSION
  replicas: 2
  virtualization: $2
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
}
evict() { # evict <ns> <pod>: prints the API's answer (KubeVirt's webhook answers "denied ... triggered evacuation": it starts a migration instead)
  ctl create --raw "/api/v1/namespaces/$1/pods/$2/eviction" -f - 2>&1 <<YAML
{"apiVersion":"policy/v1","kind":"Eviction","metadata":{"name":"$2","namespace":"$1"}}
YAML
}
tenant_pods() { # tenant_pods <name> <backend>: one pod name per replica
  if [ "$2" = KubeVirt ]; then ctl -n $DR get pods -l kubevirt.io=virt-launcher -o jsonpath='{.items[*].metadata.name}' | tr ' ' '\n' | grep "^virt-launcher-$1-"
  else ctl -n $DR get pods -o jsonpath='{.items[*].metadata.name}' | tr ' ' '\n' | grep "^$1-controlplane-"; fi
}
two_ready() { [ "$(ctl -n $DR get vcp $1 -o jsonpath='{.status.readyReplicas}')" = 2 ]; }

disruption() {
  say; say "---- A9 eviction and kill, two replicas, Plain, KubeVirt and Kata (namespace $DR)"
  ctl create ns $DR --dry-run=client -o yaml | ctl apply -f - >/dev/null
  [[ " ${DRILL_BACKENDS:-Plain KubeVirt Kata} " == *" Plain "* ]] && apply_dr dr-plain "{backend: Plain, plain: {nodeSelector: {node-class: performance}}}"
  [[ " ${DRILL_BACKENDS:-Plain KubeVirt Kata} " == *" KubeVirt "* ]] && apply_dr dr-kubevirt "{backend: KubeVirt, kubeVirt: {image: 192.0.2.2:5004/arcology/guest, nodeSelector: {node-class: performance}}}"
  # Kata (M14): both replicas live on the one Kata node, so an eviction or kill reschedules onto the same node. Skip with NO_KATA=1.
  [ -n "${NO_KATA:-}" ] || [[ " ${DRILL_BACKENDS:-Plain KubeVirt Kata} " != *" Kata "* ]] || apply_dr dr-kata "{backend: Kata, kata: {runtimeClassName: arcology-kata, nodeSelector: {kubernetes.io/hostname: ${KATA_NODE:-lab-node9}}}}"
  local t b n
  for b in Plain:dr-plain KubeVirt:dr-kubevirt $([ -n "${NO_KATA:-}" ] || echo Kata:dr-kata); do
    case " ${DRILL_BACKENDS:-Plain KubeVirt Kata} " in *" ${b%:*} "*) ;; *) continue;; esac
    n=${b#*:}; b=${b%:*}
    t=$(wait_for 480 two_ready $n) && ok "A9 $b: two replicas Ready in ${t}s" || { bad "A9 $b: two replicas Ready" "$t"; continue; }
    prober_pod $DR $n || { bad "prober for $n"; continue; }
    start_probe $DR $n 240; sleep 15
    local pods; pods=($(tenant_pods $n $b)); say "     $b pods: ${pods[*]}"
    ev=$(evict $DR "${pods[0]}"); rc=$?
    if [ $rc = 0 ]; then ok "A9 $b: eviction of ${pods[0]} accepted (budget allowed one)"
    elif [ "$b" = KubeVirt ] && echo "$ev" | grep -q "triggered evacuation"; then ok "A9 $b: eviction was turned into an evacuation of the VM by KubeVirt's webhook (the pod is not killed)"
    else bad "A9 $b: eviction accepted" "$ev"; fi
    t=$(wait_for 360 two_ready $n) && ok "A9 $b: two replicas Ready again after the eviction in ${t}s" || bad "A9 $b: recovery after eviction" "$t"
    pods=($(tenant_pods $n $b)); ctl -n $DR delete pod "${pods[0]}" --grace-period=0 --force >/dev/null 2>&1
    sleep 5; t=$(wait_for 360 two_ready $n) && ok "A9 $b: two replicas Ready again after the kill in ${t}s" || bad "A9 $b: recovery after kill" "$t"
    sleep 60; judge_probe $DR $n "A9 $b eviction and kill"
  done
  ctl -n $DR delete vcp --all --wait=true --timeout=300s >/dev/null 2>&1; ctl delete ns $DR --wait=true --timeout=300s >/dev/null 2>&1
}

say "L7 drills, $(date -Is)"; [ $# -gt 0 ] || set -- pool disruption
for t in "$@"; do "$t"; done
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"; [ "$FAIL" -eq 0 ]
