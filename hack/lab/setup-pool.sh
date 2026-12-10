#!/usr/bin/env bash
# Create a three-member, mutually authenticated etcd pool in the lab cluster and register it as a
# VirtualizedControlPlaneDataStore, as an operator would (docs/datastore-pools.md).
# Never schedules on lab-node7. Idempotent for the namespace and objects; PKI is regenerated only if the
# certificate Secret is missing. Usage: hack/lab/setup-pool.sh [pool-name]   (needs the CRDs installed)
set -euo pipefail
POOL="${1:-lab-pool}"
NS="${POOL}-etcd"
MGR_NS="${ARCOLOGY_NAMESPACE:-arcology-system}"
W="$(mktemp -d)"; trap 'rm -rf "$W"' EXIT

kubectl create ns "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
if ! kubectl -n "$NS" get secret etcd-pool-certs >/dev/null 2>&1; then
  echo "== generating the pool PKI"
  cd "$W"
  openssl ecparam -name prime256v1 -genkey -noout -out ca.key
  openssl req -x509 -new -key ca.key -sha256 -days 90 -subj "/CN=${POOL}-ca" -out ca.crt
  issue() { openssl ecparam -name prime256v1 -genkey -noout -out "$1.key"; openssl req -new -key "$1.key" -subj "/CN=$2" -out "$1.csr"
            printf '%s\n' "$3" > "$1.ext"; openssl x509 -req -in "$1.csr" -CA ca.crt -CAkey ca.key -CAcreateserial -days 90 -sha256 -extfile "$1.ext" -out "$1.crt" 2>/dev/null; }
  issue server etcd-pool "subjectAltName=DNS:*.etcd-pool.${NS}.svc,DNS:etcd-pool.${NS}.svc,DNS:localhost,IP:127.0.0.1
extendedKeyUsage=serverAuth,clientAuth"
  issue root root "extendedKeyUsage=clientAuth"
  kubectl -n "$NS" create secret generic etcd-pool-certs --from-file=ca.crt --from-file=server.crt --from-file=server.key --from-file=root.crt --from-file=root.key >/dev/null
  kubectl -n "$NS" create secret generic etcd-pool-ca-key --from-file=ca.key >/dev/null
fi

# POOL_ANTI_AFFINITY=none lets the three members share one node (a single-node environment such as the nested one, E3).
ANTI_AFFINITY_BLOCK="        podAntiAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            - labelSelector: {matchLabels: {app: etcd-pool}}
              topologyKey: kubernetes.io/hostname
"
[[ "${POOL_ANTI_AFFINITY:-required}" == none ]] && ANTI_AFFINITY_BLOCK=""
echo "== etcd members"
kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Service
metadata: {name: etcd-pool, namespace: ${NS}}
spec:
  clusterIP: None
  publishNotReadyAddresses: true
  selector: {app: etcd-pool}
  ports: [{name: client, port: 2379}, {name: peer, port: 2380}, {name: metrics, port: 2381}]
---
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: etcd, namespace: ${NS}}
spec:
  serviceName: etcd-pool
  replicas: 3
  podManagementPolicy: Parallel
  selector: {matchLabels: {app: etcd-pool}}
  template:
    metadata: {labels: {app: etcd-pool}}
    spec:
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
              - matchExpressions:
                  - {key: kubernetes.io/hostname, operator: NotIn, values: [lab-node7]}
