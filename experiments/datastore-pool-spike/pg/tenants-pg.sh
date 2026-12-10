#!/usr/bin/env bash
# Tenant side of the Postgres-under-kine pool: N tenant apiservers, each with a kine sidecar.
#
# For tenants 1..N it
#   1. creates a Postgres role and database tenant_<i>, with access revoked from everyone else,
#   2. starts one pod per tenant: kube-apiserver plus a kine sidecar that serves the etcd API on
#      127.0.0.1:2379 and stores everything in that tenant's own database,
#   3. exposes each on a ClusterIP service tenant-<i>:6443 in namespace spike-pg.
# Tenants above N are removed. The apiserver flags match the etcd pool's, except for the datastore.
#
# Usage: pg/tenants-pg.sh <N>      (needs `kubectl apply -f pg/10-postgres.yaml` and the pg-admin secret)
set -euo pipefail

N="${1:?usage: pg/tenants-pg.sh <N>}"
NS=spike-pg
APISERVER_IMAGE="${APISERVER_IMAGE:-registry.k8s.io/kube-apiserver:v1.35.5}"
KINE_IMAGE="${KINE_IMAGE:-docker.io/rancher/kine:v0.14.14}"

psql_admin() { kubectl -n "${NS}" exec postgres-0 -- psql -U postgres -v ON_ERROR_STOP=1 -q "$@"; }

echo "== 0/4 admin password and shared secrets"
if ! kubectl -n "${NS}" get secret pg-admin >/dev/null 2>&1; then
  kubectl -n "${NS}" create secret generic pg-admin --from-literal=password="$(openssl rand -hex 16)" >/dev/null
  echo "   created pg-admin (re-apply pg/10-postgres.yaml so the server starts with it)"
fi
if ! kubectl -n "${NS}" get secret tenant-sa >/dev/null 2>&1; then
  TMP="$(mktemp -d)"
  openssl genrsa -out "${TMP}/sa.key" 2048 2>/dev/null
  openssl rsa -in "${TMP}/sa.key" -pubout -out "${TMP}/sa.pub" 2>/dev/null
  kubectl -n "${NS}" create secret generic tenant-sa --from-file=sa.key="${TMP}/sa.key" --from-file=sa.pub="${TMP}/sa.pub" >/dev/null
  rm -rf -- "${TMP:?}"
fi
if ! kubectl -n "${NS}" get secret tenant-auth >/dev/null 2>&1; then
  TOKEN="$(openssl rand -hex 16)"
  kubectl -n "${NS}" create secret generic tenant-auth \
    --from-literal=tokens.csv="${TOKEN},spike-admin,spike-admin,\"system:masters\"" \
    --from-literal=token="${TOKEN}" >/dev/null
fi

ADMIN_PW="$(kubectl -n "${NS}" get secret pg-admin -o jsonpath='{.data.password}' | base64 -d)"
tenant_pw() { printf '%s' "${ADMIN_PW}-tenant-$1" | sha256sum | cut -c1-24; }

echo "== 1/4 roles and databases for tenants 1..${N}"
for i in $(seq 1 "${N}"); do
  pw="$(tenant_pw "${i}")"
  psql_admin -c "DO \$\$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'tenant_${i}') THEN CREATE ROLE tenant_${i} LOGIN PASSWORD '${pw}'; END IF; END \$\$;" >/dev/null
  if ! psql_admin -tA -c "SELECT 1 FROM pg_database WHERE datname = 'tenant_${i}'" | grep -q 1; then
    psql_admin -c "CREATE DATABASE tenant_${i} OWNER tenant_${i}" >/dev/null
  fi
  psql_admin -c "REVOKE ALL ON DATABASE tenant_${i} FROM PUBLIC" >/dev/null
  kubectl -n "${NS}" create secret generic "kine-${i}" \
    --from-literal=endpoint="postgres://tenant_${i}:${pw}@postgres.${NS}.svc:5432/tenant_${i}?sslmode=disable" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
done

