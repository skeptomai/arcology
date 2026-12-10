#!/usr/bin/env bash
# L5 lab end to end, scenarios S1 to S4, parametrized by backend.
#   S1  apply a control plane; Available and controlPlaneInitialized become True (time recorded)
#   S2  the tenant API works with the admin credentials: /readyz, create a namespace and a ConfigMap, read it back
#   S3  two control planes side by side are isolated (A4)
#   S4  teardown leaves no orphans (objects, pool tenant count, etcd users and keys)
# Needs: the manager deployed, the lab pool registered and Ready (hack/lab/setup-pool.sh), kubectl access.
# Tenant calls run from a pod inside the cluster: kubectl port-forward is unreliable on Pelagos (pelagos#617).
# Usage: BACKEND=Plain RUNS=3 hack/lab/e2e.sh
set -uo pipefail
cd "$(dirname "$0")"
. ./backend.sh
RUNS="${RUNS:-1}"; POOL="${POOL:-lab-pool}"; VERSION="${VERSION:-v1.35.5}"
POOL_NS="${POOL}-etcd"; NSA=lab-e2e-a; NSB=lab-e2e-b
PASS=0; FAIL=0; RESULTS="results"; mkdir -p "$RESULTS"; LOG="$RESULTS/e2e-${BACKEND}-$(date +%Y%m%d-%H%M%S).txt"
say() { echo "$*" | tee -a "$LOG"; }
ok() { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
check() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then ok "$d"; else bad "$d"; fi; }
ctl() { kubectl --request-timeout=30s "$@"; }
# The pool also holds the long-lived tenants (cs-plain, cs-kata, cs-kubevirt): S4 compares with the state before this suite started, not with zero.
ETCDCTL=(etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key)
pool_tenants() { local n; n=$(ctl get virtualizedcontrolplanedatastore "$POOL" -o jsonpath='{.status.tenants}' 2>/dev/null); echo "${n:-0}"; }
etcd_keys() { ctl -n "$POOL_NS" exec etcd-0 -- "${ETCDCTL[@]}" get /tenants/ --prefix --keys-only 2>/dev/null | grep -c .; }
etcd_users() { ctl -n "$POOL_NS" exec etcd-0 -- "${ETCDCTL[@]}" user list 2>/dev/null | grep -c '^tenant-'; }
BASE_T=$(pool_tenants); BASE_K=$(etcd_keys); BASE_U=$(etcd_users)
say "baseline before the suite: pool tenants $BASE_T, tenant keys $BASE_K, tenant etcd users $BASE_U"

# Control planes stay on the performance nodes (lab-node4-6), which keeps them off lab-node7 (another project's node). Plain backend only.
apply_vcp() { # apply_vcp <ns> <name>
  ctl create ns "$1" --dry-run=client -o yaml | ctl apply -f - >/dev/null
  ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $2, namespace: $1}
spec:
  version: $VERSION
  replicas: 1
  virtualization: $(virt_block)
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
}
seconds_to_available() { # <ns> <name>: creationTimestamp to Available's last transition
  local c a
  c=$(ctl -n "$1" get vcp "$2" -o jsonpath='{.metadata.creationTimestamp}')
  a=$(ctl -n "$1" get vcp "$2" -o jsonpath='{.status.conditions[?(@.type=="Available")].lastTransitionTime}')
  echo $(( $(date -d "$a" +%s) - $(date -d "$c" +%s) ))
}
client_pod() { # client_pod <ns> <cluster>: a pod holding the admin credentials and the client script
  ctl -n "$1" create configmap lab-client-script --from-file=tenant_client.py --dry-run=client -o yaml | ctl apply -f - >/dev/null
  ctl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: lab-client, namespace: $1}
spec:
  containers:
    - name: c
      image: python:3.12-alpine
      command: [sleep, "3600"]
      volumeMounts: [{name: creds, mountPath: /creds}, {name: s, mountPath: /s}]
  volumes:
    - name: creds
      projected:
        sources:
          - secret: {name: $2-admin, items: [{key: tls.crt, path: tls.crt}, {key: tls.key, path: tls.key}]}
          - secret: {name: $2-ca, items: [{key: tls.crt, path: ca.crt}]}
    - {name: s, configMap: {name: lab-client-script}}
YAML
  ctl -n "$1" wait --for=condition=Ready pod/lab-client --timeout=180s >/dev/null
}
tc() { local ns="$1" cp="$2"; shift 2; ctl -n "$ns" exec lab-client -- python /s/tenant_client.py "$cp-apiserver.$ns.svc" "$@"; }

