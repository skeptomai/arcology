#!/usr/bin/env bash
# D2 endpoint experiment: 20 TLS backends behind ONE address through an SNI router with TLS
# passthrough. Everything lives in the namespace arcology-d2-test and is removed by teardown.sh.
# Run from a machine with kubectl access to the lab cluster. Never schedules on lab-node7 (cordoned).
set -euo pipefail
cd "$(dirname "$0")"
NS=arcology-d2-test
N=${N:-20}
LB_IP=${LB_IP:-198.51.100.249}
W=$(mktemp -d)
trap 'rm -rf "$W"' EXIT
K="kubectl -n $NS"

echo "== certificates"
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$W/ca.key" -out "$W/ca.crt" -subj "/CN=d2-ca" -days 2 2>/dev/null
mk() { # mk <name> <eku>
  openssl req -newkey rsa:2048 -nodes -keyout "$W/$1.key" -out "$W/$1.csr" -subj "/CN=$1" 2>/dev/null
  printf 'subjectAltName=DNS:%s\nextendedKeyUsage=%s\n' "$1" "$2" > "$W/$1.ext"
  openssl x509 -req -in "$W/$1.csr" -CA "$W/ca.crt" -CAkey "$W/ca.key" -CAcreateserial -out "$W/$1.crt" -days 2 -extfile "$W/$1.ext" 2>/dev/null
}
for i in $(seq 1 "$N"); do mk "cp-$i.d2.test" serverAuth; done
mk client clientAuth
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$W/other.key" -out "$W/other.crt" -subj "/CN=other-ca" -days 2 2>/dev/null

echo "== namespace, backends, router"
kubectl create ns $NS --dry-run=client -o yaml | kubectl apply -f - >/dev/null
$K create secret generic ca --from-file=ca.crt="$W/ca.crt" --dry-run=client -o yaml | $K apply -f - >/dev/null
$K create secret generic client-certs --from-file=ca.crt="$W/ca.crt" --from-file=client.crt="$W/client.crt" --from-file=client.key="$W/client.key" --dry-run=client -o yaml | $K apply -f - >/dev/null
$K apply -f - >/dev/null <<'X'
apiVersion: v1
kind: ConfigMap
metadata: {name: nginx-conf}
data:
  default.conf: |
    server {
      listen 8443 ssl;
      ssl_certificate /tls/tls.crt;
      ssl_certificate_key /tls/tls.key;
      ssl_client_certificate /ca/ca.crt;
      ssl_verify_client on;
      location / { return 200 "$ssl_server_name\n"; }
    }
X
{
  echo "tcp:"; echo "  routers:"
  for i in $(seq 1 "$N"); do
    printf '    cp-%s:\n      entryPoints: [websecure]\n      rule: "HostSNI(`cp-%s.d2.test`)"\n      service: cp-%s\n      tls: {passthrough: true}\n' "$i" "$i" "$i"
  done
  echo "  services:"
  for i in $(seq 1 "$N"); do
    printf '    cp-%s:\n      loadBalancer:\n        servers:\n          - address: "cp-%s.%s.svc.cluster.local:8443"\n' "$i" "$i" "$NS"
  done
} > "$W/dynamic.yaml"
$K create configmap router-dynamic --from-file=dynamic.yaml="$W/dynamic.yaml" --dry-run=client -o yaml | $K apply -f - >/dev/null
$K create configmap client-script --from-file=client.py=client.py --dry-run=client -o yaml | $K apply -f - >/dev/null
for i in $(seq 1 "$N"); do
  $K create secret tls "tls-$i" --cert="$W/cp-$i.d2.test.crt" --key="$W/cp-$i.d2.test.key" --dry-run=client -o yaml | $K apply -f - >/dev/null
  $K apply -f - >/dev/null <<X
