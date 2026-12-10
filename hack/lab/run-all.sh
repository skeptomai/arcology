#!/usr/bin/env bash
# Run every lab suite for one backend, N times each, and print one summary. This is the gate runner: a gate passes when every
# suite passes three runs in a row (RUNS=3). Each suite's own log is in hack/lab/results/.
# Usage: BACKEND=Plain|Kata|KubeVirt RUNS=3 [SUITES="e2e lifecycle failure kwok worker kata"] hack/lab/run-all.sh
# Defaults: Plain runs e2e lifecycle failure kwok worker; Kata adds the Kata-specific checks (kata.sh). capi.sh needs the nested
# Cluster API environment and is run separately (hack/envs/capi/up.sh).
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
. ./backend.sh
RUNS="${RUNS:-1}"   # one run for routine checks; RUNS=3 is the milestone exit-gate standard (three in a row)
if [ -z "${SUITES:-}" ]; then SUITES="e2e lifecycle failure kwok worker"; [ "$BACKEND" = Kata ] && SUITES="$SUITES kata"; [ "$BACKEND" = KubeVirt ] && SUITES="$SUITES kubevirt"; fi
./preflight.sh || { echo "preflight failed; fix the above (or SKIP_PREFLIGHT=1)"; [ -n "${SKIP_PREFLIGHT:-}" ] || exit 2; }
S="results/gate-${BACKEND}-$(date +%Y%m%d-%H%M%S).txt"; : > "$S"; RC=0
echo "gate run, backend $BACKEND, $RUNS run(s) per suite, suites: $SUITES, $(date -Is)" | tee -a "$S"
for s in $SUITES; do
  case "$s" in
    worker) cmd=(./worker.sh all) ;;
    kwok)   cmd=(./kwok.sh "$RUNS") ;;
    *)      cmd=("./$s.sh") ;;
  esac
  for p in $(pgrep -x kubectl); do tr '\0' ' ' </proc/$p/cmdline | grep -q port-forward && kill "$p"; done   # a stale forward breaks the next suite
  echo "== $s" | tee -a "$S"
  RUNS="$RUNS" "${cmd[@]}" > "/tmp/gate-$s.log" 2>&1; rc=$?
  line=$(grep -E "== summary" "/tmp/gate-$s.log" | tail -1)
  echo "   exit $rc: ${line:-no summary line (see /tmp/gate-$s.log)}" | tee -a "$S"
  # Keep what exists after every suite, so a run that is killed part-way (Forgejo ends any task after 3 hours) still has its logs.
  if [ -n "${LAB_RESULTS_KEEP:-}" ]; then mkdir -p "$LAB_RESULTS_KEEP" && cp -r results/. "$LAB_RESULTS_KEEP"/ && cp "/tmp/gate-$s.log" "$LAB_RESULTS_KEEP/runner-$s.log"; fi
  [ "$rc" -ne 0 ] && RC=1
done
echo "== overall: $([ $RC -eq 0 ] && echo PASS || echo FAIL) (summary: $S)" | tee -a "$S"
exit $RC
