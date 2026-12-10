#!/usr/bin/env bash
# STEP_HOOK for run G: at every step N, the host's /dev/shm usage: df, per-file sizes (allocated and apparent) with a total, count of qemu and virtiofsd, Shmem. Read-only.
RUN="$1"; N="$2"; NODE="${KATA_NODE:-lab-node9}"; cd "$(dirname "$0")"; . ./backend.sh; mkdir -p "results/kata-repro-$RUN"
ssh_node "$NODE" 'sudo bash -s' <<'NODE' 2>&1 | grep -v -i -E 'quantum|vulnerable|upgraded|^\*\*' > "results/kata-repro-$RUN/shm-N$(printf %02d "$N").txt"
date -Is; df -B1M /dev/shm | tail -1; grep -E 'Shmem:|MemAvailable' /proc/meminfo
echo "qemu: $(pgrep -c qemu-system) virtiofsd: $(pgrep -c virtiofsd)"
echo "-- files in /dev/shm: allocated MiB, apparent MiB, name"
ls -ls --block-size=1M /dev/shm | awk 'NR>1{print $1, $6, $NF}' | sort -rn
echo "total allocated MiB: $(du -sm /dev/shm | cut -f1)  files: $(ls /dev/shm | wc -l)"
NODE
