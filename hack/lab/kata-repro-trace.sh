#!/usr/bin/env bash
# Run G helper (pelagos#659, owner-approved 2026-12-04): node-side, read-only tracing on the Kata node, started before the sweep.
#  - bpftrace: SIGBUS (any target) and SIGKILL/SIGABRT/SIGSEGV aimed at qemu or virtiofsd, with the sender and the signal code; syscalls that return ENOSPC
#    (-28) in qemu or virtiofsd; every exit of a qemu or virtiofsd process with its exit code.
#  - guest console readers: a persistent read-only attach to every /run/kata/<id>/root/console.sock that appears, appended to console/<id>.log.
# Changes nothing on the node (no config, no mounts). Usage: kata-repro-trace.sh <run> start|fetch|stop [node]
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results; . ./backend.sh
RUN="${1:?run}"; CMD="${2:?start|fetch|stop}"; NODE="${3:-${KATA_NODE:-lab-node9}}"; D=/var/lib/arcology-captures/trace-$RUN
filt() { grep -v -i -E 'quantum|vulnerable|upgraded|^\*\*'; }
case "$CMD" in
start)
  ssh_node "$NODE" "sudo mkdir -p $D/console && sudo rm -f $D/stop" 2>&1 | filt
  ssh_node "$NODE" "sudo tee $D/trace.bt >/dev/null" <<'BT' 2>&1 | filt
tracepoint:signal:signal_generate
/ args->sig == 7 || ((args->sig == 9 || args->sig == 6 || args->sig == 11) && (strncmp(args->comm, "qemu", 4) == 0 || strncmp(args->comm, "virtiofsd", 9) == 0)) /
{ printf("%s SIGNAL %d to %s (errno %d code %d) sent by %s pid %d\n", strftime("%H:%M:%S", nsecs), args->sig, args->comm, args->errno, args->code, comm, pid); @sig[args->sig, args->comm] = count(); }
tracepoint:syscalls:sys_exit_fallocate, tracepoint:syscalls:sys_exit_ftruncate, tracepoint:syscalls:sys_exit_write, tracepoint:syscalls:sys_exit_pwrite64, tracepoint:syscalls:sys_exit_pwritev, tracepoint:syscalls:sys_exit_mmap, tracepoint:syscalls:sys_exit_madvise
/ args->ret == -28 && (strncmp(comm, "qemu", 4) == 0 || strncmp(comm, "virtiofsd", 9) == 0) /
{ printf("%s ENOSPC in %s pid %d via %s\n", strftime("%H:%M:%S", nsecs), comm, pid, probe); @enospc[comm, probe] = count(); }
tracepoint:sched:sched_process_exit
/ pid == tid && (strncmp(comm, "qemu", 4) == 0 || strncmp(comm, "virtiofsd", 9) == 0) /
{ printf("%s EXIT %s pid %d exit_code 0x%x\n", strftime("%H:%M:%S", nsecs), comm, pid, ((struct task_struct *)curtask)->exit_code); @exits[comm] = count(); }
BT
  ssh_node "$NODE" "sudo tee $D/console.py >/dev/null" <<'PY' 2>&1 | filt
import socket,glob,os,sys,threading,time
D=sys.argv[1]; seen=set()
def rd(path,i):
    s=socket.socket(socket.AF_UNIX); s.settimeout(1.0)
    try: s.connect(path)
    except Exception as e:
        open(f"{D}/console/{i}.log","a").write(f"[connect failed {time.strftime('%T')}: {e}]\n"); return
    f=open(f"{D}/console/{i}.log","ab"); f.write(f"[attached {time.strftime('%T')}]\n".encode()); f.flush()
    while not os.path.exists(f"{D}/stop"):
        try:
            b=s.recv(4096)
            if not b: break
            f.write(b); f.flush()
        except socket.timeout: pass
        except Exception: break
    f.write(f"\n[detached {time.strftime('%T')}]\n".encode()); f.close()
while not os.path.exists(f"{D}/stop"):
    for p in glob.glob("/run/kata/*/root/console.sock"):
        i=p.split("/")[3]
        if i not in seen: seen.add(i); threading.Thread(target=rd,args=(p,i),daemon=True).start()
    time.sleep(0.3)
time.sleep(2)
PY
  ssh_node "$NODE" "sudo sh -c 'nohup bpftrace $D/trace.bt > $D/trace.out 2>&1 &'; sudo sh -c 'nohup python3 $D/console.py $D > $D/console.err 2>&1 &'; sleep 4; echo bpftrace: \$(pgrep -c bpftrace); echo console readers: \$(pgrep -fc 'console.py $D'); head -5 $D/trace.out" 2>&1 | filt ;;
fetch)
  mkdir -p "results/kata-repro-$RUN/trace"
  ssh_node "$NODE" "sudo touch $D/stop; sudo pkill -INT -x bpftrace; sleep 3; sudo tar -C $D -cf - ." 2>/dev/null | tar -C "results/kata-repro-$RUN/trace" -xf - 2>/dev/null
  echo "trace fetched: $(ls results/kata-repro-$RUN/trace/console 2>/dev/null | wc -l) console logs; $(grep -cE 'SIGNAL|ENOSPC|EXIT' results/kata-repro-$RUN/trace/trace.out 2>/dev/null) trace events" ;;
stop) ssh_node "$NODE" "sudo touch $D/stop; sudo pkill -INT -x bpftrace" 2>&1 | filt ;;
esac
