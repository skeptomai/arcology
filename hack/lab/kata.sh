#!/usr/bin/env bash
# L6 Kata-specific checks (milestone M11), run on the Kata canary node (BACKEND=Kata is forced):
#   K1  proof of virtualization: the pod asks for the kata RuntimeClass, a Kata shim holds /dev/kvm, and the tenant's
#       kube-apiserver is NOT in the host process table (it runs inside the guest)
#   K2  material propagation into a Kata guest: update a Secret, time until the guest sees it (experiment 36: 57 s),
#       next to the same measurement on a native pod on the same node
#   K3  failure injection: SIGKILL the VMM (qemu) of the tenant's pod; Ready must drop and then recover.
#       KILL=shim kills the shim instead; that is a known Pelagos gap (pelagos#641: the VM is orphaned and the pod
#       is never restarted), so it is off by default and leaves a qemu to clean up by hand.
#   K4  footprint: the shim's resident memory and the guest size, recorded for the density milestone
# Usage: RUNS=3 hack/lab/kata.sh     Needs the manager, the lab pool, and the Kata canary (docs/STATE.md).
set -uo pipefail
export BACKEND=Kata
. "$(dirname "${BASH_SOURCE[0]}")/backend.sh"
cd "$(dirname "$0")"
RUNS="${RUNS:-1}"; POOL="${POOL:-lab-pool}"; NS=lab-kata; CP=cp-k; VERSION="${VERSION:-v1.35.5}"
NODE="$KATA_NODE"; MAX_RECOVER_S="${MAX_RECOVER_S:-180}"; MAX_PROP_S="${MAX_PROP_S:-180}"
PASS=0; FAIL=0; mkdir -p results; LOG="results/kata-$(date +%Y%m%d-%H%M%S).txt"
say() { echo "$*" | tee -a "$LOG"; }
ok() { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
ctl() { kubectl --request-timeout=30s "$@"; }
onnode() { ssh_node "$NODE" "$@" 2>/dev/null; }
ready() { ctl -n $NS get vcp $CP -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null; }
wait_for() { local limit="$1"; shift; local s; s=$(date +%s)
  while [ $(( $(date +%s) - s )) -lt "$limit" ]; do "$@" >/dev/null 2>&1 && { echo $(( $(date +%s) - s )); return 0; }; sleep 1; done
  echo "$limit+"; return 1; }
vmm_pids() { onnode "pgrep -f '^/opt/kata/bin/qemu-system'" | tr '\n' ' '; }
shim_pids() { onnode "pgrep -f '^/opt/kata/.*containerd-shim-kata-v2'" | tr '\n' ' '; }  # anchored: an unanchored pattern also matches the remote shell that runs it
# Other Kata pods run on the node (the long-lived cs-kata tenant), so "the first VMM" is not this suite's. Snapshot the pids before the tenant is
# created and take the ones that appeared since (the first acceptance run killed cs-kata's VMM instead and K3 never saw Ready drop).
newpid() { local p; for p in $2; do case " $1 " in *" $p "*) ;; *) echo "$p"; return;; esac; done; }
apply_vcp() {
  ctl apply -f - >/dev/null <<YAML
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
}
prop_pod() { # prop_pod <name> <runtimeClass|none>: a pod that mounts the Secret lab-prop
  local rc=""; [ "$2" != none ] && rc="runtimeClassName: $2"
  ctl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: $1, namespace: $NS}
spec:
  $rc
  nodeName: $NODE
  automountServiceAccountToken: false
  containers:
    - name: c
      image: busybox:1.36
      command: [sleep, "3600"]
      resources: {requests: {memory: 64Mi}, limits: {memory: 256Mi}}
      volumeMounts: [{name: s, mountPath: /s}]
  volumes: [{name: s, secret: {secretName: lab-prop}}]
