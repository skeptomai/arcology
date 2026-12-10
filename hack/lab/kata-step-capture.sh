#!/usr/bin/env bash
# STEP_HOOK for density.sh on Kata: read-only evidence at each step N about the guest-memory tmpfs and anything that dies when it fills.
# Usage: STEP_HOOK="hack/lab/kata-step-capture.sh <outfile>"   (density.sh appends N). Appends to <outfile>. Changes nothing.
OUT="${1:?outfile}"; N="${2:-?}"; cd "$(dirname "$0")"; . ./backend.sh
{
echo "######## N=$N $(date -Is)"
ssh_node "${KATA_NODE:-lab-node9}" 'sudo bash -s' <<'NODE'
echo "-- /dev/shm"; df -B1M /dev/shm | tail -1; grep -E 'Shmem:|MemAvailable' /proc/meminfo
echo "-- qemu processes: running / defunct"; ps -eo stat,comm | awk '$2 ~ /qemu/ {if ($1 ~ /Z/) z++; else r++} END{print r+0" running, "z+0" defunct"}'
echo "-- kernel messages matching memory/shm/bus/oom/qemu (last 30)"; dmesg -T | grep -iE 'bus error|sigbus|shm|tmpfs|out of memory|oom|killed process|qemu|no space' | tail -30
echo "-- pelagos-cri journal, last 15 min, lines about signals, exits, space or qemu (last 40)"
journalctl -u pelagos-cri --since '-15min' --no-pager 2>/dev/null | grep -iE 'signal|sigbus|bus error|killed|exit status|exited|no space|enospc|shm|qemu|vmm|hypervisor' | tail -40
echo "-- kata/shim logs mentioning bus, enospc, signal (last 25)"
grep -rhiE 'sigbus|bus error|enospc|no space left|killed by signal|terminated by signal' /run/kata* /var/log/kata* 2>/dev/null | tail -25
NODE
} >> "$OUT" 2>&1
