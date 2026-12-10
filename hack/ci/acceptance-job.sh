#!/usr/bin/env bash
# One acceptance run for one backend, as the lab runner executes it (see .forgejo/workflows/acceptance.yml). Writes progress to $KEEP/<backend>-run<N>/STATUS
# (the monitor on lab-host reads it: deploy/ci-lab/acceptance-monitor.sh) and keeps every log and report there. Exit 0 only if the whole run passed.
# Needs: BACKEND, RUN. IMG defaults to the image the workflow built for this commit. Optional: KEEP (results dir). "Freshly installed controller" means the manager Deployment is deleted and
# redeployed from the same overlay the lab uses; the CRDs are NOT removed (that would delete the long-lived cs-* tenants and every pool binding).
set -uo pipefail
cd "$(dirname "$0")/../.."
: "${BACKEND:?}" "${RUN:?}"; IMG="${IMG:-192.0.2.2:5004/arcology/manager:$(git rev-parse --short HEAD)}"   # the tag the workflow's build job pushed
KEEP="${KEEP:-/data/results/acceptance-$(git rev-parse --short HEAD)}"; D="$KEEP/$BACKEND-run$RUN"; mkdir -p "$D"
st() { echo "$(date -Is) $*" >> "$D/STATUS"; echo "== $*"; }
finish() { rc=$1; hack/envs/capi/ensure.sh stop; mkdir -p "$D/lab-results" "$D/acceptance"; cp -r hack/lab/results/. "$D/lab-results/" 2>/dev/null; cp -r docs/acceptance/. "$D/acceptance/" 2>/dev/null
           st "$([ "$rc" = 0 ] && echo pass || echo fail) backend=$BACKEND run=$RUN ($2)"; exit "$rc"; }
st "start backend=$BACKEND run=$RUN image=$IMG commit=$(git rev-parse --short HEAD)"
# shutdown guard: the lab powers off at 21:00 America/Los_Angeles
now=$(TZ=America/Los_Angeles date +%H:%M); left=$(( (21 - 10#${now%:*}) * 60 - 10#${now#*:} )); need="${NEED_MIN:-110}"
[ "$left" -gt 0 ] && [ "$left" -lt "$need" ] && finish 2 "not enough time before the 21:00 shutdown ($left min left, need $need); defer it first"
st "preflight"; hack/lab/preflight.sh > "$D/preflight.log" 2>&1 || finish 2 "preflight failed (see preflight.log)"
st "fresh controller: delete and redeploy the manager ($IMG)"
kubectl -n arcology-system delete deploy arcology-controller-manager --wait=true --timeout=120s > "$D/deploy.log" 2>&1
make deploy-lab OVERLAY=config/lab-openbao IMG="$IMG" >> "$D/deploy.log" 2>&1 || finish 2 "deploy failed (see deploy.log)"
kubectl -n arcology-system rollout status deploy/arcology-controller-manager --timeout=240s >> "$D/deploy.log" 2>&1 || finish 2 "manager did not become ready"
st "leak check"; hack/lab/leakcheck.sh > "$D/leakcheck.log" 2>&1 || finish 1 "secret material found (see leakcheck.log)"
if [ "$BACKEND" = Plain ]; then   # A13 runs on Plain only: bring up the nested Cluster API environment (E3) first
  st "A13 environment (hack/envs/capi/ensure.sh)"
  IMG="$IMG" hack/envs/capi/ensure.sh > "$D/capi-env.log" 2>&1 || finish 2 "A13 environment failed (see capi-env.log)"
fi
st "acceptance: make acceptance BACKEND=$BACKEND RUN=$RUN"
BACKEND="$BACKEND" RUN="$RUN" make acceptance > "$D/acceptance.log" 2>&1; rc=$?
hack/envs/capi/ensure.sh stop
finish "$rc" "$(grep -cE '\| PASS \|' "$D/acceptance.log") criteria passed; report in acceptance/"
