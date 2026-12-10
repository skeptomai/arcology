#!/usr/bin/env bash
# L5 KWOK scenario for M10: 50 simulated nodes register in a tenant, a Deployment of 200 pods is scheduled and reaches Running
# (the tenant's own scheduler and controller-manager do the work), and service-account token issuance and RBAC work.
# KWOK runs as a pod in the lab (image registry.k8s.io/kwok/kwok, manifests pinned in hack/lab/kwok/) holding the tenant's admin
# kubeconfig; nothing is installed on the nodes. Tenant access from here is a kubectl port-forward. Never uses lab-node7.
# Usage: hack/lab/kwok.sh [runs]
set -uo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/backend.sh"
HERE="$(cd "$(dirname "$0")" && pwd)"
NS="${NS:-lab-kwok}"; CP=kw; POOL="${POOL:-lab-pool}"; VERSION="${VERSION:-v1.35.5}"; NODES="${NODES:-50}"; PODS="${PODS:-200}"
LPORT="${LPORT:-26444}"; RUNS="${1:-1}"
OUT="$HERE/results/kwok-$(date +%Y%m%d-%H%M%S).txt"; mkdir -p "$HERE/results"
PASS=0; FAIL=0; PF=""
say() { echo "$@" | tee -a "$OUT"; }
ok()  { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
T() { kubectl --kubeconfig "$KC" --insecure-skip-tls-verify --request-timeout=30s "$@"; }
wait_for() { local t=$1; shift; local end=$(( $(date +%s) + t )); until "$@" >/dev/null 2>&1; do [ "$(date +%s)" -ge "$end" ] && return 1; sleep 3; done; }
stop_pf() { [ -n "$PF" ] && kill "$PF" 2>/dev/null; PF=""; }
trap 'stop_pf; rm -f "${KC:-/nonexistent}"' EXIT

run_once() {
  say; say "===== run $1 of $RUNS ($(date -Is))"
  stop_pf; kubectl delete ns $NS --ignore-not-found --wait=true --timeout=300s >/dev/null 2>&1
  kubectl create ns $NS >/dev/null
  kubectl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $CP, namespace: $NS}
spec:
  version: $VERSION
  replicas: 1
  virtualization: $(virt_block)
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
  kubectl -n $NS wait --for=condition=Available vcp/$CP --timeout=400s >/dev/null 2>&1 && ok "control plane Available" || { bad "control plane Available"; return; }
  KC="$(mktemp)"; kubectl -n $NS get secret $CP-kubeconfig -o jsonpath='{.data.value}' | base64 -d \
    | sed "s#https://$CP-apiserver.$NS.svc:6443#https://127.0.0.1:$LPORT#" > "$KC"
  kubectl -n $NS port-forward svc/$CP-apiserver $LPORT:6443 >/dev/null 2>&1 & PF=$!
  wait_for 30 T get --raw /readyz && ok "tenant reachable through the port-forward" || { bad "tenant reachable"; return; }

  # KWOK: the CRDs and the fast stages go into the tenant; the controller runs in the lab with the tenant kubeconfig
  python3 - "$HERE/kwok/kwok.yaml" > "$KC.crds" <<'PY'
import sys
docs=open(sys.argv[1]).read().split("\n---\n")
print("\n---\n".join(d for d in docs if "kind: CustomResourceDefinition" in d))
PY
  T apply --server-side -f "$KC.crds" >/dev/null && T apply -f "$HERE/kwok/stage-fast.yaml" >/dev/null && ok "KWOK CRDs and stages applied in the tenant" || bad "KWOK CRDs and stages"
  rm -f "$KC.crds"
  # the controller's own configuration (it must enable the Stage CRDs), taken from the pinned release manifest
  python3 - "$HERE/kwok/kwok.yaml" > "$KC.cfg" <<'PY'
import sys, re
doc=[d for d in open(sys.argv[1]).read().split("\n---\n") if "kind: ConfigMap" in d and "KwokConfiguration" in d][0]
body=doc.split("kwok.yaml: |\n",1)[1].split("\nkind: ConfigMap",1)[0]
print("\n".join(l[4:] if l.startswith("    ") else l for l in body.splitlines()))
PY
  kubectl -n $NS create configmap kwok-config --from-file=kwok.yaml="$KC.cfg" >/dev/null; rm -f "$KC.cfg"
  kubectl -n $NS create secret generic kwok-kubeconfig --from-file=kubeconfig=<(kubectl -n $NS get secret $CP-kubeconfig -o jsonpath='{.data.value}' | base64 -d) >/dev/null
  kubectl apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: kwok, namespace: $NS}
spec:
  replicas: 1
  selector: {matchLabels: {app: kwok}}
  template:
    metadata: {labels: {app: kwok}}
    spec:
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
              - matchExpressions: [{key: kubernetes.io/hostname, operator: NotIn, values: [lab-node7]}]
      containers:
        - name: kwok
          image: registry.k8s.io/kwok/kwok:v0.8.0
          args: ["--config=/root/.kwok/kwok.yaml", "--kubeconfig=/k/kubeconfig", "--node-ip=10.0.0.1"]
          volumeMounts: [{name: k, mountPath: /k, readOnly: true}, {name: c, mountPath: /root/.kwok, readOnly: true}]
          resources: {requests: {cpu: 50m, memory: 64Mi}}
      volumes: [{name: k, secret: {secretName: kwok-kubeconfig}}, {name: c, configMap: {name: kwok-config}}]
