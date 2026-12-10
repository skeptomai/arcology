#!/usr/bin/env bash
# Bring up E3, the nested environment (decision D3): a KubeVirt VM on lab-node8 running single-node k3s, in which
# Cluster API core and Arcology are installed. Writes the guest kubeconfig to $KUBECONFIG_OUT
# (default hack/envs/capi/.kubeconfig). Run from a machine with the lab kubeconfig. Never uses lab-node7.
set -euo pipefail
NS=arcology-capi-env
HERE="$(cd "$(dirname "$0")" && pwd)"
OUT="${KUBECONFIG_OUT:-$HERE/.kubeconfig}"
NODE_IP=198.51.100.64   # lab-node8
log() { printf '[%s] %s\n' "$(date +%T)" "$*"; }
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
UD="$(mktemp)"; trap 'rm -f "$UD"' EXIT
sed "s|__SSH_PUBKEY__|$(cat "${SSH_PUBKEY_FILE:-$HOME/.ssh/id_rsa.pub}")|" "$HERE/cloud-init.yaml" > "$UD"
kubectl -n "$NS" create secret generic capi-userdata --from-file=userdata="$UD" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$NS" get vmi capi-host >/dev/null 2>&1 || kubectl apply -f "$HERE/vmi.yaml" >/dev/null   # a running VMI cannot be updated
kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Service
metadata: {name: capi-host-access, namespace: $NS}
spec:
  type: NodePort
  selector: {vm.kubevirt.io/name: capi-host}
  ports: [{name: ssh, port: 22, targetPort: 22}, {name: api, port: 6443, targetPort: 6443}]
YAML
log "waiting for the VMI"; kubectl -n "$NS" wait --for=condition=Ready vmi/capi-host --timeout=480s
POD="$(kubectl -n "$NS" get pod -l kubevirt.io=virt-launcher -o name | head -1)"
log "following the guest console ($POD)"
END=$(( $(date +%s) + 1200 ))
while [ "$(date +%s)" -lt "$END" ]; do
  out="$(kubectl -n "$NS" logs "$POD" -c guest-console-log 2>/dev/null | grep -a 'CE:' || true)"
  grep -q 'CE: FATAL' <<<"$out" && { echo "$out"; exit 1; }
  grep -q 'CE: CE_DONE' <<<"$out" && break
  sleep 10
done
grep -q 'CE: CE_DONE' <<<"$out" || { echo "timed out"; echo "$out"; exit 1; }
SSHP="$(kubectl -n "$NS" get svc capi-host-access -o jsonpath='{.spec.ports[?(@.name=="ssh")].nodePort}')"
APIP="$(kubectl -n "$NS" get svc capi-host-access -o jsonpath='{.spec.ports[?(@.name=="api")].nodePort}')"
# the workstation is not on the lab LAN, so SSH goes through the lab-node4 jump host, and the guest API is reached through an SSH tunnel on
# localhost:$LOCAL_API_PORT (the guest's API certificate includes 127.0.0.1).
SSHO=(-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -J "${JUMP:-user@lab-node4.example.ts.net}" -p "$SSHP")
LOCAL_API_PORT="${LOCAL_API_PORT:-16443}"
ssh "${SSHO[@]}" "ubuntu@$NODE_IP" sudo cat /etc/rancher/k3s/k3s.yaml | sed "s|https://127.0.0.1:6443|https://127.0.0.1:$LOCAL_API_PORT|" > "$OUT"
chmod 600 "$OUT"
pkill -f "ssh .*-L $LOCAL_API_PORT:127.0.0.1:6443" 2>/dev/null || true
ssh -f -N -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 "${SSHO[@]}" -L "$LOCAL_API_PORT:127.0.0.1:6443" "ubuntu@$NODE_IP" >/dev/null 2>&1
echo "$APIP" > /dev/null
log "kubeconfig: $OUT (tunnel on 127.0.0.1:$LOCAL_API_PORT)"; KUBECONFIG="$OUT" kubectl get nodes
