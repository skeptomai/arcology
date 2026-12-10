#!/usr/bin/env bash
# Diagnose K3 (hack/lab/kata.sh): create one Kata control plane, SIGKILL its VMM, and sample the VCP Ready condition, the pod's container state
# and the VMM/shim pids on the node every ~0.5 s for WINDOW seconds. Writes results/kata-k3-diag-<ts>.txt. Cleans up after itself.
set -uo pipefail
export BACKEND=Kata
. "$(dirname "${BASH_SOURCE[0]}")/backend.sh"
cd "$(dirname "$0")"; mkdir -p results
NS=lab-k3-diag; CP=cp-d; POOL="${POOL:-lab-pool}"; VERSION="${VERSION:-v1.35.5}"; NODE="$KATA_NODE"; WINDOW="${WINDOW:-90}"
OUT="results/kata-k3-diag-$(date +%Y%m%d-%H%M%S).txt"; say() { echo "$*" | tee -a "$OUT"; }
ctl() { kubectl --request-timeout=20s "$@"; }
onnode() { ssh_node "$NODE" "$@" 2>/dev/null; }
cleanup() { ctl -n $NS delete vcp $CP --wait=true --timeout=180s >/dev/null 2>&1; ctl delete ns $NS --wait=false >/dev/null 2>&1; }
trap cleanup EXIT
newpid() { local p; for p in $2; do case " $1 " in *" $p "*) ;; *) echo "$p"; return;; esac; done; }
pre_v=$(onnode "pgrep -f '^/opt/kata/bin/qemu-system'" | tr '\n' ' ')
ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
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
for _ in $(seq 1 120); do [ "$(ctl -n $NS get vcp $CP -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" = True ] && break; sleep 2; done
say "== Ready before: $(ctl -n $NS get vcp $CP -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')"
pod=$(ctl -n $NS get pods -o jsonpath='{.items[0].metadata.name}'); sleep 20
say "pod $pod uid $(ctl -n $NS get pod $pod -o jsonpath='{.metadata.uid}') node $(ctl -n $NS get pod $pod -o jsonpath='{.spec.nodeName}')"
say "probes: $(ctl -n $NS get pod $pod -o jsonpath='{range .spec.containers[*]}{.name}:{.readinessProbe.httpGet.path}{.readinessProbe.exec.command}/{.readinessProbe.periodSeconds}s {end}')"
q=$(newpid "$pre_v" "$(onnode "pgrep -f '^/opt/kata/bin/qemu-system'" | tr '\n' ' ')"); s=$(onnode "pgrep -f '^/opt/kata/.*containerd-shim-kata-v2'" | tr '\n' ' ')
say "before: vmm=$q shims=$s"; [ -n "$q" ] || { say "no VMM found"; exit 1; }
t0=$(date +%s%N); onnode "sudo kill -9 $q" >/dev/null; say "killed vmm $q at t=0"
i=0; while :; do
  ms=$(( ($(date +%s%N) - t0) / 1000000 )); el="$((ms/1000)).$((ms%1000/100))"; [ "$ms" -ge $((WINDOW*1000)) ] && break
  r=$(ctl -n $NS get vcp $CP -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)
  c=$(ctl -n $NS get pod $pod -o jsonpath='{range .status.containerStatuses[*]}{.name}={.ready}/{.restartCount}/{.state.running.startedAt}{.state.terminated.reason} {end}{.status.phase}' 2>/dev/null)
  line="t=$el vcpReady=$r pod: $c"
  if [ $((i % 4)) = 0 ]; then line="$line | vmm=$(onnode "pgrep -f '^/opt/kata/bin/qemu-system'" | tr '\n' ' ') shim=$(onnode "pgrep -f '^/opt/kata/.*containerd-shim-kata-v2'" | tr '\n' ' ')"; fi
  say "$line"; i=$((i+1)); sleep 0.5
done
say "== done"