YAML
  kubectl -n $NS rollout status deploy/kwok --timeout=180s >/dev/null 2>&1 && ok "KWOK controller running in the lab" || bad "KWOK controller running"

  # nodes
  start=$(date +%s)
  for i in $(seq 1 "$NODES"); do cat <<YAML
apiVersion: v1
kind: Node
metadata:
  name: kwok-node-$i
  annotations: {kwok.x-k8s.io/node: fake, node.alpha.kubernetes.io/ttl: "0"}
  labels: {type: kwok, kubernetes.io/hostname: kwok-node-$i, kubernetes.io/os: linux, kubernetes.io/arch: amd64}
spec:
  taints: [{key: kwok.x-k8s.io/node, value: fake, effect: NoSchedule}]
status:
  allocatable: {cpu: "32", memory: 256Gi, pods: "110"}
  capacity: {cpu: "32", memory: 256Gi, pods: "110"}
  nodeInfo: {architecture: amd64, kubeletVersion: kwok-v0.8.0, operatingSystem: linux, osImage: kwok, kernelVersion: kwok, containerRuntimeVersion: kwok://0, kubeProxyVersion: kwok-v0.8.0}
---
YAML
  done | T apply -f - >/dev/null
  nodes_ready() { [ "$(T get nodes -l type=kwok --no-headers 2>/dev/null | grep -c ' Ready')" -ge "$NODES" ]; }
  wait_for 240 nodes_ready && ok "$NODES simulated nodes registered and Ready in $(( $(date +%s) - start )) s" || bad "$NODES nodes Ready" "$(T get nodes -l type=kwok --no-headers 2>&1 | grep -c ' Ready')"

  # workload: 200 pods through the tenant's own scheduler and controller-manager
  start=$(date +%s)
  T create ns kwok-load >/dev/null
  T apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: load, namespace: kwok-load}
spec:
  replicas: $PODS
  selector: {matchLabels: {app: load}}
  template:
    metadata: {labels: {app: load}}
    spec:
      nodeSelector: {type: kwok}
      tolerations: [{key: kwok.x-k8s.io/node, operator: Exists, effect: NoSchedule}]
      containers: [{name: c, image: fake}]
YAML
  pods_running() { [ "$(T -n kwok-load get pods --no-headers 2>/dev/null | grep -c ' Running')" -ge "$PODS" ]; }
  wait_for 300 pods_running && ok "$PODS pods scheduled and Running in $(( $(date +%s) - start )) s" || bad "$PODS pods Running" "$(T -n kwok-load get pods --no-headers 2>&1 | awk '{print $3}' | sort | uniq -c | tr '\n' ' ')"
  used=$(T -n kwok-load get pods -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | sort -u | wc -l)
  [ "$used" -ge $(( NODES / 2 )) ] && ok "pods spread across $used nodes" || bad "pods spread" "$used nodes"

  # service-account tokens and RBAC
  T -n kwok-load create sa probe >/dev/null
  tok=$(T -n kwok-load create token probe 2>/dev/null)
  [ -n "$tok" ] && ok "service-account token issued (TokenRequest)" || bad "token issuance"
  who=$(kubectl --server "https://127.0.0.1:$LPORT" --insecure-skip-tls-verify --token "$tok" auth whoami -o jsonpath='{.status.userInfo.username}' 2>/dev/null)
  [ "$who" = "system:serviceaccount:kwok-load:probe" ] && ok "the token authenticates as the service account" || bad "token authenticates" "$who"
  deny=$(T --as=system:serviceaccount:kwok-load:probe auth can-i list pods -n kwok-load 2>/dev/null)
  T -n kwok-load create role pod-reader --verb=list --resource=pods >/dev/null; T -n kwok-load create rolebinding probe-reads --role=pod-reader --serviceaccount=kwok-load:probe >/dev/null
  allow=$(T --as=system:serviceaccount:kwok-load:probe auth can-i list pods -n kwok-load 2>/dev/null)
  [ "$deny" = no ] && [ "$allow" = yes ] && ok "RBAC: denied before the RoleBinding, allowed after" || bad "RBAC" "before=$deny after=$allow"
  other=$(T --as=system:serviceaccount:kwok-load:probe auth can-i list pods -n default 2>/dev/null)
  [ "$other" = no ] && ok "RBAC: the grant does not leak to another namespace" || bad "RBAC scoped" "$other"

  stop_pf
  kubectl delete vcp -n $NS $CP --wait=true --timeout=240s >/dev/null 2>&1
  kubectl delete ns $NS --wait=true --timeout=240s >/dev/null 2>&1 && ok "cleanup: namespace removed" || bad "cleanup"
}
say "L5 KWOK suite, $(date -Is), nodes=$NODES pods=$PODS"
for i in $(seq 1 "$RUNS"); do run_once "$i"; done
say; say "== summary: $PASS passed, $FAIL failed (log: results/$(basename "$OUT"))"
[ "$FAIL" -eq 0 ]
