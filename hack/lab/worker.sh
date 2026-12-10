#!/usr/bin/env bash
# L5 real-worker scenario (E4, criterion A3) for M10: a KubeVirt VM on the lab joins a tenant with the M7 bootstrap token, the test
# fixtures (flannel and kube-proxy, decision D7) are applied, a pod runs, and kubectl exec and logs work (so the apiserver reaches the
# kubelet directly, nodeConnectivity Direct). The VM uses bridge binding on the pod network, so it has a pod address that other nodes route to.
# Never uses lab-node7. Subcommands: up (provision and check), conformance (sonobuoy quick mode), down. State: namespace $NS.
set -uo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/backend.sh"
HERE="$(cd "$(dirname "$0")" && pwd)"
NS="${NS:-lab-worker}"; CP=w; POOL="${POOL:-lab-pool}"; VERSION="${VERSION:-v1.35.5}"; LPORT="${LPORT:-26445}"
WORKER_NODE="${WORKER_NODE:-lab-node9}"
OUT="$HERE/results/worker-$(date +%Y%m%d-%H%M%S).txt"; mkdir -p "$HERE/results"
PASS=0; FAIL=0; PF=""
say() { echo "$@" | tee -a "$OUT"; }
ok()  { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
KC="${KC:-/tmp/lab-worker.kubeconfig}"
T() { [ -n "$PF" ] && ! (exec 3<>/dev/tcp/127.0.0.1/$LPORT) 2>/dev/null && pf_start >/dev/null 2>&1; kubectl --kubeconfig "$KC" --insecure-skip-tls-verify --request-timeout=30s "$@"; }
wait_for() { local t=$1; shift; local end=$(( $(date +%s) + t )); until "$@" >/dev/null 2>&1; do [ "$(date +%s)" -ge "$end" ] && return 1; sleep 3; done; }
pf_start() {
  pf_stop; kubectl -n $NS get secret $CP-kubeconfig -o jsonpath='{.data.value}' | base64 -d | sed "s#https://$CP-apiserver.$NS.svc:6443#https://127.0.0.1:$LPORT#" > "$KC"; chmod 600 "$KC"
  kubectl -n $NS port-forward svc/$CP-apiserver $LPORT:6443 >/dev/null 2>&1 & PF=$!
  wait_for 30 kubectl --kubeconfig "$KC" --insecure-skip-tls-verify --request-timeout=10s get --raw /readyz
}
pf_stop() { [ -n "$PF" ] && kill "$PF" 2>/dev/null; PF=""; }
trap pf_stop EXIT

up() {
  kubectl create ns $NS --dry-run=client -o yaml | kubectl apply -f - >/dev/null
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
  kubectl -n $NS wait --for=condition=Available vcp/$CP --timeout=400s >/dev/null 2>&1 && ok "control plane Available" || { bad "control plane Available"; return 1; }
  pf_start && ok "tenant reachable through the port-forward" || { bad "tenant reachable"; return 1; }

  # fixtures (D7): flannel for pod networking, kube-proxy for Services. Both reach the apiserver by name, as the kubernetes Service does not work yet.
  HOST="$CP-apiserver.$NS.svc"; IP=$(kubectl -n $NS get svc $CP-apiserver -o jsonpath='{.spec.clusterIP}')
  T apply -f "$HERE/worker/kube-flannel.yml" >/dev/null
  T -n kube-flannel patch ds kube-flannel-ds --type=json -p "[{\"op\":\"add\",\"path\":\"/spec/template/spec/containers/0/env/-\",\"value\":{\"name\":\"KUBERNETES_SERVICE_HOST\",\"value\":\"$HOST\"}},{\"op\":\"add\",\"path\":\"/spec/template/spec/containers/0/env/-\",\"value\":{\"name\":\"KUBERNETES_SERVICE_PORT\",\"value\":\"6443\"}}]" >/dev/null
  sed "s#@APISERVER_HOST@#$HOST#; s#@APISERVER_PORT@#6443#; s#@VERSION@#$VERSION#" "$HERE/worker/kube-proxy.yaml" | T apply -f - >/dev/null
  ok "test fixtures applied (flannel, kube-proxy)"

  TOKEN=$(kubectl -n $NS get secret $CP-join-token -o jsonpath='{.data.token}' | base64 -d); CAHASH=$(kubectl -n $NS get secret $CP-join-token -o jsonpath='{.data.ca-cert-hash}' | base64 -d)
  [ -n "$TOKEN" ] && [ -n "$CAHASH" ] && ok "join material present (token and CA hash)" || { bad "join material"; return 1; }
  MINOR=${VERSION#v}; MINOR=${MINOR%.*}
  UD="$(mktemp)"
  { echo '#cloud-config'; echo 'ssh_authorized_keys:'; echo "  - $(cat "${SSH_PUBKEY_FILE:-$HOME/.ssh/id_rsa.pub}")"; echo 'write_files:'
    echo '  - path: /usr/local/bin/worker-init.sh'; echo '    permissions: "0755"'; echo '    content: |'
    sed "s#@APISERVER_IP@#$IP#; s#@APISERVER_HOST@#$HOST#g; s#@MINOR@#$MINOR#g; s#@VERSION_NOV@#${VERSION#v}#g; s#@TOKEN@#$TOKEN#; s#@CAHASH@#$CAHASH#; s#@NODE@#worker-1#" "$HERE/worker/worker-init.sh.tmpl" | sed 's/^/      /'
    echo 'runcmd:'; echo '  - [ bash, -c, "nohup /usr/local/bin/worker-init.sh > /var/log/worker-init.log 2>&1 &" ]'; } > "$UD"
  kubectl -n $NS create secret generic worker-userdata --from-file=userdata="$UD" --dry-run=client -o yaml | kubectl apply -f - >/dev/null; rm -f "$UD"
  kubectl apply -f - >/dev/null <<YAML
apiVersion: kubevirt.io/v1
kind: VirtualMachineInstance
metadata: {name: worker-1, namespace: $NS}
spec:
  nodeSelector: {kubernetes.io/hostname: $WORKER_NODE}
  domain:
    cpu: {cores: 4}
    memory: {guest: 6Gi}
    devices:
      disks:
        - {name: rootdisk, disk: {bus: virtio}}
        - {name: cloudinitdisk, disk: {bus: virtio}}
        - {name: datadisk, serial: DATA, disk: {bus: virtio}}
      interfaces: [{name: default, bridge: {}}]
  networks: [{name: default, pod: {}}]
  volumes:
    - name: rootdisk
      containerDisk: {image: 192.0.2.2:5004/ubuntu/ubuntu-cloud-disk:24.04}
    - name: datadisk
      emptyDisk: {capacity: 30Gi}
    - name: cloudinitdisk
      cloudInitNoCloud: {secretRef: {name: worker-userdata}}
YAML
  kubectl -n $NS wait --for=condition=Ready vmi/worker-1 --timeout=480s >/dev/null 2>&1 && ok "worker VM running on $WORKER_NODE ($(kubectl -n $NS get vmi worker-1 -o jsonpath='{.status.interfaces[0].ipAddress}'))" || { bad "worker VM running"; return 1; }
  POD="$(kubectl -n $NS get pod -l kubevirt.io=virt-launcher,vm.kubevirt.io/name=worker-1 -o name | head -1)"   # the worker's own launcher pod: a KubeVirt tenant has launcher pods in this namespace too
  local end=$(( $(date +%s) + 1500 )) out=""
  while [ "$(date +%s)" -lt "$end" ]; do
    out="$(kubectl -n $NS logs "$POD" -c guest-console-log 2>/dev/null | grep -a 'W:' || true)"
    grep -q 'W: JOINED\|W: FATAL' <<<"$out" && break; sleep 10
  done
  say "$(grep -a 'W:' <<<"$out" | tail -4 | cut -c1-600 | sed 's/^/     /')"
  grep -q 'W: JOINED' <<<"$out" && ok "kubeadm join succeeded with the M7 token" || { bad "kubeadm join"; return 1; }
  wait_for 300 eval "T get node worker-1 --no-headers | grep -q ' Ready'" && ok "the worker node is Ready" || { bad "worker node Ready" "$(T get nodes --no-headers 2>&1)"; return 1; }

  # a pod runs, and exec and logs work
  T create ns w-test >/dev/null 2>&1
  T -n w-test run probe --image=registry.k8s.io/e2e-test-images/busybox:1.36.1-1 --restart=Never --command -- sh -c 'echo hello-from-pod; sleep 3600' >/dev/null
  wait_for 300 eval "[ \"\$(T -n w-test get pod probe -o jsonpath='{.status.phase}')\" = Running ]" && ok "a pod runs on the worker" || { bad "pod runs" "$(T -n w-test describe pod probe 2>&1 | tail -6)"; return 1; }
  [ "$(T -n w-test exec probe -- echo exec-ok 2>&1)" = exec-ok ] && ok "kubectl exec works (the apiserver reaches the kubelet)" || bad "kubectl exec" "$(T -n w-test exec probe -- echo exec-ok 2>&1 | tail -2)"
  T -n w-test logs probe 2>&1 | grep -q hello-from-pod && ok "kubectl logs works" || bad "kubectl logs"
  # CoreDNS, kube-proxy and flannel start together on the new node, so give DNS a couple of minutes to come up
  dns_ok() { [ "$(T -n w-test exec probe -- nslookup kubernetes.default.svc.cluster.local 2>&1 | grep -c 'Address')" -ge 1 ]; }
  wait_for 150 dns_ok && ok "in-cluster DNS resolves (CoreDNS, kube-proxy and flannel work together)" || bad "in-cluster DNS" "$(T -n w-test exec probe -- nslookup kubernetes.default.svc.cluster.local 2>&1 | tail -3 | tr '\n' ' ')"
}

conformance() { # A2: sonobuoy in quick mode (MODE=certified-conformance for the full run) against the tenant, on the worker
  local mode="${MODE:-quick}" wait_min="${WAIT_MIN:-30}" res="$HERE/results/sonobuoy-$(date +%Y%m%d-%H%M%S)"
  pf_start || { bad "tenant reachable"; return 1; }
  # sonobuoy verifies TLS, so the kubeconfig names the server the certificate is for
  local KC2; KC2="$(mktemp)"; cp "$KC" "$KC2"; kubectl --kubeconfig "$KC2" config set-cluster "$(kubectl --kubeconfig "$KC2" config view -o jsonpath='{.clusters[0].name}')" --tls-server-name="$CP-apiserver.$NS.svc" >/dev/null
  T get node worker-1 --no-headers | grep -q ' Ready' && ok "the worker is Ready" || { bad "the worker is Ready (run: $0 up)"; return 1; }
  sonobuoy delete --kubeconfig "$KC2" --wait >/dev/null 2>&1
  sonobuoy run --kubeconfig "$KC2" --mode "$mode" --wait="$wait_min" >"$res.run.log" 2>&1; local rc=$?
  tail -3 "$res.run.log" | sed 's/^/     /' | tee -a "$OUT" >/dev/null
  [ $rc -eq 0 ] && ok "sonobuoy $mode run finished" || bad "sonobuoy $mode run finished" "$(tail -2 "$res.run.log" | tr '\n' ' ')"
  local tarball; tarball="$(sonobuoy retrieve --kubeconfig "$KC2" "$res.d" 2>/dev/null | tail -1)"
  if [ -n "$tarball" ] && [ -f "$tarball" ]; then
    sonobuoy results "$tarball" > "$res.results.txt" 2>&1
    say "     $(grep -E '^(Plugin|Status|Total|Passed|Failed|Skipped)' "$res.results.txt" | tr '\n' ' ')"
    grep -q '^Status: passed' "$res.results.txt" && ok "sonobuoy $mode: conformance passed (A2)" || bad "sonobuoy $mode: conformance passed" "$(grep -E '^(Status|Failed)' "$res.results.txt" | tr '\n' ' ')"
  else bad "sonobuoy results retrieved"; fi
  rm -f "$KC2"
}

down() {
  pf_stop
  kubectl delete vmi -n $NS worker-1 --ignore-not-found --wait=true --timeout=120s >/dev/null 2>&1
  kubectl delete vcp -n $NS $CP --ignore-not-found --wait=true --timeout=240s >/dev/null 2>&1
  kubectl delete ns $NS --ignore-not-found --wait=true --timeout=240s >/dev/null 2>&1; rm -f "$KC"; say "removed $NS"
}

case "${1:-up}" in
  up) say "L5 real-worker suite, $(date -Is)"; up; say; say "== summary: $PASS passed, $FAIL failed (log: results/$(basename "$OUT"))"; [ "$FAIL" -eq 0 ] ;;
  conformance) say "L5 conformance, $(date -Is)"; conformance; say; say "== summary: $PASS passed, $FAIL failed (log: results/$(basename "$OUT"))"; [ "$FAIL" -eq 0 ] ;;
  all) # the gate: a fresh tenant and worker, A3 then A2, repeated RUNS times (default 3), torn down after each
    say "L5 worker and conformance gate, $(date -Is), runs=${RUNS:-3}"
    for i in $(seq 1 "${RUNS:-3}"); do say; say "===== run $i of ${RUNS:-3}"; down >/dev/null 2>&1; up && conformance; done; down >/dev/null 2>&1
    say; say "== summary: $PASS passed, $FAIL failed (log: results/$(basename "$OUT"))"; [ "$FAIL" -eq 0 ] ;;
  down) down ;;
  *) echo "usage: $0 up|conformance|all|down"; exit 2 ;;
esac
