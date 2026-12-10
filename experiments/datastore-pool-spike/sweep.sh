#!/usr/bin/env bash
# Scale sweep on the shared etcd pool: N tenants at a fixed per-tenant rate, one step after another.
#
# Usage: sweep.sh <rate-per-tenant> <N> [<N> ...]       e.g. sweep.sh 50 1 5 10 20
# For each N: scale the tenant apiservers to N, run the load generator for 60 s (10 s warmup), then
# record the pool's database size and member state. Results go to results/load-r<rate>-n<N>.json and
# the running log to results/sweep-r<rate>.txt.
set -euo pipefail

RATE="${1:?usage: sweep.sh <rate-per-tenant> <N> [<N> ...]}"
shift
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
NS=spike-dspool
LOG="${HERE}/results/sweep-r${RATE}.txt"
BASE=(etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key)
mkdir -p "${HERE}/results"
: > "${LOG}"

pool_state() {
  kubectl -n "${NS}" exec etcd-0 -- "${BASE[@]}" endpoint status --cluster -w json 2>/dev/null \
    | python3 -I -c '
import json, sys
for e in json.load(sys.stdin):
    s = e["Status"]
    host = e["Endpoint"].split("//")[1].split(".")[0]
    print("   %s: db %.1f MB (in use %.1f MB), leader=%s, raft term %d" % (
        host, s["dbSize"] / 1e6, s["dbSizeInUse"] / 1e6, s["leader"] == s["header"]["member_id"], s["raftTerm"]))'
}

for N in "$@"; do
  {
    echo "################ N=${N}, ${RATE} ops/s per tenant ($(date -u +%H:%M:%SZ))"
    "${HERE}/tenants.sh" "${N}" 2>&1 | tail -3
    "${HERE}/run-load.sh" "r${RATE}-n$(printf '%02d' "${N}")" -tenants "1-${N}" -duration 60s -warmup 10s -rate "${RATE}" -workers 4 2>&1 | tail -12
    echo "pool after N=${N}:"
    pool_state
    echo
  } 2>&1 | tee -a "${LOG}"
done
echo "sweep finished $(date -u +%H:%M:%SZ)" | tee -a "${LOG}"