apiVersion: v1
kind: Pod
metadata: {name: cp-$i, labels: {app: cp-$i, d2: backend}}
spec:
  containers:
    - name: nginx
      image: public.ecr.aws/docker/library/nginx:alpine
      ports: [{containerPort: 8443}]
      resources: {requests: {cpu: 5m, memory: 16Mi}}
      volumeMounts:
        - {name: conf, mountPath: /etc/nginx/conf.d}
        - {name: tls, mountPath: /tls}
        - {name: ca, mountPath: /ca}
  volumes:
    - {name: conf, configMap: {name: nginx-conf}}
    - {name: tls, secret: {secretName: tls-$i}}
    - {name: ca, secret: {secretName: ca}}
---
apiVersion: v1
kind: Service
metadata: {name: cp-$i}
spec: {selector: {app: cp-$i}, ports: [{port: 8443, targetPort: 8443}]}
X
done
$K apply -f - >/dev/null <<X
apiVersion: apps/v1
kind: Deployment
metadata: {name: router}
spec:
  replicas: 1
  selector: {matchLabels: {app: router}}
  template:
    metadata: {labels: {app: router}}
    spec:
      containers:
        - name: traefik
          image: rancher/mirrored-library-traefik:3.6.13
          args: ["--entrypoints.websecure.address=:8443", "--providers.file.filename=/etc/traefik/dynamic.yaml", "--log.level=INFO"]
          ports: [{containerPort: 8443}]
          resources: {requests: {cpu: 20m, memory: 32Mi}}
          volumeMounts: [{name: dyn, mountPath: /etc/traefik}]
      volumes: [{name: dyn, configMap: {name: router-dynamic}}]
---
apiVersion: v1
kind: Service
metadata:
  name: router
  annotations: {metallb.universe.tf/loadBalancerIPs: "$LB_IP"}
spec: {type: LoadBalancer, selector: {app: router}, ports: [{port: 443, targetPort: 8443}]}
---
apiVersion: v1
kind: Pod
metadata: {name: client}
spec:
  containers:
    - name: client
      image: python:3.12-alpine
      command: ["sleep", "3600"]
      volumeMounts: [{name: certs, mountPath: /certs}, {name: script, mountPath: /s}]
  volumes: [{name: certs, secret: {secretName: client-certs}}, {name: script, configMap: {name: client-script}}]
X
echo "== waiting"
$K wait --for=condition=Ready pod -l d2=backend --timeout=300s >/dev/null
$K rollout status deploy/router --timeout=180s >/dev/null
$K wait --for=condition=Ready pod/client --timeout=180s >/dev/null
for _ in $(seq 1 60); do [ -n "$($K get svc router -o jsonpath='{.status.loadBalancer.ingress[0].ip}')" ] && break; sleep 2; done
echo "LB address assigned: $($K get svc router -o jsonpath='{.status.loadBalancer.ingress[0].ip}')"
ROUTER_CIP=$($K get svc router -o jsonpath='{.spec.clusterIP}')
cli() { $K exec client -- python /s/client.py "$@"; }
OUT=results/run-$(date +%Y%m%d-%H%M%S).jsonl
{
  echo "== reach via the one LoadBalancer address ($LB_IP:443)" >&2
  cli reach "$LB_IP" 443 "$N"
  echo "== wrong SNI / missing client certificate" >&2
  cli wrong "$LB_IP" 443
  echo "== latency: router via LB address, router via ClusterIP, backend direct" >&2
  cli latency "$LB_IP" 443
  cli latency "$ROUTER_CIP" 443
  cli latency "$($K get svc cp-1 -o jsonpath='{.spec.clusterIP}')" 8443
  echo "== kill backend cp-5; the others must keep working" >&2
  $K delete pod cp-5 --wait=true >/dev/null
  cli reach "$LB_IP" 443 "$N"
} | tee "$OUT"
$K get pod cp-5 >/dev/null 2>&1 || echo "(cp-5 deleted on purpose; teardown removes the namespace)"
echo "== router resources" >&2
$K top pod -l app=router 2>&1 | tee -a "$OUT.top" >&2 || true
echo "results: $OUT"