echo "== 2/4 tenant pods (apiserver + kine) 1..${N}"
render() {
  local i="$1"
  cat <<EOF
apiVersion: apps/v1
kind: Deployment
metadata:
  name: tenant-${i}
  namespace: ${NS}
  labels: {app: tenant-api, tenant: "${i}"}
spec:
  replicas: 1
  selector:
    matchLabels: {app: tenant-api, tenant: "${i}"}
  template:
    metadata:
      labels: {app: tenant-api, tenant: "${i}"}
    spec:
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
              - matchExpressions:
                  - {key: kubernetes.io/hostname, operator: In, values: [lab-node7, lab-node8, lab-node9]}
      topologySpreadConstraints:
        - maxSkew: 1
          topologyKey: kubernetes.io/hostname
          whenUnsatisfiable: ScheduleAnyway
          labelSelector:
            matchLabels: {app: tenant-api}
      containers:
        - name: kine
          image: ${KINE_IMAGE}
          args: ["--listen-address=127.0.0.1:2379"]
          env:
            - name: KINE_ENDPOINT
              valueFrom:
                secretKeyRef: {name: kine-${i}, key: endpoint}
          resources:
            requests: {cpu: 50m, memory: 64Mi}
            limits: {cpu: "1", memory: 512Mi}
        - name: kube-apiserver
          image: ${APISERVER_IMAGE}
          command: ["kube-apiserver"]
          args:
            - --etcd-servers=http://127.0.0.1:2379
            - --service-account-issuer=https://tenant-${i}.spike.invalid
            - --service-account-key-file=/sa/sa.pub
            - --service-account-signing-key-file=/sa/sa.key
            - --service-cluster-ip-range=10.96.0.0/16
            - --secure-port=6443
            - --cert-dir=/tmp/apiserver-certs
            - --anonymous-auth=true
            - --authorization-mode=RBAC
            - --token-auth-file=/auth/tokens.csv
          ports:
            - {name: https, containerPort: 6443}
          readinessProbe:
            httpGet: {path: /readyz, port: 6443, scheme: HTTPS}
            periodSeconds: 5
            failureThreshold: 6
          livenessProbe:
            httpGet: {path: /livez, port: 6443, scheme: HTTPS}
            initialDelaySeconds: 30
            periodSeconds: 10
            failureThreshold: 6
          resources:
            requests: {cpu: 100m, memory: 256Mi}
            limits: {cpu: "2", memory: 1536Mi}
          volumeMounts:
            - {name: sa, mountPath: /sa, readOnly: true}
            - {name: auth, mountPath: /auth, readOnly: true}
            - {name: certdir, mountPath: /tmp/apiserver-certs}
      volumes:
        - name: sa
          secret: {secretName: tenant-sa}
        - name: auth
          secret:
            secretName: tenant-auth
            items:
              - {key: tokens.csv, path: tokens.csv}
        - name: certdir
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: tenant-${i}
  namespace: ${NS}
spec:
  selector: {app: tenant-api, tenant: "${i}"}
  ports:
    - {name: https, port: 6443, targetPort: 6443}
EOF
}

for i in $(seq 1 "${N}"); do render "${i}"; echo "---"; done | kubectl apply -f - >/dev/null

echo "== 3/4 remove tenants above ${N}"
for dep in $(kubectl -n "${NS}" get deploy -l app=tenant-api -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}'); do
  idx="${dep#tenant-}"
  if (( idx > N )); then
    kubectl -n "${NS}" delete deploy "${dep}" svc "${dep}" --ignore-not-found >/dev/null
  fi
done

echo "== 4/4 wait"
kubectl -n "${NS}" wait --for=condition=Available deploy -l app=tenant-api --timeout=400s >/dev/null
echo "   ready: $(kubectl -n "${NS}" get deploy -l app=tenant-api --no-headers | awk '$2 ~ /^1\/1/' | wc -l) of ${N} tenant pods"
kubectl -n "${NS}" get pods -l app=tenant-api -o wide --no-headers | awk '{print "   "$1, $2, $3, "node="$7}' | head -30