${ANTI_AFFINITY_BLOCK}      containers:
        - name: etcd
          image: quay.io/coreos/etcd:v3.6.17
          command: ["/usr/local/bin/etcd"]
          args:
            - --name=\$(POD_NAME)
            - --data-dir=/var/lib/etcd/data
            - --listen-client-urls=https://0.0.0.0:2379
            - --advertise-client-urls=https://\$(POD_NAME).etcd-pool.${NS}.svc:2379
            - --listen-peer-urls=https://0.0.0.0:2380
            - --initial-advertise-peer-urls=https://\$(POD_NAME).etcd-pool.${NS}.svc:2380
            - --initial-cluster=etcd-0=https://etcd-0.etcd-pool.${NS}.svc:2380,etcd-1=https://etcd-1.etcd-pool.${NS}.svc:2380,etcd-2=https://etcd-2.etcd-pool.${NS}.svc:2380
            - --initial-cluster-state=new
            - --initial-cluster-token=${POOL}
            - --listen-metrics-urls=http://0.0.0.0:2381
            - --client-cert-auth=true
            - --trusted-ca-file=/certs/ca.crt
            - --cert-file=/certs/server.crt
            - --key-file=/certs/server.key
            - --peer-client-cert-auth=true
            - --peer-trusted-ca-file=/certs/ca.crt
            - --peer-cert-file=/certs/server.crt
            - --peer-key-file=/certs/server.key
            - --quota-backend-bytes=2147483648
          env: [{name: POD_NAME, valueFrom: {fieldRef: {fieldPath: metadata.name}}}]
          ports: [{name: client, containerPort: 2379}, {name: peer, containerPort: 2380}, {name: metrics, containerPort: 2381}]
          readinessProbe: {httpGet: {path: /readyz, port: 2381}, periodSeconds: 5, failureThreshold: 3}
          livenessProbe: {httpGet: {path: /livez, port: 2381}, initialDelaySeconds: 15, periodSeconds: 10, failureThreshold: 6}
          resources: {requests: {cpu: 100m, memory: 256Mi}}
          volumeMounts: [{name: data, mountPath: /var/lib/etcd}, {name: certs, mountPath: /certs, readOnly: true}]
      volumes: [{name: certs, secret: {secretName: etcd-pool-certs}}]
  volumeClaimTemplates:
    - metadata: {name: data}
      spec: {accessModes: [ReadWriteOnce], storageClassName: local-path, resources: {requests: {storage: 5Gi}}}
YAML
kubectl -n "$NS" rollout status statefulset/etcd --timeout=300s

CTL=(etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key)
if ! kubectl -n "$NS" exec etcd-0 -- "${CTL[@]}" auth status 2>/dev/null | grep -q "Authentication Status: true"; then
  echo "== enabling authentication"
  kubectl -n "$NS" exec etcd-0 -- "${CTL[@]}" user add root --no-password >/dev/null 2>&1 || true
  kubectl -n "$NS" exec etcd-0 -- "${CTL[@]}" role add root >/dev/null 2>&1 || true
  kubectl -n "$NS" exec etcd-0 -- "${CTL[@]}" user grant-role root root >/dev/null
  kubectl -n "$NS" exec etcd-0 -- "${CTL[@]}" auth enable
fi
kubectl -n "$NS" exec etcd-0 -- "${CTL[@]}" endpoint health --cluster

echo "== registering the pool ${POOL}"
kubectl create ns "$MGR_NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$MGR_NS" create secret generic "${POOL}-credentials" \
  --from-literal=ca.crt="$(kubectl -n "$NS" get secret etcd-pool-certs -o jsonpath='{.data.ca\.crt}' | base64 -d)" \
  --from-literal=ca.key="$(kubectl -n "$NS" get secret etcd-pool-ca-key -o jsonpath='{.data.ca\.key}' | base64 -d)" \
  --from-literal=root.crt="$(kubectl -n "$NS" get secret etcd-pool-certs -o jsonpath='{.data.root\.crt}' | base64 -d)" \
  --from-literal=root.key="$(kubectl -n "$NS" get secret etcd-pool-certs -o jsonpath='{.data.root\.key}' | base64 -d)" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlaneDataStore
metadata: {name: ${POOL}}
spec:
  type: Etcd
  maxTenants: 10
  sizeLimitBytes: 2147483648
  endpoints:
    - https://etcd-0.etcd-pool.${NS}.svc:2379
    - https://etcd-1.etcd-pool.${NS}.svc:2379
    - https://etcd-2.etcd-pool.${NS}.svc:2379
  credentialsSecretRef: {name: ${POOL}-credentials, namespace: ${MGR_NS}}
YAML
echo "pool ${POOL} registered; the controller will report Ready when it can reach it"
