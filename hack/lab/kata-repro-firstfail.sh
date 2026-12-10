#!/usr/bin/env bash
# Node-side, read-only watcher for the Kata repro (pelagos#659), started on the Kata node BEFORE the sweep. At each of the first N 'rejected Create' lines in the
# pelagos-cri journal it snapshots, within about a second and before the shim's rollback lazily unmounts the shared dir: the host mountinfo filtered to
# /run/kata-containers/shared, `ls -laR` of rw/passthrough of the newest sandboxes, the console sockets, and a short read of one console. A second loop records,
# every 5 s, which sandboxes have a console socket (so it shows WHEN a failing sandbox's console disappears).
# Usage: hack/lab/kata-repro-firstfail.sh <run> start|fetch|stop [node]     (start returns at once; fetch brings results/kata-repro-<run>/firstfail/ back)
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results; . ./backend.sh
RUN="${1:?run}"; CMD="${2:?start|fetch|stop}"; NODE="${3:-${KATA_NODE:-lab-node9}}"; D=/var/lib/arcology-captures/firstfail-$RUN
case "$CMD" in
start)
  ssh_node "$NODE" "sudo mkdir -p $D && sudo rm -f $D/stop && sudo tee $D/watch.sh >/dev/null && sudo chmod +x $D/watch.sh && sudo sh -c 'nohup $D/watch.sh $D >$D/watch.log 2>&1 &'; sleep 1; pgrep -fc 'firstfail-$RUN/watch.sh' | sed 's/^/watchers running: /'" <<'REMOTE'
#!/usr/bin/env bash
D="$1"; N=3; since=$(date -Is); echo "started $since" > "$D/started.txt"
( while [ ! -f "$D/stop" ]; do echo "$(date +%T) $(ls -d /run/kata/*/root/console.sock 2>/dev/null | sed 's#/run/kata/##; s#/root/console.sock##' | cut -c1-12 | sort | tr '\n' ' ')" >> "$D/console-timeline.txt"; sleep 5; done ) &
snap() { # snap <n> <journal line>
  t=$(date +%T.%N | cut -c1-12); o="$D/fail-$1"; mkdir -p "$o"
  echo "$t  $2" > "$o/trigger.txt"
  { echo "== host namespace (/proc/self/mountinfo), shared dir only: $(grep -cF /run/kata-containers/shared /proc/self/mountinfo) lines"; grep -F /run/kata-containers/shared /proc/self/mountinfo
    # the shared-dir bind mounts live in the mount namespaces of the shims and of pelagos-cri, not the host's: read theirs too (kata-related lines only)
    for p in $(pgrep -f containerd-shim-kata-v2) $(pgrep -x pelagos-cri); do echo "== pid $p $(tr '\0' ' ' < /proc/$p/cmdline 2>/dev/null | cut -c1-90): $(grep -c . /proc/$p/mountinfo 2>/dev/null) mounts, kata-related:"; grep -F kata /proc/$p/mountinfo 2>/dev/null | head -400; done; } > "$o/mountinfo-shared.txt" 2>&1
  ls -dt /run/kata-containers/shared/sandboxes/*/ 2>/dev/null | head -4 > "$o/newest-sandboxes.txt"
  for s in $(cat "$o/newest-sandboxes.txt"); do b=$(basename "$s"); ls -laR "$s/rw/passthrough" 2>&1 | head -300 > "$o/ls-passthrough-$b.txt"; ls -la "$s" "$s/rw" "$s/ro" > "$o/ls-top-$b.txt" 2>&1; done
  ls -la --time=ctime /run/kata/*/root/console.sock > "$o/console-sockets.txt" 2>&1
  c=$(ls -dt /run/kata/*/root/console.sock 2>/dev/null | head -1)
  [ -n "$c" ] && timeout 8 python3 - "$c" > "$o/console-newest.txt" 2>&1 <<'PY'
import socket,sys,time
s=socket.socket(socket.AF_UNIX); s.settimeout(1.0)
try: s.connect(sys.argv[1])
except Exception as e: print("connect failed:", e); sys.exit(0)
end=time.time()+5; n=0
while time.time()<end:
    try:
        b=s.recv(4096)
        if not b: break
        n+=len(b); sys.stdout.write(b.decode("utf-8","replace"))
    except socket.timeout: pass
print(f"\n[read {n} bytes of console in 5s from {sys.argv[1]}]")
PY
  echo "$t snapshot $1 done at $(date +%T.%N | cut -c1-12)" >> "$D/events.txt"
}
n=0
journalctl -u pelagos-cri --since "$since" -f -n0 --no-pager 2>/dev/null | while IFS= read -r line; do
  case "$line" in *"rejected Create"*) n=$((n+1)); snap $n "$line"; [ "$n" -ge "$N" ] && break;; esac
  [ -f "$D/stop" ] && break
done
touch "$D/stop"; echo "finished $(date -Is)" >> "$D/events.txt"
REMOTE
  ;;
stop)  ssh_node "$NODE" "sudo touch $D/stop; echo stop requested" ;;
fetch) mkdir -p "results/kata-repro-$RUN"; ssh_node "$NODE" "sudo tar -C /var/lib/arcology-captures -cf - firstfail-$RUN" | tar -C "results/kata-repro-$RUN" -xf - && mv -f "results/kata-repro-$RUN/firstfail-$RUN" "results/kata-repro-$RUN/firstfail" 2>/dev/null; echo "fetched into hack/lab/results/kata-repro-$RUN/firstfail: $(find results/kata-repro-$RUN/firstfail -type f 2>/dev/null | wc -l) files" ;;
esac
