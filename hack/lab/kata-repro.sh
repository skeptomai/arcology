#!/usr/bin/env bash
# Controlled load repro of pelagos#659 on the Kata node (default lab-node9), requested by the Pelagos agent and approved by the owner (all three steps).
# One run = fresh boot of the node, then the Kata density sweep that reproduced the failure, with labelled captures before, at the first rejected Create
# (+0, +60, +180 s) and right before the sweep's cleanup, then one more after cleanup (see kata-repro-capture.sh for what each holds).
#   run A: default Kata config (create_container_timeout = 30).
#   run B: the same, with create_container_timeout raised to $CREATE_TIMEOUT (default 120) in the node's runtime-rs config, a deliberate node-local change;
#          the original file is backed up first and restored on exit (also on error), and its sha256 is checked against the original.
#   run C: default timeout, with debug logging on (all three enable_debug = true, " agent.log=debug" appended to the guest kernel_params, virtiofsd --log-level debug
#          through virtio_fs_extra_args); same backup, restore and sha256 check. Kept apart from A and B because debug changes timing.
#   run D: default config, default timeout, but the sweep adds ONE control plane at a time (STEP=1, SETTLE=20), each only after the previous is Ready, with the node's CPU PSI
#          (some avg10) and the Ready time recorded per step: separates concurrent creation from total count (Pelagos agent's request, owner-approved 2026-11-30).
#   run E: as D (STEP=1), plus a read-only limits snapshot (kata-repro-limits.sh: /dev/shm, fds, inotify, threads, mounts, dmesg) at N=10, 20 and every N>=22 and at the first reject.
#   run F: as E, but /dev/shm is remounted with size=$SHM_SIZE (default 70%) after the boot (node-local, in-memory only; remounted back to size=50% and the df size verified on exit,
#          and a reboot restores it anyway). Tests whether the cliff moves when the shm tmpfs cap rises (pelagos agent's lead: guest RAM is file-backed on /dev/shm).
#   run G: as E (default config, STEP=1), for the last link of #659 (owner-approved 2026-12-04, Pelagos agent's request): bpftrace on SIGBUS, ENOSPC and qemu/virtiofsd exits,
#          persistent guest-console readers (kata-repro-trace.sh), and /dev/shm per-file sizes at every step (kata-repro-shm-at.sh). Changes nothing on the node.
# Every run also starts the node-side watcher (kata-repro-firstfail.sh) that snapshots within about a second of the first rejected Creates, and fetches it at the end.
# Usage: hack/lab/kata-repro.sh A|B|C|D|E|F       (takes about 40 to 70 minutes; lab-node9 is cordoned, drained and rebooted at the start: stateful pods there go down for a few minutes)
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
RUN="${1:?A, B, C, D, E, F or G}"; NODE="${KATA_NODE:-lab-node9}"; CREATE_TIMEOUT="${CREATE_TIMEOUT:-120}"; . ./backend.sh
CFG=/opt/kata/share/defaults/kata-containers/runtime-rs/configuration-qemu-runtime-rs.toml
LOG="results/kata-repro-$RUN.txt"; mkdir -p "results/kata-repro-$RUN"; : > "$LOG"
say() { echo "$(date +%T) $*" | tee -a "$LOG"; }
cap() { ./kata-repro-capture.sh "$RUN" "$1" "$NODE" 2>&1 | grep -v -i -E 'quantum|vulnerable|upgraded' | tee -a "$LOG"; }
ctl() { kubectl --request-timeout=60s "$@"; }
rn() { ssh_node "$NODE" "$@" 2>&1 | grep -v -i -E 'quantum|vulnerable|upgraded'; }
changed=0
restore() {
  [ "$changed" = 1 ] || return 0
  say "restoring the Kata config on $NODE"
  got=$(rn "sudo cp -p $CFG.repro-orig $CFG && sha256sum $CFG | cut -c1-64" | tail -1)
  want=$(cut -c1-64 "results/kata-repro-$RUN/config-original.sha256" 2>/dev/null | tail -1)
  if [ -n "$want" ] && [ "$got" = "$want" ]; then say "config restored, sha256 matches the original ($got)"; rn "sudo rm -f $CFG.repro-orig" >/dev/null
  else say "WARNING: config restore NOT verified: got '$got', original '$want' (backup kept: $CFG.repro-orig on $NODE)"; fi
  changed=0
}
shmchanged=0
restore_shm() {
  [ "$shmchanged" = 1 ] || return 0
  say "restoring /dev/shm on $NODE to size=50%"; rn "sudo mount -o remount,size=50% /dev/shm; df -B1M /dev/shm | tail -1" | tail -1 | tee -a "$LOG"; shmchanged=0
}
trap 'restore; restore_shm' EXIT
say "== run $RUN on $NODE ($( case "$RUN" in B) echo "create_container_timeout=$CREATE_TIMEOUT";; C) echo "debug logging on (agent, hypervisor, runtime, virtiofsd)";; *) echo "default config";; esac))"
cap pre
if [ "$RUN" = B ] || [ "$RUN" = C ]; then
  # refuse to start from an already-modified file: the backup must be the true original
  rn "sudo test -f $CFG.repro-orig && echo BACKUP-EXISTS" | grep -q BACKUP-EXISTS && { say "ABORT: $CFG.repro-orig already exists on $NODE (a previous run did not restore?); look before going on"; exit 1; }
  rn "sudo cp -p $CFG $CFG.repro-orig; sha256sum $CFG.repro-orig | cut -c1-64" > "results/kata-repro-$RUN/config-original.sha256"; changed=1
  if [ "$RUN" = B ]; then
    rn "sudo sed -i 's/^create_container_timeout = .*/create_container_timeout = $CREATE_TIMEOUT/' $CFG; grep -n '^create_container_timeout' $CFG" | tee -a "$LOG"
  else
    rn "sudo sed -i -e 's/^enable_debug = false/enable_debug = true/' -e 's/^kernel_params = \"\\(.*\\)\"\$/kernel_params = \"\\1 agent.log=debug\"/' -e 's/^virtio_fs_extra_args = .*/virtio_fs_extra_args = [\"-o\", \"announce_submounts\", \"--log-level\", \"debug\"]/' $CFG; grep -n -E '^enable_debug|^kernel_params|^virtio_fs_extra_args|^create_container_timeout' $CFG" | tee -a "$LOG"
  fi
