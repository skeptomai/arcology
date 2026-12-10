#!/usr/bin/env bash
# M15 acceptance runner: every criterion A1 to A15 as a scripted scenario, per backend, with one report under docs/acceptance/.
# It does not reimplement the suites; it runs the existing lab scripts and maps each criterion to the checks that prove it.
# Usage: BACKEND=Plain|Kata|KubeVirt [RUN=1] [ONLY="A5 A6"] hack/acceptance.sh
#   A14 is a measurement criterion (M14 result tables), checked by file presence, not rerun.
#   A13 (Cluster API) needs the nested environment (hack/envs/capi/up.sh) and runs on Plain only (decision recorded in hack/lab/README.md).
#   A15 in this run is the promtool unit tests (make test-alerts) only. By owner decision (2026-12-04) the game day (gameday.sh) runs once per gate, not per run, and the
#   "runbook followed by someone who did not write it" exercise was waived on 2026-11-29; the report says so.
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
BACKEND="${BACKEND:-Plain}"; RUN="${RUN:-1}"; export BACKEND
TS=$(date +%Y%m%d-%H%M%S); mkdir -p docs/acceptance
REPORT="docs/acceptance/acceptance-${BACKEND}-run${RUN}-${TS}.md"
declare -A RES NOTE
# criterion -> "script|what"
run() { # id cmd...
  local id=$1; shift
  case " ${ONLY:-$id} " in *" $id "*) ;; *) return;; esac
  local log="docs/acceptance/logs/${BACKEND}-run${RUN}-${TS}-${id}.log"; mkdir -p docs/acceptance/logs
  echo "== $id: $*"; "$@" >"$log" 2>&1; local rc=$?
  RES[$id]=$([ $rc = 0 ] && echo PASS || echo FAIL); NOTE[$id]="$(grep -E '== summary' "$log" | tail -1)"
  echo "   ${RES[$id]} ${NOTE[$id]}"
}
lab() { hack/lab/"$1"; }
# One suite run covers several criteria; map after running. e2e: A1, A4 (isolation). lifecycle: A5 A6 A7 A12. worker: A2 A3.
# drills: A9 (eviction/kill) and A10 (pool). backup: A11. reliability: A8. capi: A13.
run SUITE-e2e        hack/lab/e2e.sh
run SUITE-lifecycle  hack/lab/lifecycle.sh
run SUITE-worker     hack/lab/worker.sh all
DRILL_BACKENDS="$BACKEND" run SUITE-drills hack/lab/drills.sh
[ "$BACKEND" = Kata ] && run SUITE-kata hack/lab/kata.sh
[ "$BACKEND" = KubeVirt ] && run SUITE-kubevirt hack/lab/kubevirt.sh
run SUITE-backup     hack/lab/backup.sh
run SUITE-reliability hack/lab/reliability.sh
if [ "$BACKEND" = Plain ]; then if [ -s hack/envs/capi/.kubeconfig ]; then run SUITE-capi hack/lab/capi.sh; else echo "== A13: nested Cluster API environment not present (hack/envs/capi/up.sh); reported SKIPPED"; fi; fi
run A15-alerts       make test-alerts
declare -A MAP=( [A1]=SUITE-e2e [A2]=SUITE-worker [A3]=SUITE-worker [A4]=SUITE-e2e [A5]=SUITE-lifecycle [A6]=SUITE-lifecycle [A7]=SUITE-lifecycle
  [A8]=SUITE-reliability [A9]=SUITE-drills [A10]=SUITE-drills [A11]=SUITE-backup [A12]=SUITE-lifecycle [A13]=SUITE-capi [A15]=A15-alerts )
A14=$([ -s docs/results/density-plain-kubevirt.md ] && [ -s docs/results/light-load.md ] && [ -s docs/results/kata-option-a.md ] && echo PASS || echo FAIL)
{
  echo "# Acceptance report: $BACKEND, run $RUN, $(date -Is)"; echo
  echo "Controller image: $(kubectl -n arcology-system get deploy arcology-controller-manager -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null)"; echo
  echo "| Criterion | Result | Suite | Evidence |"; echo "|---|---|---|---|"; for x in SUITE-kata SUITE-kubevirt; do [ -n "${RES[$x]:-}" ] && echo "| backend-specific | ${RES[$x]} | $x | ${NOTE[$x]:-} |"; done
  for a in A1 A2 A3 A4 A5 A6 A7 A8 A9 A10 A11 A12 A13 A14 A15; do
    if [ "$a" = A14 ]; then r=$A14; s="result tables"; n="docs/results/"; else s=${MAP[$a]:-}; r=${RES[$s]:-SKIPPED}; n=${NOTE[$s]:-}
    if [ "$a" = A13 ] && [ "$BACKEND" != Plain ]; then r="N/A"; n="Plain only by decision (hack/lab/README.md): core-controller code shared by both backends"; fi; fi
    echo "| $a | $r | $s | $n |"
  done
  echo; echo "Notes:"
  echo "- A13 is Plain only by decision (hack/lab/README.md); N/A on the other backends."
  echo "- A14 is checked by the presence of the M14 result tables; it is not re-measured."
  echo "- A15 here is the alert rule unit tests (promtool). The game day (gameday.sh) is run once per gate, and the runbook-followed exercise was waived by the owner (2026-11-29); neither is part of this run."
} | tee "$REPORT"
! grep -qE '\| (FAIL|SKIPPED) \|' "$REPORT"
