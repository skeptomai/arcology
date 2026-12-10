#!/usr/bin/env bash
# Read-only capture of per-count limits on the Kata node (fds, inotify, threads/pids, vsock/net, mounts, sockets, dmesg). Changes nothing. Runs ON the node as root.
# Usage (from hack/lab): . ./backend.sh; ssh_node lab-node9 'sudo bash -s' < kata-repro-limits.sh > results/<run>/limits-live/limits.txt
sec() { echo; echo "=== $*"; }
sec "date"; date -Is; uptime
sec "inotify limits"; for f in max_user_instances max_user_watches max_queued_events; do echo "$f=$(cat /proc/sys/fs/inotify/$f)"; done
sec "inotify instances in use per uid/comm"
for p in /proc/[0-9]*; do n=$(find $p/fd -lname 'anon_inode:inotify' 2>/dev/null | wc -l); [ "$n" -gt 0 ] && echo "$n $(stat -c %u $p) $(cat $p/comm 2>/dev/null) pid=${p#/proc/}"; done | sort -rn | head -25
sec "inotify instances per uid"; for p in /proc/[0-9]*; do n=$(find $p/fd -lname 'anon_inode:inotify' 2>/dev/null | wc -l); [ "$n" -gt 0 ] && echo "$(stat -c %u $p) $n"; done | awk '{a[$1]+=$2} END{for(u in a) print "uid",u,a[u]}'
sec "file-nr nr_open"; cat /proc/sys/fs/file-nr /proc/sys/fs/nr_open
sec "per-process fds, limit, threads: pelagos shim kata qemu virtiofsd containerd, top by fds"
for p in /proc/[0-9]*; do c=$(cat $p/comm 2>/dev/null); case "$c" in *pelagos*|*shim*|*kata*|*qemu*|*virtiofsd*|*containerd*) echo "$(ls $p/fd 2>/dev/null | wc -l) fds, limit $(awk '/Max open files/{print $4}' $p/limits 2>/dev/null), threads $(awk '/^Threads/{print $2}' $p/status 2>/dev/null), $c pid=${p#/proc/}";; esac; done | sort -rn | head -50
sec "process counts by comm"; ps -eo comm | sort | uniq -c | sort -rn | head -15
sec "threads pids"; cat /proc/sys/kernel/threads-max /proc/sys/kernel/pid_max; ps -eLf | wc -l
sec "cgroup pids.max / pids.current (kubepods, pelagos)"
for d in $(find /sys/fs/cgroup -maxdepth 2 -type d \( -name 'kubepods*' -o -name '*pelagos*' -o -name 'system.slice' \) 2>/dev/null); do echo "$d max=$(cat $d/pids.max 2>/dev/null) cur=$(cat $d/pids.current 2>/dev/null)"; done
sec "vhost-vsock fds (count of fds on /dev/vhost-vsock)"; n=0; for p in /proc/[0-9]*; do k=$(find $p/fd -lname '/dev/vhost-vsock' 2>/dev/null | wc -l); n=$((n+k)); done; echo "vhost-vsock fds: $n"
sec "vsock/tap/veth/net devices"; ip -o link | awk '{print $2}' | sed 's/@.*//; s/[0-9a-f]\{6,\}.*//' | sort | uniq -c | sort -rn | head; ip -o link | wc -l
sec "mounts"; wc -l < /proc/self/mountinfo; awk '{print $5}' /proc/self/mountinfo | awk -F/ '{print "/"$2"/"$3}' | sort | uniq -c | sort -rn | head -8
sec "sockets"; ss -xa | wc -l; ss -s | head -5
sec "shm tmpfs (guest RAM is file-backed on /dev/shm)"; df -h /dev/shm; df -B1M /dev/shm | tail -1; findmnt /dev/shm; grep -E "Shmem|ShmemHugePages" /proc/meminfo; free -m | head -2; ls /dev/shm | wc -l
sec "memory/slab"; grep -E 'MemFree|MemAvailable|Slab|SUnreclaim|Dirty' /proc/meminfo
sec "virtiofsd logs if any"; ls -la /run/kata* /var/log/kata* 2>/dev/null | head -20
sec "sysctl inotify/fs/user namespaces"; sysctl fs.aio-nr fs.aio-max-nr fs.epoll.max_user_watches user.max_user_namespaces 2>/dev/null
sec "dmesg -T tail -200"; dmesg -T | tail -200
sec "dmesg callbacks suppressed count"; dmesg -T | grep -c 'callbacks suppressed'
sec "journal pelagos-cri error classes last 10 min"; journalctl -u pelagos-cri --since '10 min ago' --no-pager 2>/dev/null | grep -oE 'rejected Create \([^)]*\)|ttrpc err: [a-z ]+|Too many open files|EMFILE|ENFILE|inotify|No space|fork|resource' | sort | uniq -c | sort -rn | head
