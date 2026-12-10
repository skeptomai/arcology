#!/usr/bin/env bash
# Run the load generator and inject a pool event part-way through the measured window.
#
# Usage: with-event.sh <label> <event> <offset-seconds> -- <loadgen flags...>
#   e.g. with-event.sh maint-n10 maintenance 30 -- -tenants 1-10 -rate 50 -duration 60s
# Waits until the load generator reports it is running, sleeps the offset (counted from the start of the
# run, so use an offset greater than the warmup), runs events.sh <event>, waits for the run to finish,
# then prints the summary including the per-second timeline.
set -euo pipefail

LABEL="${1:?usage: with-event.sh <label> <event> <offset-seconds> -- <loadgen flags...>}"
EVENT="${2:?event}"
OFFSET="${3:?offset seconds}"
shift 3
[[ "${1:-}" == "--" ]] && shift
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Defaults are the etcd pool. For the Postgres pool:
#   NS=spike-pg EVENTS=pg/events-pg.sh POOL_LABEL=app=postgres with-event.sh ...
export NS="${NS:-spike-dspool}"
EVENTS="${EVENTS:-events.sh}"
POOL_LABEL="${POOL_LABEL:-app=etcd-pool}"
LOG="${HERE}/results/event-${LABEL}.txt"
mkdir -p "${HERE}/results"

"${HERE}/run-load.sh" "${LABEL}" "$@" > "${LOG}.run" 2>&1 &
RUN=$!

# Wait for the measured run to start (the pod compiles the generator and waits for the tenants first).
for _ in $(seq 1 120); do
  if kubectl -n "${NS}" logs "job/loadgen-${LABEL}" 2>/dev/null | grep -q '^running:'; then break; fi
  sleep 3
done
STARTED=$(date +%s)
echo "load running; injecting '${EVENT}' at +${OFFSET}s" | tee "${LOG}"
sleep "${OFFSET}"
"${HERE}/${EVENTS}" "${EVENT}" 2>&1 | tee -a "${LOG}"

wait "${RUN}" || { echo "load run failed" | tee -a "${LOG}"; tail -20 "${LOG}.run"; exit 1; }
{
  echo "event '${EVENT}' injected $(( $(date +%s) - STARTED ))s after the run started"
  sed -n '/^==/,$p' "${LOG}.run"
} | tee -a "${LOG}"
echo "pool afterwards:"
kubectl -n "${NS}" get pods -l "${POOL_LABEL}" --no-headers | awk '{print "   "$1, $2, $3, "restarts="$4}'
