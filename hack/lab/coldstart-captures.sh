#!/usr/bin/env bash
# Fetches the cold-start evidence captured ON the Kata node (default lab-node9) by arcology-coldstart-capture.timer
# (k3s-experiments scripts/coldstart-capture/): the pelagos-cri journal, the Kata shared-directory listing, and the v0.65.119 evidence bundle
# (/run/pelagos-cri/shim/diag) when one was written, sampled 30, 60, 120 and 180 minutes after boot. Read-only on the node.
# coldstart.sh check runs `fetch` by itself when a control plane fails. Attach the result to pelagos#659 BEFORE anyone deletes the Kata pod.
# Usage: hack/lab/coldstart-captures.sh [fetch|list] [node]      fetch = newest boot into results/coldstart-captures-<time>-<node>/
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
CMD="${1:-fetch}"; NODE="${2:-${KATA_NODE:-lab-node9}}"
if [ "$NODE" = lab-node4 ]; then J=(); else J=(-J user@lab-node4.example.ts.net); fi
SSH=(ssh -o BatchMode=yes -o ConnectTimeout=15 "${J[@]}" "user@$NODE"); [ "$NODE" = lab-node4 ] && SSH=(ssh -o BatchMode=yes -o ConnectTimeout=15 user@lab-node4.example.ts.net)
case "$CMD" in
  list) "${SSH[@]}" 'sudo ls -1d /var/lib/arcology-captures/boot-*/* 2>/dev/null | sort' ;;
  fetch)
    boot=$("${SSH[@]}" 'sudo ls -1d /var/lib/arcology-captures/boot-* 2>/dev/null | sort | tail -1') || { echo "cannot reach $NODE"; exit 1; }
    [ -n "$boot" ] || { echo "no captures on $NODE (is arcology-coldstart-capture.timer installed? scripts/coldstart-capture/install.sh $NODE)"; exit 1; }
    dest="results/coldstart-captures-$(date +%Y%m%d-%H%M%S)-$NODE"; mkdir -p "$dest"
    "${SSH[@]}" "sudo tar -C /var/lib/arcology-captures -cf - $(basename "$boot")" | tar -C "$dest" -xf - || { echo "fetch failed"; exit 1; }
    n=$(find "$dest" -mindepth 2 -maxdepth 2 -type d | wc -l)
    echo "fetched $n capture(s) of boot $(basename "$boot") from $NODE into hack/lab/$dest"
    for c in $(find "$dest" -mindepth 2 -maxdepth 2 -type d | sort); do
      printf '  %s  uptime %ss  diag bundle: %s\n' "$(basename "$c")" "$(awk '/uptime_s/{print $2}' "$c/meta.txt" 2>/dev/null)" "$([ -d "$c/diag" ] && echo PRESENT || echo absent)"
    done ;;
  *) sed -n 2,8p "$0" >&2; exit 2 ;;
esac
