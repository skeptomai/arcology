#!/usr/bin/env bash
# Per-tenant backup and restore drill on the POSTGRES pool (the counterpart of backup-drill-etcd.sh).
#
#   1. seed tenant T and neighbour T+1 with known ConfigMaps, and record their content digests
#   2. back up tenant T's database with pg_dump (custom format)
#   3. disaster: delete all of tenant T's ConfigMaps through its API
#   4. stop tenant T's pod (apiserver + kine), drop and recreate its database, pg_restore, start it again
#   5. verify tenant T's digest matches the original, and the neighbour's digest never changed
#
# Usage: pg/backup-drill-pg.sh [tenant=4] [count=200]
set -euo pipefail

T="${1:-4}"
COUNT="${2:-200}"
NB=$((T + 1))
NS=spike-pg
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PYTOOL() { kubectl -n "${NS}" exec -c py toolbox -- env TENANT_NS="${NS}" python3 /tools/tenant_tool.py "$@"; }
PSQL() { kubectl -n "${NS}" exec postgres-0 -- psql -U postgres -v ON_ERROR_STOP=1 -q "$@"; }
now() { date +%s.%N; }

kubectl -n "${NS}" create configmap tools-src --from-file=tenant_tool.py="${HERE}/tools/tenant_tool.py" \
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
  volumes:
    - name: tools
      configMap: {name: tools-src}
    - name: auth
      secret:
        secretName: tenant-auth
        items:
          - {key: token, path: token}
EOF
  kubectl -n "${NS}" wait --for=condition=Ready pod/toolbox --timeout=300s >/dev/null
fi

echo "== 1/5 seed tenant ${T} and neighbour ${NB} with ${COUNT} ConfigMaps each"
PYTOOL seed "${T}" "${COUNT}"
PYTOOL seed "${NB}" "${COUNT}"
BEFORE_T="$(PYTOOL digest "${T}")"; BEFORE_NB="$(PYTOOL digest "${NB}")"
echo "   ${BEFORE_T}"; echo "   ${BEFORE_NB}"

echo "== 2/5 back up tenant ${T}'s database with pg_dump"
B0=$(now)
kubectl -n "${NS}" exec postgres-0 -- sh -c "pg_dump -U postgres -Fc -f /tmp/tenant_${T}.dump tenant_${T} && ls -l /tmp/tenant_${T}.dump | awk '{printf \"   dump file: %.1f KB\n\", \$5/1024}'"
B1=$(now)

echo "== 3/5 disaster: delete tenant ${T}'s ConfigMaps"
PYTOOL disaster "${T}" | sed 's/^/   /'
echo "   after: $(PYTOOL digest "${T}")"

echo "== 4/5 restore: stop tenant ${T}'s pod, recreate its database from the dump, start it"
D0=$(now)
kubectl -n "${NS}" scale "deploy/tenant-${T}" --replicas=0 >/dev/null
kubectl -n "${NS}" wait --for=delete pod -l "app=tenant-api,tenant=${T}" --timeout=120s >/dev/null 2>&1 || true
PSQL -c "drop database tenant_${T} with (force)"
PSQL -c "create database tenant_${T} owner tenant_${T}"
kubectl -n "${NS}" exec postgres-0 -- pg_restore -U postgres -d "tenant_${T}" --no-owner --role="tenant_${T}" "/tmp/tenant_${T}.dump"
PSQL -c "revoke all on database tenant_${T} from public"
echo "   database recreated and restored"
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
print("   timing: backup of one tenant %.1f s; tenant down for %.0f s (stop, drop, restore, start, ready)" % (b1 - b0, d1 - d0))
PY
