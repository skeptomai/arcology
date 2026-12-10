# M14: Kata with the design reviewed (option A, configured virtio-fs)

Measured 2026-12-03 on lab-node9 (12 cores, 32 GB, Pelagos 0.65.119, Kata runtime-rs 4.4.0, QEMU, `shared_fs = "virtio-fs"`) with the harness in `hack/lab/density.sh`
and the configuration in `hack/envs/kata-node/configure.sh`. This is the follow-up to the finding that the Kata backend had been built on defaults
(`docs/kata-design-review.md`, and the paper's section "A known weakness of this comparison"). [M] = measured here, [I] = inferred.

## What was configured

Three things, each from the design review: `/dev/shm` remounted at 70% of RAM (21,876 MB, was 50%, 15,626 MB); a node extended resource `arcology.io/kata-slots`
advertised on lab-node9; and a RuntimeClass `arcology-kata-sized` whose `overhead.podFixed` is **320 Mi memory, 50 m CPU and one slot**, so the scheduler
accounts for the VM and for its share of the tmpfs. The memory figure is Kata's own chart default (our measured extra footprint, 344 MiB, matches it).
The CPU figure is ours: a first sweep with Kata's default 250 m stopped on CPU requests at 23 of 24, because the measured VM CPU cost is about 30 m
(67 against 38 m idle, 220 against 188 m loaded), so the generic value is about 8 times too high for this workload. Overhead is immutable on a
RuntimeClass, so changing it means recreating the class. The configuration is live-only (not persisted) and was reverted after the runs.

## Pass 1: slots sized below the tmpfs (32 slots) [M]

`density-Kata-20261203-101725.{txt,csv}`. Step 4, bound 300 s. **All 32 control planes became Ready; the 33rd to 36th stayed Pending with
"Insufficient arcology.io/kata-slots" and the 32 running did not fail.** Per control plane 603 to 613 MiB and 65 to 85 m CPU, time to Ready p50 13 to 16 s
(max 23 s), node memory free 8.3 GB at 32. The collapse seen with the default configuration did not occur. The scheduler stops at the cap, which is what
the cap is for.

## Pass 2: slots above what the tmpfs holds (48 slots) [M]

`density-Kata-20261203-103700.{txt,csv}`, with `kata-step-capture` evidence after each step (`docs/results/kata-option-a-pass2-capture.txt`). Step 2.

| Control planes | `/dev/shm` used | Free | Ready |
|---:|---:|---:|---:|
| 30 | 18,169 MB (84%) | 3,708 MB | 30 |
| 32 | 19,342 MB (89%) | 2,535 MB | 32 |
| 34 | 20,532 MB (94%) | 1,345 MB | 34 |
| 36 | 21,714 MB (100%) | 163 MB | 36 |
| 38 | 21,876 MB (100%) | 0 | **24** of 38 |

**36 fit; 38 did not, and the failure took running control planes down.** At 38 the tmpfs had no free space and only 24 of 38 were Ready after 300 s,
including control planes created in earlier steps (the not-Available list names dn-19 to dn-32, which were created before the failing step). `pelagos-cri` logged, for sandboxes with no stop request,
"sandbox task exited (status 255) without a stop request; treating the pod as lost" and "killed N leftover VM process(es) of the lost shim"; the process
list showed 2 defunct qemu processes. The capacity matches the arithmetic: 21,876 MB divided by about 600 MB touched per microVM is 36. This is the
configured analogue of the failure in the default configuration (25 at 50%), so **the cause is confirmed as the tmpfs filling, not CPU, memory
pressure or the Kata shim**: node memory free was 5.9 GB at 36, the load stayed low (CPU pressure some avg10 2.2) until the failure step.

**Not observed:** the system call itself. The kernel log, the Kata and shim logs had no `SIGBUS`, `ENOSPC` or OOM line. What was seen is the VMM process exiting
(status 255) when its memory file could not grow. That a full tmpfs causes it is established by timing (full at 36 to 38, failure at 38) and by
agreement with the earlier runs; which signal QEMU received is [I].

## What this means

1. **The Kata failure at capacity was a configuration gap, and it is closable.** With the tmpfs sized, the VM's memory accounted for as overhead and a slot
   cap below the tmpfs capacity, 32 control planes ran cleanly and the 33rd was refused by the scheduler. Failure at capacity becomes Pending, as it is for KubeVirt.
2. **The cap is only as good as its setting.** Slots must be below `tmpfs size / touched memory per VM` (here 36), and the figure depends on the touched
   memory staying near 600 MB. A control plane that touches more (heavy load: a guest can touch up to its 1,440 MB) would fill the tmpfs earlier than
   the slot count predicts [I]. A production design needs a margin or a guard (for example an alert on `/dev/shm` use), not only a count.
3. **Cost of the configuration:** 70% of RAM as tmpfs leaves 5.9 GB for everything else at 36; at 32 slots, 8.3 GB. The tmpfs is host-global, so other
   users of `/dev/shm` on a Kata node compete with the guests.
4. **Kata's density is therefore about 32 per node on this hardware, against 12 for KubeVirt** (KubeVirt not yet design-reviewed). Per control plane
   Kata costs about 609 MiB and 78 m under the scheduler's accounting once overhead is declared.

## Limits

One node, idle control planes, one run per pass (an exploratory comparison, not an exit-gate triple). Tmpfs size 70% was a choice, not an optimum. Slot count 32 was
chosen from the earlier measured 590 MB per VM with a margin of four; it was not tuned. Option B (no virtio-fs) and the other VMMs were not run (see the
design review). The capture of pass 1 is `docs/results/kata-option-a-pass1-capture.txt`.
