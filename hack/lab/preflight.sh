#!/usr/bin/env bash
# Check that the lab is ready for the suites; exits non-zero with what is wrong. Usage: BACKEND=Plain|Kata hack/lab/preflight.sh
# Checks: nodes Ready, manager Available, pool Ready, (Kata) RuntimeClass and node, no stale port-forwards, no leftover lab namespaces,
# no orphan VMs on the Kata node, and a reminder about the nightly 21:00 shutdown (defer it for long runs).
set -uo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/backend.sh"
POOL="${POOL:-lab-pool}"; BAD=0
fail() { echo "NOT READY: $*"; BAD=1; }
ok() { echo "ok: $*"; }
kubectl get nodes --no-headers | awk '$2!="Ready"{print}' | grep -q . && fail "a node is not Ready" || ok "all nodes Ready"
[ "$(kubectl -n arcology-system get deploy arcology-controller-manager -o jsonpath='{.status.availableReplicas}' 2>/dev/null || echo 0)" -ge 1 ] 2>/dev/null && ok "manager Available ($(kubectl -n arcology-system get deploy arcology-controller-manager -o jsonpath='{.spec.template.spec.containers[0].image}'))" || fail "manager not Available (make image && make deploy)"
[ "$(kubectl get virtualizedcontrolplanedatastore "$POOL" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" = True ] && ok "pool $POOL Ready" || fail "pool $POOL not Ready (hack/lab/setup-pool.sh)"
if [ "$BACKEND" = Kata ]; then
  kubectl get runtimeclass arcology-kata >/dev/null 2>&1 && ok "RuntimeClass arcology-kata exists" || fail "RuntimeClass arcology-kata missing (hack/envs/kata-node/install.sh $KATA_NODE; Pelagos' e2e script deletes it when it finishes)"
  kubectl get node "$KATA_NODE" >/dev/null 2>&1 && ok "Kata node $KATA_NODE present" || fail "Kata node $KATA_NODE missing"
  orph=$(ssh_node "$KATA_NODE" 'ps -eo ppid,args | grep -E "[q]emu-system" | awk "\$1==1" | wc -l' 2>/dev/null)
  [ "${orph:-0}" = 0 ] && ok "no orphan qemu on $KATA_NODE" || fail "$orph orphan qemu process(es) on $KATA_NODE (left by a killed shim; kill them and remove /run/kata/<sandbox>)"
fi
for p in $(pgrep -x kubectl); do tr '\0' ' ' </proc/$p/cmdline | grep -q port-forward && { fail "stale kubectl port-forward (pid $p); kill it"; }; done
# Empty lab namespaces are fine (the e2e suite keeps its two); a namespace that is Terminating, or still holds a control plane or pods, is not.
left=""
for ns in $(kubectl get ns -o name | sed 's#namespace/##' | grep -E '^(lab-(e2e|kata|kwok|worker)|lab-cni)'); do
  phase=$(kubectl get ns "$ns" -o jsonpath='{.status.phase}')
  busy=$(( $(kubectl -n "$ns" get vcp --no-headers 2>/dev/null | wc -l) + $(kubectl -n "$ns" get pods --no-headers 2>/dev/null | wc -l) ))
  { [ "$phase" != Active ] || [ "$busy" -gt 0 ]; } && left="$left $ns($phase, $busy objects)"
done
[ -z "$left" ] && ok "no busy or terminating lab namespaces" || fail "lab namespaces in use or terminating:$left (another run in progress, or leftovers to delete)"
echo "note: the lab powers off at 21:00 America/Los_Angeles; long runs need the shutdown deferred first."
exit $BAD