run_once() {
  local n="$1"; say; say "===== run $n of $RUNS (backend $BACKEND)"
  # ---- S1
  apply_vcp $NSA cp-a
  local t0; t0=$(date +%s)
  if ctl -n $NSA wait --for=condition=Available vcp/cp-a --timeout=300s >/dev/null 2>&1; then ok "S1 Available"; else bad "S1 Available" "not within 300 s"; ctl -n $NSA get vcp cp-a -o yaml | tail -30 | tee -a "$LOG"; return; fi
  say "     time to Available (controller view): $(seconds_to_available $NSA cp-a) s, wall $(( $(date +%s) - t0 )) s since apply returned"
  [ "$(ctl -n $NSA get vcp cp-a -o jsonpath='{.status.initialization.controlPlaneInitialized}')" = true ] && ok "S1 controlPlaneInitialized" || bad "S1 controlPlaneInitialized"
  ctl -n $NSA wait --for=condition=Ready vcp/cp-a --timeout=120s >/dev/null 2>&1 && ok "S1 Ready (all conditions True)" || { bad "S1 Ready"; ctl -n $NSA get vcp cp-a -o jsonpath='{range .status.conditions[*]}{.type}={.status}({.reason}) {end}' | tee -a "$LOG"; echo | tee -a "$LOG"; }
  check "S1 workload ready" test "$(ctl -n $NSA get vcp cp-a -o jsonpath='{.status.readyReplicas}')" = 1
  sleep "${TOP_WAIT:-75}"  # metrics-server lags about a minute
  say "     resource use (CPU/memory per container): $(ctl top pod -n $NSA --containers 2>/dev/null | awk 'NR>1 && $2!="lab-client"{printf "%s=%s/%s ", $2,$3,$4}')"
  # ---- S2
  client_pod $NSA cp-a
  check "S2 /readyz" tc $NSA cp-a readyz
  check "S2 create namespace" tc $NSA cp-a mkns e2e-ns
  check "S2 create ConfigMap" tc $NSA cp-a mkcm e2e-ns probe k v-a
  [ "$(tc $NSA cp-a getcm e2e-ns probe 2>/dev/null)" = '{"k": "v-a"}' ] && ok "S2 ConfigMap reads back" || bad "S2 ConfigMap reads back"
  check "S2 CoreDNS Deployment exists in the tenant" tc $NSA cp-a get /apis/apps/v1/namespaces/kube-system/deployments/coredns
  TOKEN=$(ctl -n $NSA get secret cp-a-join-token -o jsonpath='{.data.token}' | base64 -d)
  check "S2 join token authenticates (Forbidden, naming the bootstrap user)" tc $NSA cp-a tokencheck "$TOKEN"
  say "     cluster-info keys: $(tc $NSA cp-a clusterinfo 2>&1)"
  tc $NSA cp-a clusterinfo 2>/dev/null | grep -q "jws-kubeconfig-${TOKEN%%.*}" && ok "S2 cluster-info is signed for the token (bootstrap signer)" || bad "S2 cluster-info is signed for the token"
  # ---- S3
  apply_vcp $NSB cp-b
  ctl -n $NSB wait --for=condition=Available vcp/cp-b --timeout=300s >/dev/null 2>&1 && ok "S3 second control plane Available" || { bad "S3 second control plane Available"; return; }
  client_pod $NSB cp-b
  tc $NSB cp-b mkns e2e-ns >/dev/null; tc $NSB cp-b mkcm e2e-ns probe k v-b >/dev/null
  tc $NSB cp-b getcm e2e-ns other >/dev/null 2>&1; [ $? -eq 3 ] && ok "S3 B cannot see names only A has" || bad "S3 B cannot see names only A has"
  tc $NSA cp-a mkcm e2e-ns only-a k x >/dev/null
  # kube-root-ca.crt is published into every namespace by the tenant's own controller-manager (timing-dependent), so ignore it
  [ "$(tc $NSB cp-b cmnames e2e-ns 2>/dev/null | tr ' ' '\n' | grep -v '^kube-root-ca.crt$' | paste -sd' ')" = "probe" ] && ok "S3 A's ConfigMap is not listed in B" || bad "S3 A's ConfigMap is not listed in B" "$(tc $NSB cp-b cmnames e2e-ns 2>&1)"
  tc $NSA cp-a delcm e2e-ns probe >/dev/null
  [ "$(tc $NSB cp-b getcm e2e-ns probe 2>/dev/null)" = '{"k": "v-b"}' ] && ok "S3 deleting A's object leaves B's same-named object" || bad "S3 deleting A's object leaves B's same-named object"
  # ---- S4
  ctl delete vcp -n $NSA cp-a --wait=true --timeout=180s >/dev/null 2>&1; ctl delete vcp -n $NSB cp-b --wait=true --timeout=180s >/dev/null 2>&1
  ctl delete pod -n $NSA lab-client --wait=false >/dev/null 2>&1; ctl delete pod -n $NSB lab-client --wait=false >/dev/null 2>&1
  sleep 5
  for ns in $NSA $NSB; do
    left=$(ctl -n $ns get deploy,svc,pdb,secret,vm,cm -o name 2>/dev/null | grep -v -e "^secret/default-token" -e "^configmap/kube-root-ca.crt" -e "^configmap/lab-client-script" | wc -l)
    [ "$left" = 0 ] && ok "S4 no orphans in $ns" || { bad "S4 no orphans in $ns" "$left left"; ctl -n $ns get deploy,svc,pdb,secret,vm,cm -o name | tee -a "$LOG"; }
  done
  [ "$(pool_tenants)" = "$BASE_T" ] && ok "S4 pool tenant count back to the baseline ($BASE_T)" || bad "S4 pool tenant count back to the baseline" "now $(pool_tenants), was $BASE_T"
  [ "$(etcd_keys)" = "$BASE_K" ] && ok "S4 tenant keys in etcd back to the baseline ($BASE_K; delete policy)" || bad "S4 tenant keys in etcd back to the baseline" "now $(etcd_keys), was $BASE_K"
  [ "$(etcd_users)" = "$BASE_U" ] && ok "S4 tenant etcd users back to the baseline ($BASE_U)" || bad "S4 tenant etcd users back to the baseline" "now $(etcd_users), was $BASE_U"
}

say "L5 lab suite, backend $BACKEND, $RUNS run(s), pool $POOL, $(date -Is)"
check "pool Ready" ctl wait --for=condition=Ready virtualizedcontrolplanedatastore/$POOL --timeout=60s
for n in $(seq 1 "$RUNS"); do run_once "$n"; done
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"
[ "$FAIL" = 0 ]
