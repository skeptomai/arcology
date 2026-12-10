#!/usr/bin/env bash
# L7 cold start (milestone M13): after the nightly shutdown (21:00) and start-up (05:00), every control plane in
# $NS must reach Ready without anyone touching anything. Run it in the morning once the cluster is powering up; it only observes.
# The tenants are created once with `hack/lab/coldstart.sh setup` (one per backend) and left running across the night.
# Usage: hack/lab/coldstart.sh [setup|check]    LIMIT=<seconds> (default 1800) is how long to wait after the API answers; BOOT_AT, BOUND: see below.
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
NS="${NS:-arcology-coldstart}"; LIMIT="${LIMIT:-1800}"; POOL="${POOL:-lab-pool}"; KATA_NODE="${KATA_NODE:-lab-node9}"
ctl() { kubectl --request-timeout=20s "$@"; }
if [ "${1:-check}" = setup ]; then
  ctl create ns "$NS" --dry-run=client -o yaml | ctl apply -f - >/dev/null
  for b in Plain Kata KubeVirt; do
    v=$(BACKEND=$b KATA_NODE=$KATA_NODE bash -c '. ./backend.sh; virt_block')
    ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: cs-$(echo "$b" | tr A-Z a-z), namespace: $NS}
spec:
  version: v1.35.5
  replicas: 1
  virtualization: $v
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
  done
  exit 0
fi
LOG="results/coldstart-$(date +%Y%m%d-%H%M%S).txt"
say() { echo "$*" | tee -a "$LOG"; }
PASS=0; FAIL=0
say "L7 cold start check, $(date -Is); namespace $NS, limit ${LIMIT}s after the API answers"
s=$(date +%s); until ctl get --raw /readyz >/dev/null 2>&1; do [ $(( $(date +%s) - s )) -gt 3600 ] && { say "FAIL  cluster API never answered"; exit 1; }; sleep 10; done
say "API answered after $(( $(date +%s) - s ))s of waiting"
say "uptime of the first node: $(ctl get nodes -o jsonpath='{.items[0].status.conditions[?(@.type=="Ready")].lastTransitionTime}')"
names=$(ctl -n "$NS" get vcp -o name 2>/dev/null); [ -n "$names" ] || { say "FAIL  no control planes in $NS (run setup)"; exit 1; }
# The clock starts at the nightly power-on (BOOT_AT, default today 05:00 local), not when this script runs: a control plane that became Ready
# two hours after boot must fail even if the script only looks later. The bound is BOUND seconds after BOOT_AT (default 1800).
BOOT=$(date -d "${BOOT_AT:-today 05:00}" +%s); BOUND="${BOUND:-1800}"
say "boot reference $(date -d @$BOOT -Is), bound ${BOUND}s after it"
s=$(date +%s)
while [ $(( $(date +%s) - s )) -lt "$LIMIT" ]; do
  left=0
  for n in $names; do [ "$(ctl -n "$NS" get "$n" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" = True ] || left=1; done
  [ $left = 0 ] && break; sleep 10
done
for n in $names; do
  st=$(ctl -n "$NS" get "$n" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)
  if [ "$st" = True ]; then
    at=$(date -d "$(ctl -n "$NS" get "$n" -o jsonpath='{.status.conditions[?(@.type=="Ready")].lastTransitionTime}')" +%s); d=$(( at - BOOT ))
    if [ "$d" -le "$BOUND" ]; then say "PASS  $n Ready ${d}s after the power-on (bound ${BOUND}s)"; PASS=$((PASS+1))
    else say "FAIL  $n became Ready only ${d}s after the power-on (bound ${BOUND}s)"; FAIL=$((FAIL+1)); fi
  else say "FAIL  $n not Ready within ${LIMIT}s ($(ctl -n "$NS" get "$n" -o jsonpath='{range .status.conditions[*]}{.type}={.status}/{.reason} {end}' 2>/dev/null))"; FAIL=$((FAIL+1)); fi
done
say "restarts of the manager since boot: $(ctl -n arcology-system get pods -o jsonpath='{.items[*].status.containerStatuses[*].restartCount}')"
# On a failure, pull the evidence the Kata node recorded unattended (journal, Kata shared dir, pelagos-cri diag bundle) before anyone deletes a pod.
# FETCH_CAPTURES=1 forces it on a passing run too (a healthy boot's captures are the baseline). Best-effort: a fetch problem never changes the verdict.
if [ "$FAIL" -ne 0 ] || [ -n "${FETCH_CAPTURES:-}" ]; then say; say "== node evidence (read-only, from ${KATA_NODE})"; ./coldstart-captures.sh fetch "$KATA_NODE" 2>&1 | tee -a "$LOG" || true; fi
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"; [ "$FAIL" -eq 0 ]
