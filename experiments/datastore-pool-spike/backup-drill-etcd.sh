#!/usr/bin/env bash
# Per-tenant backup and restore drill on the SHARED ETCD pool.
#
# Question: if one tenant loses data, can an operator restore just that tenant, without touching its
# neighbours and without restoring the whole pool? Method: prefix-scoped consistent dump and replay,
# using etcd's native gRPC client (the JSON gateway ignores certificate-CN authentication).
#
#   1. seed tenant T and neighbour T+1 with known ConfigMaps, and record their content digests
#   2. back up ONLY tenant T's key range (consistent: every page at one revision)
#   3. disaster: delete all of tenant T's ConfigMaps through its API
#   4. stop tenant T's apiserver, replace its key range from the backup, start it again
#   5. verify tenant T's digest matches the original, and the neighbour's digest never changed
# Reports how long the backup took, how long tenant T was down, and the result of every check.
#
# Usage: backup-drill-etcd.sh [tenant=4] [count=200]
set -euo pipefail

T="${1:-4}"
COUNT="${2:-200}"
NB=$((T + 1))
NS=spike-dspool
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PYTOOL() { kubectl -n "${NS}" exec -c py toolbox -- python3 /tools/tenant_tool.py "$@"; }
GOTOOL() { kubectl -n "${NS}" exec -c go toolbox -- /work/etcdtenant "$@"; }
now() { date +%s.%N; }

kubectl -n "${NS}" create configmap tools-src --from-file=tenant_tool.py="${HERE}/tools/tenant_tool.py" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "${NS}" create configmap etcdtenant-src \
  --from-file=main.go="${HERE}/tools/etcdtenant/main.go" \
  --from-file=go.mod="${HERE}/tools/etcdtenant/go.mod" \
  --from-file=go.sum="${HERE}/tools/etcdtenant/go.sum" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null

if ! kubectl -n "${NS}" get pod toolbox >/dev/null 2>&1; then
  kubectl apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: toolbox
  namespace: ${NS}
spec:
  restartPolicy: Never
  nodeSelector: {kubernetes.io/hostname: lab-node6}
  containers:
    - name: py
      image: python:3.12-slim
      command: ["sleep", "7200"]
      resources:
        requests: {cpu: 100m, memory: 128Mi}
        limits: {cpu: "1", memory: 512Mi}
      volumeMounts:
        - {name: tools, mountPath: /tools}
        - {name: auth, mountPath: /auth, readOnly: true}
        - {name: work, mountPath: /work}
    - name: go
      image: golang:1.26-bookworm
      command: ["sleep", "7200"]
      env:
        - {name: HOME, value: /tmp}
        - {name: GOCACHE, value: /tmp/gocache}
        - {name: GOPATH, value: /tmp/go}
      resources:
        requests: {cpu: 200m, memory: 256Mi}
        limits: {cpu: "2", memory: 1Gi}
      volumeMounts:
        - {name: gosrc, mountPath: /gosrc, readOnly: true}
        - {name: certs, mountPath: /certs, readOnly: true}
        - {name: work, mountPath: /work}
  volumes:
    - name: tools
      configMap: {name: tools-src}
    - name: gosrc
      configMap: {name: etcdtenant-src}
    - name: certs
      secret: {secretName: etcd-pool-certs}
    - name: auth
      secret:
        secretName: tenant-auth
        items:
          - {key: token, path: token}
    - name: work
      emptyDir: {}
EOF
  kubectl -n "${NS}" wait --for=condition=Ready pod/toolbox --timeout=300s >/dev/null
fi

echo "== 0/5 build the etcd tool inside the toolbox"
kubectl -n "${NS}" exec -c go toolbox -- sh -c 'mkdir -p /tmp/src && cp /gosrc/* /tmp/src/ && cd /tmp/src && GOFLAGS=-mod=mod go build -o /work/etcdtenant .' 2>&1 | tail -3
echo "   built"

echo "== 1/5 seed tenant ${T} and neighbour ${NB} with ${COUNT} ConfigMaps each"
PYTOOL seed "${T}" "${COUNT}"
PYTOOL seed "${NB}" "${COUNT}"
BEFORE_T="$(PYTOOL digest "${T}")"; BEFORE_NB="$(PYTOOL digest "${NB}")"
echo "   ${BEFORE_T}"; echo "   ${BEFORE_NB}"

echo "== 2/5 back up ONLY tenant ${T}'s key range"
B0=$(now)
GOTOOL dump "${T}" "/work/tenant-${T}.json" | sed 's/^/   /'
B1=$(now)

echo "== 3/5 disaster: delete tenant ${T}'s ConfigMaps"
PYTOOL disaster "${T}" | sed 's/^/   /'
echo "   after: $(PYTOOL digest "${T}")"

echo "== 4/5 restore: stop tenant ${T}'s apiserver, replace its key range, start it"
D0=$(now)
kubectl -n "${NS}" scale "deploy/tenant-${T}" --replicas=0 >/dev/null
kubectl -n "${NS}" wait --for=delete pod -l "app=tenant-api,tenant=${T}" --timeout=120s >/dev/null 2>&1 || true
GOTOOL restore "${T}" "/work/tenant-${T}.json" | sed 's/^/   /'
kubectl -n "${NS}" scale "deploy/tenant-${T}" --replicas=1 >/dev/null
kubectl -n "${NS}" wait --for=condition=Available "deploy/tenant-${T}" --timeout=300s >/dev/null
D1=$(now)

echo "== 5/5 verify"
AFTER_T="$(PYTOOL digest "${T}")"; AFTER_NB="$(PYTOOL digest "${NB}")"
echo "   tenant ${T}: ${AFTER_T}"; echo "   neighbour ${NB}: ${AFTER_NB}"
[[ "${AFTER_T}" == "${BEFORE_T}" ]] && echo "   RESULT: tenant ${T} restored exactly (count and content digest match)" || echo "   RESULT: tenant ${T} DIFFERS from the original"
[[ "${AFTER_NB}" == "${BEFORE_NB}" ]] && echo "   RESULT: neighbour ${NB} untouched" || echo "   RESULT: neighbour ${NB} CHANGED"
python3 -I - "${B0}" "${B1}" "${D0}" "${D1}" <<'PY'
import sys
b0, b1, d0, d1 = map(float, sys.argv[1:])
print("   timing: backup of one tenant %.1f s; tenant down for %.0f s (stop, replace range, start, ready)" % (b1 - b0, d1 - d0))
PY
