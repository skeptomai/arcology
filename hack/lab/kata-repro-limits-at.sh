#!/usr/bin/env bash
# STEP_HOOK for density.sh in runs E/F: sample the limits (kata-repro-limits.sh) on the Kata node at N=10, 20 and every N>=22. Read-only. Usage: kata-repro-limits-at.sh <run> <N>
RUN="$1"; N="$2"; NODE="${KATA_NODE:-lab-node9}"; cd "$(dirname "$0")"; . ./backend.sh
case "$N" in 10|20) ;; *) [ "$N" -ge 22 ] 2>/dev/null || exit 0;; esac
mkdir -p "results/kata-repro-$RUN"
ssh_node "$NODE" 'sudo bash -s' < kata-repro-limits.sh 2>&1 | grep -v -i -E 'quantum|vulnerable|upgraded|^\*\*' > "results/kata-repro-$RUN/limits-N$N.txt"
echo "$(date +%T) limits sampled at N=$N (shared $(grep -m1 '^Mem:' "results/kata-repro-$RUN/limits-N$N.txt" | awk '{print $5}') MB)" >> "results/kata-repro-$RUN.txt"
