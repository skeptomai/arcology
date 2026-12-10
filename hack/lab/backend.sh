# Sourced by the lab scripts: the tenant's `virtualization` block for the backend under test.
#   BACKEND=Plain (default) keeps tenants on the performance nodes (lab-node4-6), off lab-node7 (another project's node).
#   BACKEND=KubeVirt runs them in KubeVirt VMs from the guest image 192.0.2.2:5004/arcology/guest:<version> (make guest-image), on lab-node4-6.
#   BACKEND=Kata runs them in Kata microVMs on KATA_NODE (default lab-node9, the canary; RuntimeClass "arcology-kata" (handler kata) is pinned there too).
BACKEND="${BACKEND:-Plain}"; KATA_NODE="${KATA_NODE:-lab-node9}"
# How long after issue the A7 certificates rotate. A pod roll takes about 15 s, a KubeVirt VM replacement 1.5 to 3 minutes per VM, so the
# rotation test needs a longer gap on KubeVirt to measure one rotation instead of a roll that never finishes.
case "$BACKEND" in KubeVirt) ROTATE_AFTER="${ROTATE_AFTER:-600}" ;; *) ROTATE_AFTER="${ROTATE_AFTER:-120}" ;; esac
export ROTATE_AFTER
# SWEEP_NODE=<node> pins Plain and KubeVirt tenants to that node (M14 density sweep); default is the performance nodes.
perf_sel() { if [ -n "${SWEEP_NODE:-}" ]; then echo "{kubernetes.io/hostname: ${SWEEP_NODE}}"; else echo "{node-class: performance}"; fi; }
virt_block() {
  case "$BACKEND" in
    Plain) echo "{backend: Plain, plain: {nodeSelector: $(perf_sel)}}" ;;
    Kata)  echo "{backend: Kata, kata: {runtimeClassName: ${KATA_RC:-arcology-kata}, nodeSelector: {kubernetes.io/hostname: ${KATA_NODE}}}}" ;;
    KubeVirt) echo "{backend: KubeVirt, kubeVirt: {image: 192.0.2.2:5004/arcology/guest, nodeSelector: $(perf_sel)}}" ;;   # image repository: the version is the tag
    *) echo "unknown BACKEND $BACKEND" >&2; return 1 ;;
  esac
}

# ssh to a lab node. From the workstation the nodes are reached through lab-node4 on the tailnet; from lab-host (the lab runner) the tailnet names do not
# resolve and the nodes are on the LAN, so ssh goes direct. LAB_SSH=jump|lan forces a mode; the default picks lan when the tailnet name does not resolve.
declare -A LAB_NODE_IP=([lab-node4]=198.51.100.55 [lab-node5]=198.51.100.56 [lab-node6]=198.51.100.57 [lab-node8]=198.51.100.64 [lab-node9]=198.51.100.65)
ssh_node() { # ssh_node <node> <command...>
  local n="$1"; shift
  local mode="${LAB_SSH:-}"
  [ -z "$mode" ] && { getent hosts lab-node4.example.ts.net >/dev/null 2>&1 && mode=jump || mode=lan; }
  if [ "$mode" = lan ]; then
    # On the lab runner the key and pinned host keys are mounted at /secrets; pass them explicitly because a job's $HOME is not
    # necessarily the runner's, so ssh would not find them through ~/.ssh.
    local opts=(-o BatchMode=yes -o ConnectTimeout=10)
    local key="${LAB_SSH_KEY:-/secrets/id_ed25519}" kh="${LAB_SSH_KNOWN_HOSTS:-/secrets/known_hosts}"
    [ -r "$key" ] && opts+=(-o IdentitiesOnly=yes -i "$key")
    [ -r "$kh" ] && opts+=(-o UserKnownHostsFile="$kh" -o StrictHostKeyChecking=yes)
    ssh "${opts[@]}" "user@${LAB_NODE_IP[$n]:?unknown node $n}" "$@"
  elif [ "$n" = lab-node4 ]; then
    ssh -o BatchMode=yes -o ConnectTimeout=10 user@lab-node4.example.ts.net "$@"
  else
    ssh -o BatchMode=yes -o ConnectTimeout=10 -J user@lab-node4.example.ts.net "user@$n" "$@"
  fi
}
