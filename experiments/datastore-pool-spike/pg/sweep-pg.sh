#!/usr/bin/env bash
# The same scale sweep as sweep.sh, on the Postgres-under-kine pool.
#
# Usage: pg/sweep-pg.sh <rate-per-tenant> <N> [<N> ...]       e.g. pg/sweep-pg.sh 50 1 5 10 20
# For each N: scale the tenant pods to N, run the load generator for 60 s (10 s warmup) with exactly the
# same workload as the etcd sweep, then record the size of the tenant databases. Results go to
# results/load-pg-r<rate>-n<N>.json and the log to results/sweep-pg-r<rate>.txt.
set -euo pipefail

RATE="${1:?usage: pg/sweep-pg.sh <rate-per-tenant> <N> [<N> ...]}"
shift
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export NS=spike-pg
LOG="${HERE}/results/sweep-pg-r${RATE}.txt"
mkdir -p "${HERE}/results"
: > "${LOG}"

for N in "$@"; do
  {
    echo "################ PG N=${N}, ${RATE} ops/s per tenant ($(date -u +%H:%M:%SZ))"
    "${HERE}/pg/tenants-pg.sh" "${N}" 2>&1 | tail -2
    "${HERE}/run-load.sh" "pg-r${RATE}-n$(printf '%02d' "${N}")" -tenants "1-${N}" -duration 60s -warmup 10s -rate "${RATE}" -workers 4 2>&1 | tail -12
    echo "pool after N=${N}:"
    kubectl -n "${NS}" exec postgres-0 -- psql -U postgres -tA -c "select 'tenant databases total: ' || round(sum(pg_database_size(datname))/1e6) || ' MB across ' || count(*) || ' databases' from pg_database where datname like 'tenant\_%'" 2>/dev/null | sed 's/^/   /'
    echo
  } 2>&1 | tee -a "${LOG}"
done
echo "sweep finished $(date -u +%H:%M:%SZ)" | tee -a "${LOG}"
