#!/usr/bin/env bash
# Game day (milestone M13): inject each failure in turn against the long-lived tenants and record what happened and how long recovery took.
# Injections, in order (each is one of the L7 scripts, so the bounds and probes are the same as in the individual tests):
#   1 leader kill                         reliability.sh leader      alert ArcologyNoLeader only if it lasts over 2 minutes (it does not)
#   2 controller gone for HOLD seconds    reliability.sh static      ArcologyNoLeader fires (no replica at all), recovers when scaled back
#   3 pool member and leader kill         drills.sh pool             pool condition, tenants unaffected
#   4 eviction and kill, two replicas     drills.sh disruption       none: absorbed by the PodDisruptionBudget and the second replica
#   5 stalled control plane (two-minor    stalled (below)            ArcologyControlPlaneStalled after 15 minutes
#     version jump; the old one keeps serving)
# When PROM_URL is set (a Prometheus that scrapes the manager and loads config/prometheus/rules), the firing Arcology alerts are queried after each
# injection and written to the log: that is the A15 evidence. Without it the script still runs the injections and records recovery times.
# Usage: HOLD=300 PROM_URL=http://... hack/lab/gameday.sh      Writes results/gameday-<time>.txt.
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
NS=arcology-coldstart; LOG="results/gameday-$(date +%Y%m%d-%H%M%S).txt"; HOLD="${HOLD:-300}"; FAILS=0
say() { echo "$*" | tee -a "$LOG"; }
SEEN=$(mktemp)
firing() { curl -s --max-time 10 "$PROM_URL/api/v1/query" --data-urlencode 'query=ALERTS{alertstate="firing",alertname=~"Arcology.*"}' | python3 -c 'import json,sys; print(" ".join(sorted({r["metric"]["alertname"] for r in json.load(sys.stdin)["data"]["result"]})))' 2>/dev/null; }
# A background poller: an alert that fires during an injection and clears before it ends is still recorded.
poll() { while true; do a=$(firing); [ -n "$a" ] && echo "$(date +%T) $CURRENT :: $a" >> "$SEEN"; sleep 20; done; }
CURRENT=start
alerts() { [ -n "${PROM_URL:-}" ] && say "     alerts seen firing so far: $(awk -F' :: ' '{print $2}' "$SEEN" | tr ' ' '\n' | sort -u | tr '\n' ' ')"; }
step() { # step <title> <command...>: run, time it, record the result lines
  local title="$1"; shift; say; say "== $title ($(date -Is))"; local s; s=$(date +%s); CURRENT="$title"
  local out; out=$("$@" 2>&1); local rc=$?
  echo "$out" | grep -E "^(PASS|FAIL)|probe \[" | tee -a "$LOG"
  say "   took $(( $(date +%s) - s ))s, exit $rc"; [ $rc = 0 ] || FAILS=$((FAILS+1)); alerts
}
stalled() {
  local cp=cs-plain cur; cur=$(kubectl -n $NS get vcp $cp -o jsonpath='{.spec.version}')
  kubectl -n $NS patch vcp $cp --type merge -p '{"spec":{"version":"v1.37.0"}}' >/dev/null || return 1
  local s=$(date +%s)
  until [ "$(kubectl -n $NS get vcp $cp -o jsonpath='{.status.conditions[?(@.type=="Stalled")].status}')" = True ]; do [ $(( $(date +%s) - s )) -gt 120 ] && { echo "FAIL  stalled condition did not appear"; kubectl -n $NS patch vcp $cp --type merge -p "{\"spec\":{\"version\":\"$cur\"}}" >/dev/null; return 1; }; sleep 3; done
  echo "PASS  Stalled True in $(( $(date +%s) - s ))s: $(kubectl -n $NS get vcp $cp -o jsonpath='{.status.conditions[?(@.type=="Stalled")].reason}')"
  [ "$(kubectl -n $NS get vcp $cp -o jsonpath='{.status.conditions[?(@.type=="Available")].status}')" = True ] && echo "PASS  the control plane keeps serving while stalled" || echo "FAIL  not Available while stalled"
  [ -n "${PROM_URL:-}" ] && sleep 960
  kubectl -n $NS patch vcp $cp --type merge -p "{\"spec\":{\"version\":\"$cur\"}}" >/dev/null
  s=$(date +%s); until [ "$(kubectl -n $NS get vcp $cp -o jsonpath='{.status.conditions[?(@.type=="Stalled")].status}')" != True ]; do [ $(( $(date +%s) - s )) -gt 180 ] && { echo "FAIL  Stalled did not clear"; return 1; }; sleep 3; done
  echo "PASS  Stalled cleared in $(( $(date +%s) - s ))s after the spec was put back"
}
[ -n "${PROM_URL:-}" ] && { poll & POLL=$!; trap 'kill $POLL 2>/dev/null' EXIT; }
say "Game day, $(date -Is), HOLD=${HOLD}s, Prometheus: ${PROM_URL:-none (alert evidence not collected)}"
step "1 kill the leading controller replica" ./reliability.sh leader
step "2 controller gone for ${HOLD}s" env HOLD=$HOLD ./reliability.sh static
step "3 kill a pool member and the pool leader" ./drills.sh pool
step "4 eviction and kill under two replicas" ./drills.sh disruption
step "5 stalled control plane" stalled
if [ -n "${PROM_URL:-}" ]; then
  kill $POLL 2>/dev/null; say; say "== alert evidence (Prometheus ALERTS, polled every 20 s): which Arcology alerts fired during which injection"
  awk -F' :: ' '{split($1,a," "); key=substr($1,10) " -> " $2; if(!(key in seen)){seen[key]=1; print "   first seen " a[1] " during: " substr($1,10) ": " $2}}' "$SEEN" | tee -a "$LOG"
fi
say; say "== game day finished: $FAILS injection(s) with failures (log: $LOG)"; [ $FAILS = 0 ]
