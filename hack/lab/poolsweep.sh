#!/usr/bin/env bash
# L7 pool sweep (milestone M14, plan task 3: "maximum control planes ... per pool"). On a SCRATCH etcd pool (never lab-pool), add idle Plain control planes
# STEP at a time, alternating between the nodes in NODES, until one misses the Available bound, the pool reports Full, the database passes 80% of its
# quota, the write probe degrades, or MAXN is reached. After each step it records the pool's size and members' memory/CPU, the etcd write-ahead-log
# fsync and backend-commit p99 over the step (scraped from each member), and the latency and errors of a short API load on the first tenant.
# Usage: [NODES="lab-node8 lab-node9" STEP=10 MAXN=140 BOUND=300 PROBE_RATE=20 PROBE_S=20 KEEP_POOL=1] hack/lab/poolsweep.sh
# Not for lab-node4-6: the pool's members can land there, next to the cluster's own etcd, so watch cluster health while it runs.
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
POOL="${POOL:-scratch-pool}"; [ "$POOL" = lab-pool ] && { echo "refusing to sweep lab-pool"; exit 2; }
POOLNS="${POOL}-etcd"; NS=arcology-poolsweep; VERSION="${VERSION:-v1.35.5}"
read -ra NODES <<< "${NODES:-lab-node8 lab-node9}"; STEP="${STEP:-10}"; MAXN="${MAXN:-140}"; BOUND="${BOUND:-300}"
PROBE_RATE="${PROBE_RATE:-20}"; PROBE_S="${PROBE_S:-20}"
TS=$(date +%Y%m%d-%H%M%S); LOG="results/poolsweep-$TS.txt"; CSV="results/poolsweep-$TS.csv"
say() { echo "$*" | tee -a "$LOG"; }
ctl() { kubectl --request-timeout=60s "$@"; }
T=$(mktemp -d)
CTL=(etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key)
dbsize() { ctl -n $POOLNS exec etcd-0 -- "${CTL[@]}" endpoint status -w json 2>/dev/null | python3 -c 'import json,sys; d=json.load(sys.stdin)[0]["Status"]; print(round(d["dbSize"]/2**20,1), round(d["dbSizeInUse"]/2**20,1))' 2>/dev/null || echo "NA NA"; }
scrape_members() { # scrape_members <tag>: /metrics of each member through a port-forward
  local i; for i in 0 1 2; do
    kubectl -n $POOLNS port-forward pod/etcd-$i 12381:2381 >/dev/null 2>&1 & local pf=$!; sleep 2
    curl -s --max-time 10 http://localhost:12381/metrics > "$T/$1-$i.txt"; kill $pf 2>/dev/null; wait $pf 2>/dev/null
  done; }
member_stats() { # memory (MiB) and CPU (m) of the three members, summed, from each hosting node's kubelet summary
  local n; for n in $(ctl -n $POOLNS get pods -o jsonpath='{.items[*].spec.nodeName}' | tr ' ' '\n' | sort -u); do
    ctl get --raw "/api/v1/nodes/$n/proxy/stats/summary" > "$T/s-$n.json" 2>/dev/null && python3 podstats.py "$T/s-$n.json" "$POOLNS"; done \
  | awk '{m+=$1; c+=$2} END{printf "%d %.0f", m, c}'; }
cleanup() { trap - EXIT INT TERM; say "== cleanup: deleting the sweep's control planes"
  ctl -n $NS delete pod ps-loadgen --wait=false >/dev/null 2>&1
  ctl -n $NS delete vcp --all --wait=false >/dev/null 2>&1
  s=$(date +%s); while [ "$(ctl -n $NS get vcp --no-headers 2>/dev/null | wc -l)" != 0 ] && [ $(( $(date +%s) - s )) -lt 1800 ]; do sleep 5; done
  say "deleted in $(( $(date +%s) - s ))s"; ctl delete ns $NS --wait=false >/dev/null 2>&1
  [ -n "${KEEP_POOL:-}" ] || { say "== removing the scratch pool"; ctl delete virtualizedcontrolplanedatastore "$POOL" --wait=false >/dev/null 2>&1; ctl delete ns "$POOLNS" --wait=false >/dev/null 2>&1; ctl -n arcology-system delete secret "${POOL}-credentials" >/dev/null 2>&1; }
  rm -rf "$T"; say "log: $LOG, table: $CSV"; }
