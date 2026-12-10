#!/usr/bin/env bash
# Run the shared load generator against the tenant apiservers and save the JSON result.
#
# The Go source is shipped to the cluster as a ConfigMap and run as a Job in a golang container, so no
# image has to be built. The Job runs on lab-node6 (not on the workers that host the pool and the tenants),
# with a CPU limit, so the load generator is not the bottleneck and does not disturb the pool nodes.
#
# Usage: run-load.sh <label> [loadgen flags...]
#   e.g. run-load.sh n05 -tenants 1-5 -duration 60s -rate 50
#        run-load.sh noisy -tenants 1-10 -noisy 3:rate=0,workers=32,payload=100000
# Output: results/load-<label>.json, plus resource samples in results/load-<label>.top.txt.
set -euo pipefail

LABEL="${1:?usage: run-load.sh <label> [loadgen flags...]}"
shift
NS="${NS:-spike-dspool}"   # spike-pg for the Postgres-under-kine pool
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
JOB="loadgen-${LABEL}"
OUT="${HERE}/results/load-${LABEL}.json"
TOP="${HERE}/results/load-${LABEL}.top.txt"
mkdir -p "${HERE}/results"

# Total runtime the Job may take: warmup + measured + compile and readiness margin.
DURATION="10s"; WARMUP="10s"
args=("$@")
for ((i = 0; i < ${#args[@]}; i++)); do
  [[ "${args[i]}" == "-duration" ]] && DURATION="${args[i+1]}"
  [[ "${args[i]}" == "-warmup" ]] && WARMUP="${args[i+1]}"
done
secs() { local v="$1"; case "$v" in *m) echo $(( ${v%m} * 60 ));; *s) echo "${v%s}";; *) echo "$v";; esac; }
RUN_SECS=$(( $(secs "${DURATION}") + $(secs "${WARMUP}") ))

kubectl -n "${NS}" create configmap loadgen-src --from-file=main.go="${HERE}/loadgen/main.go" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "${NS}" delete job "${JOB}" --ignore-not-found >/dev/null

# Pass the arguments as a JSON list in the container's args, so no shell quoting is involved.
ARGS_JSON="$(python3 -I -c 'import json,sys; print(json.dumps(sys.argv[1:]))' -label "${LABEL}" -service "tenant-%d.${NS}.svc:6443" "${args[@]}")"

kubectl apply -f - >/dev/null <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: ${JOB}
  namespace: ${NS}
spec:
  backoffLimit: 0
  ttlSecondsAfterFinished: 7200
  template:
    spec:
      restartPolicy: Never
      nodeSelector: {kubernetes.io/hostname: lab-node6}
      containers:
        - name: loadgen
          image: golang:1.26-bookworm
          workingDir: /src
          env:
            - {name: HOME, value: /tmp}
            - {name: GOCACHE, value: /tmp/gocache}
            - {name: GOPATH, value: /tmp/go}
            - {name: GOFLAGS, value: -mod=mod}
          command: ["go", "run", "main.go"]
          args: ${ARGS_JSON}
          resources:
            requests: {cpu: "1", memory: 512Mi}
            limits: {cpu: "4", memory: 2Gi}
          volumeMounts:
            - {name: src, mountPath: /src}
            - {name: auth, mountPath: /auth, readOnly: true}
      volumes:
        - name: src
          configMap: {name: loadgen-src}
        - name: auth
          secret:
            secretName: tenant-auth
            items:
              - {key: token, path: token}
EOF

echo "Job ${JOB} submitted (measured run ${RUN_SECS}s plus compile and readiness)."

# Sample resource use once, in the middle of the measured window.
(
  sleep $(( 60 + RUN_SECS / 2 ))
  {
    echo "== kubectl top pods ($(date -u +%H:%M:%SZ), mid-run)"
    kubectl -n "${NS}" top pods 2>&1
    echo; echo "== kubectl top nodes"
    kubectl top nodes 2>&1
  } > "${TOP}" 2>&1 || true
) &
SAMPLER=$!

kubectl -n "${NS}" wait --for=condition=complete "job/${JOB}" --timeout=$(( RUN_SECS + 420 ))s >/dev/null 2>&1 || {
  echo "Job did not complete; last log lines:" >&2
  kubectl -n "${NS}" logs "job/${JOB}" --tail=30 >&2 || true
  kill "${SAMPLER}" 2>/dev/null || true
  exit 1
}
wait "${SAMPLER}" 2>/dev/null || true

kubectl -n "${NS}" logs "job/${JOB}" 2>/dev/null | grep '^{' | tail -1 > "${OUT}"
echo "Saved ${OUT}"
python3 -I "${HERE}/summarize.py" "${OUT}"
