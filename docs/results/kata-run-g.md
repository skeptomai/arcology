# pelagos#659 run G: the failing signal (2026-12-04)

Request: Pelagos agent (`pelagos-2c`), owner-approved for lab-node9 on 2026-12-04. Run G = run E (default config, one control plane at a time) plus a node-side bpftrace, persistent guest-console readers and a
per-step `/dev/shm` snapshot. Nothing on the node was changed (`/dev/shm` stayed at its default 15,626 MB). Data: `hack/lab/results/kata-repro-G/` (trace in `trace/`), log `kata-repro-G.txt`.
The sweep was stopped by me with SIGTERM after the collapse, so the harness's cleanup ran early; the collapse itself was fully captured.

## What happened [M]

- 25 control planes Ready; `/dev/shm` in use per step: N=1 1,155 MiB, N=5 3,492, N=10 6,403, N=15 9,350, N=20 12,314, N=25 15,263 (364 available), **N=26 15,626 (0 available)**: about 590 MiB per control plane, as in run E.
- First rejected Create at 08:06:07 (creating control plane 26). N=27 never became Available within the 600 s bound; result "26 Available, stop reason: bound".
- **The last link, observed:** 6 times, `SIGNAL 7 (SIGBUS), code 2 (BUS_ADRERR)` was delivered to a `qemu-system-x86` process **by itself** (sender pid = target pid, i.e. a fault on its own memory), each followed within a second by the process exiting with status `0x87` (killed by signal 7, core dumped). Times 08:06:11, 08:06:43, 08:07:15, 08:07:46, 08:09:19, 08:10:01.
  This is a page fault on the guest-memory file in `/dev/shm` that the tmpfs cannot satisfy (no free space), not a failing system call inside the guest.
- **No ENOSPC** was returned to qemu or virtiofsd from `fallocate`, `ftruncate`, `write`, `pwrite64`, `pwritev`, `mmap` or `madvise` (the traced set): the guest memory file is mapped sparse and pages are allocated on first touch, so the failure shows up as SIGBUS at fault time, not as an error return.
- The other 58 + 52 SIGKILLs to qemu and virtiofsd were sent by `tokio-rt-worker` threads (pelagos-cri/shim teardown), consistent with Pelagos' rollback of failed sandboxes and later with the sweep's cleanup.

## Not obtained, and why

- **Per-file sizes in `/dev/shm`:** the listing is empty at every step. The guest-memory files are unlinked after being opened, so only `df` and `Shmem` show the usage. Per-QEMU sizes would need `/proc/<qemu pid>/fd` (deleted files) or `smaps`, which this run did not capture.
- **virtiofsd log:** virtiofsd runs with stdout/stderr on a pipe, default log level, and nothing from it appears in the pelagos-cri journal. A debug-level run changes timing (run C did that earlier, without the SIGBUS evidence). Not captured separately.
- **Guest console:** 53 console logs were captured (boot output only). A guest killed from outside by SIGBUS prints nothing, so the console does not show the failure.
