#!/usr/bin/env bash
# Read-only evidence capture on the Kata node (default lab-node9) DURING a Kata failure, for the Pelagos agent (pelagos#659 load repro).
# Takes one labelled snapshot and fetches it into results/kata-repro-<run>/<label>/ . It changes nothing on the node (it only reads, and attaches
# a reader to a guest console socket for a few seconds).
# What it collects: the pelagos-cri journal since boot, the k3s-agent Kata/sandbox lines, dmesg, `pelagos ps`, the VM-side processes (qemu, virtiofsd, shim) with
# their command lines and RSS, load and pressure (PSI), the diag bundle (/run/pelagos-cri/shim/diag) and the Kata run tree, the Kata runtime config (copy and sha256),
# the listing of each sandbox's shared directory, and up to CONSOLES seconds-limited reads of the guest console (hvc0) of the sandboxes the journal names as rejecting Creates
# (the console socket does not buffer, so this shows what the guest prints WHILE it is read; the guest runs with enable_debug=false, so expect little).
# Usage: hack/lab/kata-repro-capture.sh <run> <label> [node]       e.g.  kata-repro-capture.sh A pre    or    A fail-0
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
RUN="${1:?run id, e.g. A}"; LABEL="${2:?label, e.g. pre}"; NODE="${3:-${KATA_NODE:-lab-node9}}"; CONSOLES="${CONSOLES:-4}"; CONSOLE_SECS="${CONSOLE_SECS:-8}"
. ./backend.sh   # for ssh_node
dest="results/kata-repro-$RUN/$LABEL"; mkdir -p "$dest"
ssh_node "$NODE" "sudo CONSOLES=$CONSOLES CONSOLE_SECS=$CONSOLE_SECS bash -s" > "$dest.tar" 2>"$dest.err" <<'REMOTE'
set -u
d=$(mktemp -d /var/tmp/kata-repro.XXXXXX); out="$d/snap"; mkdir -p "$out"
boot=$(uptime -s)
{ echo "captured: $(date -Is)"; echo "boot: $boot"; echo "host: $(hostname)"; echo "pelagos: $(/usr/local/bin/pelagos --version 2>&1 | head -1)"; echo "kernel: $(uname -r)"; echo "loadavg: $(cat /proc/loadavg)"; nproc | sed 's/^/cpus: /'; } > "$out/meta.txt"
{ for f in cpu memory io; do echo "== pressure/$f"; cat /proc/pressure/$f 2>&1; done; echo; free -m; } > "$out/pressure-and-memory.txt"
journalctl -u pelagos-cri --since "$boot" --no-pager 2>/dev/null | gzip > "$out/pelagos-cri.journal.gz"
journalctl -u k3s-agent --since "$boot" --no-pager 2>/dev/null | grep -i -E 'kata|sandbox|CreateContainer|RunPodSandbox|failed to' | gzip > "$out/k3s-agent-kata.txt.gz"
dmesg 2>/dev/null | tail -300 | gzip > "$out/dmesg.tail.gz"
/usr/local/bin/pelagos ps > "$out/pelagos-ps.txt" 2>&1
ps -eo pid,ppid,rss,etimes,args | grep -E 'qemu-system|virtiofsd|containerd-shim-kata|pelagos-cri' | grep -v grep > "$out/vm-processes.txt"
for p in $(pgrep -f /opt/kata/libexec/virtiofsd); do echo "virtiofsd $p fd0-2: $(ls -l /proc/$p/fd/0 /proc/$p/fd/1 /proc/$p/fd/2 2>&1 | awk '{print $NF}' | tr '\n' ' ')"; done > "$out/virtiofsd-fds.txt"
{ echo "sandboxes under /run/kata: $(ls -d /run/kata/*/ 2>/dev/null | wc -l)"; ls -d /run/kata/*/root/console.sock 2>/dev/null | wc -l | sed 's/^/console sockets: /'; echo "shared dirs: $(ls -d /run/kata-containers/shared/sandboxes/*/ 2>/dev/null | wc -l)"; } > "$out/kata-counts.txt"
( cd /run/kata-containers 2>/dev/null && find . -maxdepth 5 | head -3000 ) > "$out/kata-run-tree.txt" 2>&1
for s in $(ls -d /run/kata-containers/shared/sandboxes/*/ 2>/dev/null | head -40); do echo "== $s"; ls -la "$s" "$s/rw" "$s/ro" 2>&1 | head -40; done > "$out/shared-dir-listings.txt" 2>&1
[ -d /run/pelagos-cri/shim/diag ] && cp -a /run/pelagos-cri/shim/diag "$out/diag" 2>/dev/null
cfg=/opt/kata/share/defaults/kata-containers/runtime-rs/configuration-qemu-runtime-rs.toml
cp "$cfg" "$out/kata-config.toml" 2>/dev/null; sha256sum "$cfg" > "$out/kata-config.sha256" 2>&1
grep -n -E 'create_container_timeout|dial_timeout_ms|reconnect_timeout_ms|enable_debug|virtio_fs_cache|announce_submounts|default_memory|default_vcpus|shared_fs' "$cfg" > "$out/kata-config-key-settings.txt" 2>&1
# guest console of the sandboxes the journal says are rejecting Creates (read-only attach for a few seconds each)
mkdir -p "$out/guest-console"
ids=$(journalctl -u pelagos-cri --since "$boot" --no-pager 2>/dev/null | grep -E 'its shim has rejected' | grep -o 'sandbox [0-9a-f]\{64\}' | awk '{print $2}' | sort | uniq -c | sort -rn | awk '{print $2}' | head -"${CONSOLES}")
for id in $ids; do
  sock="/run/kata/$id/root/console.sock"
  if [ -S "$sock" ]; then timeout $((CONSOLE_SECS+3)) python3 - "$sock" "$CONSOLE_SECS" > "$out/guest-console/$id.txt" 2>&1 <<'PY'
import socket,sys,time
s=socket.socket(socket.AF_UNIX); s.settimeout(1.0)
try: s.connect(sys.argv[1])
except Exception as e: print("connect failed:", e); sys.exit(0)
end=time.time()+float(sys.argv[2]); n=0
while time.time()<end:
    try:
        b=s.recv(4096)
        if not b: break
        n+=len(b); sys.stdout.write(b.decode("utf-8","replace")); sys.stdout.flush()
    except socket.timeout: pass
print(f"\n[read {n} bytes of console in {sys.argv[2]}s]")
PY
  else echo "no console socket for $id (sandbox already gone?)" > "$out/guest-console/$id.txt"; fi
done
[ -n "$ids" ] || echo "no sandbox named as rejecting Creates yet" > "$out/guest-console/none.txt"
tar -C "$d" -cf - snap; rm -rf "$d"
REMOTE
[ -s "$dest.tar" ] || { echo "capture failed: $(cat "$dest.err")"; exit 1; }
tar -C "$dest" --strip-components=1 -xf "$dest.tar" && rm -f "$dest.tar" "$dest.err"
echo "captured $LABEL of run $RUN: $(find "$dest" -type f | wc -l) files, $(awk '/^loadavg/{print "loadavg "$2" "$3" "$4}' "$dest/meta.txt"), rejected-Create lines in the journal: $(zcat "$dest/pelagos-cri.journal.gz" | grep -c 'rejected Create'), diag: $([ -d "$dest/diag" ] && echo present || echo absent) -> hack/lab/$dest"