YAML
}
propagation() { # propagation <pod>: seconds until the pod sees the new Secret value
  local new="v$(date +%s)"
  ctl -n $NS create secret generic lab-prop --from-literal=k="$new" --dry-run=client -o yaml | ctl apply -f - >/dev/null
  local s; s=$(date +%s)
  while [ $(( $(date +%s) - s )) -lt $MAX_PROP_S ]; do
    [ "$(ctl -n $NS exec $1 -- cat /s/k 2>/dev/null)" = "$new" ] && { echo $(( $(date +%s) - s )); return 0; }; sleep 1; done
  echo "$MAX_PROP_S+"; return 1
}

run_once() {
  say; say "===== run $1 of $RUNS"
  ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
  pre_v=$(vmm_pids); pre_s=$(shim_pids)
  apply_vcp
  ctl -n $NS wait --for=condition=Ready vcp/$CP --timeout=400s >/dev/null 2>&1 && ok "Kata tenant Ready" || { bad "Kata tenant Ready"; return; }

  # ---- K1 proof of virtualization
  pod=$(ctl -n $NS get pod -l arcology.skeptomai.com/control-plane=$CP -o jsonpath='{.items[0].metadata.name}' 2>/dev/null)
  [ -z "$pod" ] && pod=$(ctl -n $NS get pods -o jsonpath='{.items[0].metadata.name}')
  [ "$(ctl -n $NS get pod "$pod" -o jsonpath='{.spec.runtimeClassName}')" = arcology-kata ] && ok "K1 the pod asks for the arcology-kata RuntimeClass (handler kata)" || bad "K1 runtimeClassName"
  [ "$(ctl -n $NS get pod "$pod" -o jsonpath='{.spec.nodeName}')" = "$NODE" ] && ok "K1 the pod runs on the Kata node $NODE" || bad "K1 node"
  pids=$(for p in $(shim_pids); do case " $pre_s " in *" $p "*) ;; *) echo -n "$p ";; esac; done)
  [ -n "$pids" ] && ok "K1 a Kata shim is running on $NODE (pids: $pids)" || bad "K1 Kata shim running"
  p1=$(echo $pids | awk '{print $1}'); q1=$(newpid "$pre_v" "$(vmm_pids)")
  [ -n "$q1" ] && onnode "sudo ls -l /proc/$q1/fd" | grep -q kvm && ok "K1 the VMM (qemu, pid $q1) holds /dev/kvm: the control plane runs in a microVM" || bad "K1 the VMM holds /dev/kvm"
  [ -z "$(onnode 'pgrep -x kube-apiserver')" ] && ok "K1 kube-apiserver is not in the host process table (it runs in the guest)" || bad "K1 apiserver visible on the host"

  # ---- K4 footprint (recorded, not judged)
  rss=$(onnode "ps -o rss= -p $p1" | tr -d ' '); qrss=$(onnode "ps -o rss= -p $q1" | tr -d ' ')
  lim=$(ctl -n $NS get pod "$pod" -o jsonpath='{range .spec.containers[*]}{.resources.limits.memory}{" "}{end}')
  say "     footprint: host RSS, shim ${rss:-?} KiB + qemu ${qrss:-?} KiB for one control plane; container memory limits (guest sizing) $lim"
  ok "K4 footprint recorded"

  # ---- K3 failure injection: kill the shim; Ready must actually drop, then recover
  before="$pids"; uid_before=$(ctl -n $NS get pod "$pod" -o jsonpath='{.metadata.uid}')
  restarts_before=$(ctl -n $NS get pod "$pod" -o jsonpath='{.status.containerStatuses[*].restartCount}')
  if [ "${KILL:-vmm}" = shim ]; then victim=$p1; what=shim; else victim=$q1; what=VMM; fi
  onnode "sudo kill -9 $victim" >/dev/null
  start=$(date +%s); dropped=""; recovered=""
  while [ $(( $(date +%s) - start )) -lt $MAX_RECOVER_S ]; do
    r=$(ready); allc=$(ctl -n $NS get pods -o jsonpath='{.items[*].status.containerStatuses[*].ready}' 2>/dev/null)
    if [ -z "$dropped" ] && { [ "$r" != True ] || [[ "$allc" == *false* ]]; }; then dropped=$(( $(date +%s) - start )); fi
    if [ -n "$dropped" ] && [ "$r" = True ] && [[ "$allc" != *false* ]] && [ -n "$allc" ]; then recovered=$(( $(date +%s) - start )); break; fi
    sleep 1
  done
  uid_after=$(ctl -n $NS get pods -o jsonpath='{.items[0].metadata.uid}'); restarts_after=$(ctl -n $NS get pods -o jsonpath='{.items[0].status.containerStatuses[*].restartCount}')
  after=$(shim_pids)
  if [ -n "$recovered" ]; then ok "K3 $what killed: Ready dropped after ${dropped}s, recovered after ${recovered}s (bound ${MAX_RECOVER_S}s)"
  elif [ -z "$dropped" ] && { [ "$uid_after" != "$uid_before" ] || [ "$restarts_after" != "$restarts_before" ]; }; then ok "K3 $what killed: pod replaced or restarted (uid $uid_before -> $uid_after, restarts '$restarts_before' -> '$restarts_after') with no observed Ready gap"
  else bad "K3 recovery after the $what was killed" "dropped=${dropped:-never} recovered=${recovered:-never}"; fi
  if [ "$what" = VMM ]; then q2=$(newpid "$pre_v $q1" "$(vmm_pids)"); [ -n "$q2" ] && ok "K3 a new VMM is running (pid $q1 -> $q2)" || bad "K3 a new VMM took over" "was $q1 now ${q2:-none}"
  else [ "$after" != "$before" ] && ok "K3 the Kata shim set changed (was: $before now: $after)" || bad "K3 shim replaced (pelagos#641)" "still $after"; fi
  [ "$(ctl -n $NS get vcp $CP -o jsonpath='{.status.conditions[?(@.type=="Stalled")].status}')" != True ] && ok "K3 not Stalled" || bad "K3 not Stalled"

  # ---- K2 material propagation
  ctl -n $NS delete vcp $CP --wait=true >/dev/null 2>&1
  ctl -n $NS create secret generic lab-prop --from-literal=k=v0 --dry-run=client -o yaml | ctl apply -f - >/dev/null
  prop_pod prop-kata kata; prop_pod prop-native none
  ctl -n $NS wait --for=condition=Ready pod/prop-kata pod/prop-native --timeout=180s >/dev/null 2>&1 || bad "K2 test pods Ready"
  uname_host=$(onnode "uname -r"); uname_guest=$(ctl -n $NS exec prop-kata -- uname -r 2>/dev/null)
  [ -n "$uname_guest" ] && [ "$uname_guest" != "$uname_host" ] && ok "K2 guest kernel $uname_guest differs from host $uname_host" || bad "K2 guest kernel differs from the host" "guest=$uname_guest host=$uname_host"
  ctl -n $NS exec prop-kata -- sh -c 'grep -E "virtiofs|9p" /proc/mounts | head -2' 2>/dev/null | sed 's/^/     mount: /' | tee -a "$LOG"
  tk=$(propagation prop-kata) && ok "K2 Secret update reached the Kata guest in ${tk}s (experiment 36: 57 s)" || bad "K2 propagation into the Kata guest" "$tk"
  tn=$(propagation prop-native) && ok "K2 same update reached a native pod on $NODE in ${tn}s" || bad "K2 propagation into the native pod" "$tn"

  ctl delete ns $NS --wait=true --timeout=300s >/dev/null 2>&1
}

say "L6 Kata checks, node $NODE, $RUNS run(s), $(date -Is)"
for i in $(seq 1 "$RUNS"); do run_once "$i"; [ "$i" -lt "$RUNS" ] && sleep 30; done
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"
[ "$FAIL" -eq 0 ]
