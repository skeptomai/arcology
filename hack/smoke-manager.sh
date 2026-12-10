#!/usr/bin/env bash
# L5 smoke test for milestone M0: the deployed manager is healthy.
#
# Checks, against the cluster in the current kubeconfig:
#   1. the manager Deployment is Available
#   2. the leader-election Lease is held
#   3. /healthz and /readyz answer "ok" (through the API server's pod proxy)
#   4. the secured metrics endpoint serves controller-runtime metrics to an authorized client
#
# Prerequisite: `make deploy IMG=...` has been run. Exits non-zero if any check fails.
set -uo pipefail

NS="${ARCOLOGY_NAMESPACE:-arcology-system}"
DEPLOY="arcology-controller-manager"
PASS=0
FAIL=0

ok()   { echo "PASS  $1"; PASS=$((PASS + 1)); }
bad()  { echo "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL + 1)); }

echo "== arcology manager smoke test, namespace ${NS}"

if kubectl -n "${NS}" wait --for=condition=Available "deployment/${DEPLOY}" --timeout=120s >/dev/null 2>&1; then
  ok "Deployment ${DEPLOY} is Available"
else
  bad "Deployment ${DEPLOY} is Available" "not available within 120 s"
  kubectl -n "${NS}" get pods 2>&1 | sed 's/^/        /'
  echo "== summary: ${PASS} passed, ${FAIL} failed"
  exit 1
fi

POD="$(kubectl -n "${NS}" get pods -l control-plane=controller-manager -o jsonpath='{.items[0].metadata.name}')"
echo "     pod: ${POD}"

HOLDER="$(kubectl -n "${NS}" get leases -o jsonpath='{.items[*].spec.holderIdentity}' 2>/dev/null)"
if [[ -n "${HOLDER// /}" ]]; then
  ok "leader-election Lease is held"
else
  bad "leader-election Lease is held" "no holderIdentity"
fi

for path in healthz readyz; do
  body="$(kubectl get --raw "/api/v1/namespaces/${NS}/pods/${POD}:8081/proxy/${path}" 2>&1 || true)"
  if [[ "${body}" == "ok" ]]; then ok "/${path} answers ok"; else bad "/${path} answers ok" "${body:0:80}"; fi
done

# Metrics are served over TLS and require authorization (the Kubebuilder default), so scrape them
# the way Prometheus would: with a token that is bound to the metrics-reader role.
SA="arcology-smoke-metrics"
CRB="arcology-smoke-metrics"
cleanup() {
  kubectl delete clusterrolebinding "${CRB}" --ignore-not-found >/dev/null 2>&1
  kubectl -n "${NS}" delete serviceaccount "${SA}" --ignore-not-found >/dev/null 2>&1
  kubectl -n "${NS}" delete pod arcology-smoke-curl --ignore-not-found >/dev/null 2>&1
}
trap cleanup EXIT

if kubectl -n "${NS}" create serviceaccount "${SA}" >/dev/null 2>&1 \
   && kubectl create clusterrolebinding "${CRB}" --clusterrole=arcology-metrics-reader \
        --serviceaccount="${NS}:${SA}" >/dev/null 2>&1; then
  TOKEN="$(kubectl -n "${NS}" create token "${SA}")"
  METRICS="$(kubectl -n "${NS}" run arcology-smoke-curl --rm -i --restart=Never --quiet \
      --image=docker.io/curlimages/curl:latest -- \
      curl -sk -m 20 -H "Authorization: Bearer ${TOKEN}" \
      "https://${DEPLOY}-metrics-service.${NS}.svc:8443/metrics" 2>&1 | head -c 400000)"
  if grep -q '^controller_runtime_' <<<"${METRICS}"; then
    ok "metrics endpoint serves controller_runtime_* series"
  else
    bad "metrics endpoint serves controller_runtime_* series" "${METRICS:0:120}"
  fi
else
  bad "metrics endpoint serves controller_runtime_* series" "could not create the scrape identity"
fi

echo "== summary: ${PASS} passed, ${FAIL} failed"
[[ ${FAIL} -eq 0 ]]
