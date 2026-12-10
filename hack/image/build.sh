#!/usr/bin/env bash
# Build the manager image on the lab cluster and push it to the local registry.
# Usage: IMG=192.0.2.2:5004/arcology/manager:tag hack/image/build.sh   (or: make image)
#
# Preconditions, each checked here:
#   - the current commit is on forgejo/main (the build job clones it from there)
#   - hack/image/setup-deploy-key.sh has been run once
set -euo pipefail

: "${IMG:?set IMG to the full image reference}"
NS="arcology-build"
REF="$(git rev-parse HEAD)"
SHORT="$(git rev-parse --short HEAD)"

git fetch --quiet forgejo
if ! git merge-base --is-ancestor "${REF}" forgejo/main; then
  echo "Commit ${SHORT} is not on forgejo/main. Push it first: git push forgejo main" >&2
  exit 1
fi
if ! kubectl -n "${NS}" get secret arcology-build-deploy-key >/dev/null 2>&1; then
  echo "Missing secret/arcology-build-deploy-key. Run hack/image/setup-deploy-key.sh once." >&2
  exit 1
fi

JOB="arcology-image-build-${SHORT}${JOB_SUFFIX:-}"   # JOB_SUFFIX keeps the manager and guest image builds of one commit apart
DOCKERFILE="${DOCKERFILE:-Dockerfile}"; BUILD_ARGS="${BUILD_ARGS:-}"
export IMG REF JOB DOCKERFILE BUILD_ARGS
envsubst '${IMG} ${REF} ${JOB} ${DOCKERFILE} ${BUILD_ARGS}' < "$(dirname "$0")/build-job.yaml" | kubectl apply -f -
echo "Submitted job ${JOB}; waiting (up to 15 minutes)..."

for _ in $(seq 1 90); do
  succeeded="$(kubectl -n "${NS}" get job "${JOB}" -o jsonpath='{.status.succeeded}' 2>/dev/null || true)"
  failed="$(kubectl -n "${NS}" get job "${JOB}" -o jsonpath='{.status.failed}' 2>/dev/null || true)"
  if [[ "${succeeded:-0}" == "1" ]]; then
    kubectl -n "${NS}" logs "job/${JOB}" -c build-and-push --tail=3
    echo "Built and pushed: ${IMG}"
    exit 0
  fi
  if [[ "${failed:-0}" != "0" && -n "${failed}" ]]; then
    echo "Build job failed. Last log lines:" >&2
    kubectl -n "${NS}" logs "job/${JOB}" --all-containers --tail=40 >&2 || true
    exit 1
  fi
  sleep 10
done
echo "Timed out waiting for ${JOB}" >&2
kubectl -n "${NS}" logs "job/${JOB}" --all-containers --tail=40 >&2 || true
exit 1
