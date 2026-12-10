#!/usr/bin/env bash
# Step 3 of the datastore pool spike: N tenant kube-apiservers on the shared etcd pool.
#
# For tenants 1..N it
#   1. creates an etcd user and a role limited to the key prefix /tenant-<i>/ (certificate CN -> user),
#   2. starts one real kube-apiserver (registry.k8s.io/kube-apiserver) per tenant, which authenticates
#      to etcd with that tenant's client certificate and stores its data under /tenant-<i>/registry,
#   3. exposes each on a ClusterIP service tenant-<i>:6443.
# Tenants above N are removed, so one command moves the sweep from N=1 to N=5 to N=10.
#
# The tenant apiservers use the RBAC authorizer with anonymous access (so the health probes work) and one
# static admin token (secret tenant-auth) for the load generator. They are throwaway, exist only to put a
# realistic Kubernetes API workload on the datastore, and are reachable only inside the cluster.
#
# Usage: tenants.sh <N>        (needs setup-step1.sh to have run with at least N tenants)
set -euo pipefail

N="${1:?usage: tenants.sh <N>}"
NS=spike-dspool
APISERVER_IMAGE="${APISERVER_IMAGE:-registry.k8s.io/kube-apiserver:v1.35.5}"
ETCD_SERVERS="https://etcd-0.etcd-pool.${NS}.svc:2379,https://etcd-1.etcd-pool.${NS}.svc:2379,https://etcd-2.etcd-pool.${NS}.svc:2379"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BASE=(etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key)

root() { kubectl -n "${NS}" exec etcd-0 -- "${BASE[@]}" "$@" 2>&1 | grep -v '"level":"warn"' || true; }

echo "== 1/3 etcd users and prefix roles for tenants 1..${N}"
root user add root --no-password >/dev/null
for i in $(seq 1 "${N}"); do
  root user add "tenant-${i}" --no-password >/dev/null
  root role add "tenant-${i}" >/dev/null
  root role grant-permission "tenant-${i}" --prefix=true readwrite "/tenant-${i}/" >/dev/null
  root user grant-role "tenant-${i}" "tenant-${i}" >/dev/null
done
root auth enable >/dev/null
echo "   auth: $(root auth status | head -1)"

echo "== 2/3 service-account key (shared by the throwaway tenants)"
if ! kubectl -n "${NS}" get secret tenant-sa >/dev/null 2>&1; then
  TMP="$(mktemp -d)"
  openssl genrsa -out "${TMP}/sa.key" 2048 2>/dev/null
  openssl rsa -in "${TMP}/sa.key" -pubout -out "${TMP}/sa.pub" 2>/dev/null
  kubectl -n "${NS}" create secret generic tenant-sa --from-file=sa.key="${TMP}/sa.key" --from-file=sa.pub="${TMP}/sa.pub" >/dev/null
  rm -rf -- "${TMP:?}"
fi

echo "== token for the load generator (secret tenant-auth)"
if ! kubectl -n "${NS}" get secret tenant-auth >/dev/null 2>&1; then
  TOKEN="$(openssl rand -hex 16)"
  kubectl -n "${NS}" create secret generic tenant-auth \
    --from-literal=tokens.csv="${TOKEN},spike-admin,spike-admin,\"system:masters\"" \
    --from-literal=token="${TOKEN}" >/dev/null
fi

echo "== 3/3 tenant apiservers 1..${N}"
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
        - name: kube-apiserver
          image: ${APISERVER_IMAGE}
          command: ["kube-apiserver"]
          args:
            - --etcd-servers=${ETCD_SERVERS}
            - --etcd-cafile=/etcd/ca.crt
            - --etcd-certfile=/etcd/tenant.crt
            - --etcd-keyfile=/etcd/tenant.key
            - --etcd-prefix=/tenant-${i}/registry
            # The apiserver keeps its compaction bookkeeping key (compact_rev_key) at the ROOT of the
            # keyspace, outside --etcd-prefix, so a prefix-limited role denies it (measured in M1) and
            # tenants would collide on it anyway. Turn its compactor off; the pool compacts centrally.
            - --etcd-compaction-interval=0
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
            - {name: etcd, mountPath: /etcd, readOnly: true}
            - {name: sa, mountPath: /sa, readOnly: true}
            - {name: auth, mountPath: /auth, readOnly: true}
            - {name: certdir, mountPath: /tmp/apiserver-certs}
      volumes:
        - name: etcd
          secret:
            secretName: etcd-pool-certs
            items:
              - {key: ca.crt, path: ca.crt}
              - {key: tenant-${i}.crt, path: tenant.crt}
              - {key: tenant-${i}.key, path: tenant.key}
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

# Remove tenants above N.
for dep in $(kubectl -n "${NS}" get deploy -l app=tenant-api -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}'); do
  idx="${dep#tenant-}"
  if (( idx > N )); then
    kubectl -n "${NS}" delete deploy "${dep}" svc "${dep}" --ignore-not-found >/dev/null
  fi
done

kubectl -n "${NS}" rollout status deploy -l app=tenant-api --timeout=400s 2>&1 | tail -1 || true
kubectl -n "${NS}" wait --for=condition=Available deploy -l app=tenant-api --timeout=400s >/dev/null
echo "   ready: $(kubectl -n "${NS}" get deploy -l app=tenant-api --no-headers | awk '$2 ~ /^1\/1/' | wc -l) of ${N} tenant apiservers"
kubectl -n "${NS}" get pods -l app=tenant-api -o wide --no-headers | awk '{print "   "$1, $3, "node="$7}' | head -30