trap cleanup EXIT INT TERM
say "L7 pool sweep on scratch pool $POOL, nodes ${NODES[*]}, step $STEP, max $MAXN, bound ${BOUND}s, $(date -Is)"
ctl get virtualizedcontrolplanedatastore "$POOL" >/dev/null 2>&1 || { say "== creating the scratch pool"; ./setup-pool.sh "$POOL" 2>&1 | tail -3 | tee -a "$LOG"; }
for i in $(seq 1 60); do [ "$(ctl get virtualizedcontrolplanedatastore "$POOL" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" = True ] && break; sleep 5; done
ctl patch virtualizedcontrolplanedatastore "$POOL" --type merge -p "{\"spec\":{\"maxTenants\":$((MAXN + 5))}}" >/dev/null
say "pool members on: $(ctl -n $POOLNS get pods -o jsonpath='{range .items[*]}{.spec.nodeName} {end}')"
ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
echo "n,db_mib,db_in_use_mib,members_mem_mib,members_cpu_m,wal_fsync_p99_ms,backend_commit_p99_ms,probe_rps,probe_errors,probe_p50_ms,probe_p99_ms,ready_max_s,pool_full,cluster_readyz_ms" > "$CSV"
db0=$(dbsize); say "pool db before: $db0 (MiB size, in use); members: $(member_stats) (MiB, m)"
scrape_members prev
n=0; stopped=""
while [ "$n" -lt "$MAXN" ] && [ -z "$stopped" ]; do
  from=$((n + 1)); to=$((n + STEP)); [ "$to" -gt "$MAXN" ] && to=$MAXN
  for i in $(seq "$from" "$to"); do node=${NODES[$(( (i - 1) % ${#NODES[@]} ))]}; cat <<YAML
---
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: ps-$i, namespace: $NS}
spec:
  version: $VERSION
  replicas: 1
  virtualization: {backend: Plain, plain: {nodeSelector: {kubernetes.io/hostname: $node}}}
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
  done | ctl apply -f - >/dev/null || { say "FAIL  could not create control planes $from..$to"; stopped=apply; break; }
  s=$(date +%s); ready=0
  while [ $(( $(date +%s) - s )) -lt "$BOUND" ]; do
    ready=$(ctl -n $NS get vcp --no-headers 2>/dev/null | awk '$2=="True"{n++} END{print n+0}'); [ "$ready" -ge "$to" ] && break; sleep 5; done
  rmax=$(( $(date +%s) - s ))
  if [ "$ready" -lt "$to" ]; then say "STOP  at N=$to: only $ready of $to Ready ${BOUND}s after creating $from..$to"; stopped=bound
  else n=$to; fi
  sleep 30
  # safety: the cluster's own API (k3s etcd on lab-node4-6) must stay responsive; stop if it does not
  a0=$(date +%s%N); ctl get --raw /readyz >/dev/null 2>&1; arc=$?; ams=$(( ($(date +%s%N) - a0) / 1000000 ))
  if [ "$arc" != 0 ] || [ "$ams" -gt 3000 ]; then say "STOP  at N=$n: the cluster API is slow or failing (/readyz rc=$arc, ${ams} ms); stopping to protect the cluster"; stopped=cluster; fi
  # write probe: a short API load on the first tenant
  if [ ! -f "$T/pod" ]; then
    ctl -n $NS create configmap ps-scripts --from-file=loadgen.py --dry-run=client -o yaml | ctl apply -f - >/dev/null
    ctl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: ps-loadgen, namespace: $NS}
spec:
  nodeSelector: {kubernetes.io/hostname: ${NODES[0]}}
  containers:
    - name: c
      image: python:3.12-alpine
      command: [sleep, "7200"]
      volumeMounts: [{name: creds, mountPath: /creds}, {name: s, mountPath: /s}]
  volumes:
    - name: creds
      projected:
        sources:
          - secret: {name: ps-1-admin, items: [{key: tls.crt, path: tls.crt}, {key: tls.key, path: tls.key}]}
          - secret: {name: ps-1-ca, items: [{key: tls.crt, path: ca.crt}]}
    - {name: s, configMap: {name: ps-scripts}}
YAML
    ctl -n $NS wait --for=condition=Ready pod/ps-loadgen --timeout=180s >/dev/null && touch "$T/pod"
  fi
  out=$(ctl -n $NS exec ps-loadgen -- python /s/loadgen.py "ps-1-apiserver.$NS.svc" "$PROBE_S" "$PROBE_RATE" 2>&1 | tail -1)
  scrape_members cur
  w=$(for i in 0 1 2; do python3 etcdp99.py "$T/prev-$i.txt" "$T/cur-$i.txt" etcd_disk_wal_fsync_duration_seconds; done | grep -v NA | sort -n | tail -1)
  b=$(for i in 0 1 2; do python3 etcdp99.py "$T/prev-$i.txt" "$T/cur-$i.txt" etcd_disk_backend_commit_duration_seconds; done | grep -v NA | sort -n | tail -1)
  for i in 0 1 2; do cp "$T/cur-$i.txt" "$T/prev-$i.txt"; done
  db=$(dbsize); ms=$(member_stats); full=$(ctl get virtualizedcontrolplanedatastore "$POOL" -o jsonpath='{.status.conditions[?(@.type=="Full")].status}')
  pr=$(python3 -c 'import json,sys; j=json.loads(sys.argv[1]); print(j["achieved_rps"],j["errors"],j["p50_ms"],j["p99_ms"])' "$out" 2>/dev/null || echo "NA NA NA NA")
  echo "$ready,$(echo $db | awk '{print $1","$2}'),$(echo $ms | awk '{print $1","$2}'),${w:-NA},${b:-NA},$(echo $pr | tr ' ' ','),$rmax,${full:-},$ams" >> "$CSV"
  say "N=$ready db $db MiB, members $ms (MiB, m), wal fsync p99 ${w:-NA} ms, backend commit p99 ${b:-NA} ms, probe $pr (rps errors p50 p99), Ready in ${rmax}s, Full=${full:-}, cluster /readyz ${ams} ms"
  [ -z "$stopped" ] && [ "$full" = True ] && { say "STOP  at N=$n: the pool reports Full"; stopped=full; }
  [ -z "$stopped" ] && python3 -c 'import sys; sys.exit(0 if float(sys.argv[1]) > 0.8*2048 else 1)' "$(echo $db | awk '{print $1}')" 2>/dev/null && { say "STOP  at N=$n: database over 80% of the 2 GiB quota"; stopped=quota; }
  [ -z "$stopped" ] && python3 -c 'import json,sys; j=json.loads(sys.argv[1]); sys.exit(0 if j["errors"]>0.01*j["total"] or j["p99_ms"]>1000 else 1)' "$out" 2>/dev/null && { say "STOP  at N=$n: the write probe degraded ($out)"; stopped=probe; }
done
[ -z "$stopped" ] && say "STOP  reached MAXN=$MAXN without a failure"
say "== result: $n control planes Available on pool $POOL, stop reason: ${stopped:-maxn}"
