#!/usr/bin/env bash
# L7 light-load measurement (milestone M14, plan task 2: "memory and CPU idle and under light load"). For one backend, RUNS times: create one
# one-replica control plane, wait for Ready, record idle memory and CPU (kubelet working set of the tenant's pods), run a steady light API load
# against it (loadgen.py: create, get, list, update, delete of ConfigMaps plus a watch, RATE requests per second for LOAD_S seconds) while
# sampling memory and CPU every 15 s, record the request latencies and errors, then delete the control plane. Writes results/lightload-<backend>-<time>.{txt,csv}.
# Usage: BACKEND=Plain|Kata|KubeVirt [RUNS=3 RATE=40 LOAD_S=240 IDLE_S=90 SWEEP_NODE=lab-node8] hack/lab/lightload.sh
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
BACKEND="${BACKEND:-Plain}"; export SWEEP_NODE="${SWEEP_NODE:-lab-node8}"; . ./backend.sh
NODE="$SWEEP_NODE"; [ "$BACKEND" = Kata ] && NODE="$KATA_NODE"
RUNS="${RUNS:-3}"; RATE="${RATE:-40}"; LOAD_S="${LOAD_S:-240}"; IDLE_S="${IDLE_S:-90}"
NS=arcology-lightload; POOL=lab-pool; POOLNS=lab-pool-etcd; VERSION="${VERSION:-v1.35.5}"
TS=$(date +%Y%m%d-%H%M%S); LOG="results/lightload-$BACKEND-$TS.txt"; CSV="results/lightload-$BACKEND-$TS.csv"
say() { echo "$*" | tee -a "$LOG"; }
ctl() { kubectl --request-timeout=60s "$@"; }
now() { date +%s; }
T=$(mktemp -d)
summary() { ctl get --raw "/api/v1/nodes/$NODE/proxy/stats/summary" > "$T/sum.json" 2>/dev/null && python3 podstats.py "$T/sum.json" "$NS" ll-loadgen; }
dbsize() { ctl -n $POOLNS exec etcd-0 -- etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key endpoint status -w json 2>/dev/null \
  | python3 -c 'import json,sys; d=json.load(sys.stdin)[0]["Status"]; print(round(d["dbSize"]/2**20,1), round(d["dbSizeInUse"]/2**20,1))' 2>/dev/null || echo "NA NA"; }
cleanup() { trap - EXIT INT TERM; say "== cleanup"; ctl -n $NS delete vcp --all --wait=true --timeout=300s >/dev/null 2>&1; ctl -n $NS delete pod ll-loadgen --wait=false >/dev/null 2>&1
  ctl -n $NS delete cm ll-scripts >/dev/null 2>&1; ctl delete ns $NS --wait=false >/dev/null 2>&1; rm -rf "$T"; say "log: $LOG, table: $CSV"; }
trap cleanup EXIT INT TERM
say "L7 light load, backend $BACKEND on $NODE, runs $RUNS, rate $RATE/s for ${LOAD_S}s after ${IDLE_S}s idle, $(date -Is)"
say "node before: $(ctl get node "$NODE" -o jsonpath='{.status.nodeInfo.kubeletVersion} {.status.nodeInfo.containerRuntimeVersion}'); pool: $(ctl get virtualizedcontrolplanedatastore $POOL -o jsonpath='{.status.tenants}') tenants"
# a previous run may still be deleting the namespace (ns delete is not waited for): wait until it is gone, or creating tenants fails
for _ in $(seq 1 60); do ctl get ns $NS >/dev/null 2>&1 || break; sleep 5; done
ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
echo "run,ready_s,idle_mem_mib,idle_cpu_m,load_mem_mean_mib,load_mem_max_mib,load_cpu_mean_m,load_cpu_max_m,requests,errors,rps,p50_ms,p95_ms,p99_ms,db_mib_before,db_mib_after" > "$CSV"
V=$(virt_block)
for run in $(seq 1 "$RUNS"); do
  cp="ll-$(echo "$BACKEND" | tr 'A-Z' 'a-z')-$run"; say; say "---- run $run: $cp"
  ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $cp, namespace: $NS}
spec:
  version: $VERSION
  replicas: 1
  virtualization: $V
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
  s=$(now); rdy=""
  while [ $(( $(now) - s )) -lt 900 ]; do
    [ "$(ctl -n $NS get vcp $cp -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" = True ] && { rdy=$(( $(now) - s )); break; }; sleep 3
  done
  [ -n "$rdy" ] || { say "FAIL  $cp not Ready in 900 s"; ctl -n $NS delete vcp $cp --wait=true --timeout=300s >/dev/null 2>&1; continue; }
  say "Ready in ${rdy}s"
  # load generator pod with the tenant's admin credentials (same shape as the drill prober)
  ctl -n $NS create configmap ll-scripts --from-file=loadgen.py --dry-run=client -o yaml | ctl apply -f - >/dev/null
  ctl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: ll-loadgen, namespace: $NS}
spec:
  nodeSelector: {kubernetes.io/hostname: $NODE}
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
    - {name: s, configMap: {name: ll-scripts}}
YAML
  ctl -n $NS wait --for=condition=Ready pod/ll-loadgen --timeout=180s >/dev/null || { say "FAIL  loadgen pod"; ctl -n $NS delete vcp $cp --wait=true --timeout=300s >/dev/null 2>&1; continue; }
  sleep 45   # settle after boot
  # idle window
  : > "$T/idle.txt"; e=$(( $(now) + IDLE_S )); while [ "$(now)" -lt "$e" ]; do summary >> "$T/idle.txt"; sleep 15; done
  idle=$(awk '{m+=$1; c+=$2; n++} END{printf "%.0f %.1f", m/n, c/n}' "$T/idle.txt"); say "idle: $idle (memory MiB, CPU m)"
  dbb=$(dbsize)
  # load window with sampling
  : > "$T/load.txt"; ( e=$(( $(now) + LOAD_S + 5 )); while [ "$(now)" -lt "$e" ]; do summary >> "$T/load.txt"; sleep 15; done ) & SAMP=$!
  out=$(ctl -n $NS exec ll-loadgen -- python /s/loadgen.py "$cp-apiserver.$NS.svc" "$LOAD_S" "$RATE" 2>&1 | tail -1); wait $SAMP 2>/dev/null
  dba=$(dbsize)
  say "load: $out"
  row=$(python3 - "$out" "$T/load.txt" <<'PY'
import json,sys
j=json.loads(sys.argv[1]); S=[l.split() for l in open(sys.argv[2]) if l.strip()]
m=[float(x[0]) for x in S]; c=[float(x[1]) for x in S]
print(f'{sum(m)/len(m):.0f},{max(m):.0f},{sum(c)/len(c):.1f},{max(c):.1f},{j["total"]},{j["errors"]},{j["achieved_rps"]},{j["p50_ms"]},{j["p95_ms"]},{j["p99_ms"]}')
PY
) || { say "FAIL  could not parse the load result"; row=",,,,,,,,,"; }
  echo "$run,$rdy,$(echo $idle | awk '{print $1","$2}'),$row,$(echo $dbb | awk '{print $1}'),$(echo $dba | awk '{print $1}')" >> "$CSV"
  say "row: $(tail -1 "$CSV")"
  ctl -n $NS delete pod ll-loadgen --wait=false >/dev/null 2>&1
  ctl -n $NS delete vcp $cp --wait=true --timeout=300s >/dev/null 2>&1
done
say; cat "$CSV" | tee -a "$LOG" >/dev/null