fi
# fresh boot: cordon, drain, reboot, uncordon (what the nightly script does for one node)
old=$(rn 'uptime -s' | tail -1); say "cordon, drain, reboot $NODE (boot was $old)"
ctl cordon "$NODE" >/dev/null; ctl drain "$NODE" --ignore-daemonsets --delete-emptydir-data --timeout=300s 2>&1 | tail -2 | tee -a "$LOG"
rn 'sudo systemctl reboot' >/dev/null; t0=$(date +%s)
for i in $(seq 1 60); do sleep 10; nb=$(ssh_node "$NODE" 'uptime -s' 2>/dev/null | tail -1); [ -n "$nb" ] && [ "$nb" != "$old" ] && break; done
say "back after $(( $(date +%s) - t0 )) s, booted $nb"
for i in $(seq 1 30); do st=$(ctl get node "$NODE" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}'); a=$(ssh_node "$NODE" 'systemctl is-active k3s-agent pelagos-cri | tr "\n" " "' 2>/dev/null | tail -1); [ "$st" = True ] && [ "$a" = "active active " ] && break; sleep 10; done
ctl uncordon "$NODE" >/dev/null; say "node $NODE Ready and uncordoned; waiting for cs-kata"
for i in $(seq 1 60); do [ "$(ctl -n arcology-coldstart get vcp cs-kata -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" = True ] && break; sleep 10; done
say "cs-kata Ready: $(ctl -n arcology-coldstart get vcp cs-kata -o jsonpath='{.status.conditions[?(@.type=="Ready")].status} {.status.conditions[?(@.type=="Ready")].lastTransitionTime}')"
cap boot-clean
STEP=4; SETTLE=60; HOOK=""; MINFREE=5000
case "$RUN" in D|E|F|G) STEP=1; SETTLE=20;; esac
case "$RUN" in E|F) HOOK="./kata-repro-limits-at.sh $RUN";; G) HOOK="./kata-repro-shm-at.sh $RUN";; esac
if [ "$RUN" = F ]; then
  SHM_SIZE="${SHM_SIZE:-70%}"; MINFREE=4000; say "/dev/shm before: $(rn 'df -B1M /dev/shm | tail -1' | tail -1)"
  rn "sudo mount -o remount,size=$SHM_SIZE /dev/shm"; shmchanged=1; say "/dev/shm after remount size=$SHM_SIZE: $(rn 'df -B1M /dev/shm | tail -1' | tail -1)"
fi
[ "$RUN" = G ] && ./kata-repro-trace.sh G start 2>&1 | tee -a "$LOG"
./kata-repro-firstfail.sh "$RUN" start 2>&1 | grep -v -i -E 'quantum|vulnerable|upgraded' | tee -a "$LOG"
# watcher: at the first rejected Create after this point, capture at +0, +60 and +180 s
( start=$(date -Is)
  while ! ssh_node "$NODE" "sudo journalctl -u pelagos-cri --since '$start' --no-pager | grep -q 'rejected Create'" 2>/dev/null; do sleep 10; [ -f "results/kata-repro-$RUN/.sweep-done" ] && exit 0; done
  echo "$(date +%T) first rejected Create seen after $start" >> "$LOG"
  cap fail-0; [ -n "$HOOK" ] && ssh_node "$NODE" 'sudo bash -s' < kata-repro-limits.sh 2>&1 | grep -v -i -E 'quantum|vulnerable|upgraded|^\*\*' > "results/kata-repro-$RUN/limits-first-reject.txt"; sleep 60; cap fail-60; sleep 120; cap fail-180 ) &
W=$!
rm -f "results/kata-repro-$RUN/.sweep-done"
say "sweep: BACKEND=Kata STEP=$STEP MAXN=60 MIN_FREE_MIB=$MINFREE BOUND=600 SETTLE=$SETTLE hook=${HOOK:-none}"
BACKEND=Kata STEP=$STEP MAXN=60 MIN_FREE_MIB=$MINFREE STEP_HOOK="$HOOK" BOUND=600 SETTLE=$SETTLE PRE_CLEANUP="./kata-repro-capture.sh $RUN pre-cleanup $NODE" ./density.sh 2>&1 | tee -a "$LOG" | grep -E '^N=|^STOP|== result|pre-cleanup|rejected'
touch "results/kata-repro-$RUN/.sweep-done"; wait "$W"
say "sweep finished; capturing the state after cleanup"
cap after-cleanup
[ "$RUN" = G ] && ./kata-repro-trace.sh G fetch 2>&1 | tee -a "$LOG"
./kata-repro-firstfail.sh "$RUN" stop >/dev/null 2>&1; ./kata-repro-firstfail.sh "$RUN" fetch 2>&1 | grep -v -i -E 'quantum|vulnerable|upgraded' | tee -a "$LOG"
restore
say "== run $RUN done; cs-kata: $(ctl -n arcology-coldstart get vcp cs-kata -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}'); results/kata-repro-$RUN, log $LOG"
