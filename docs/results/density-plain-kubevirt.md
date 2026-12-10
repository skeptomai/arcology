# M14 density sweep: Plain and KubeVirt on lab-node8, Kata on lab-node9 (Kata partial, see its section)

Measured 2026-11-29 on lab-node8 (12 cores, 32 GB, Pelagos 0.65.119), one-replica control planes (Kubernetes v1.35.5) on the shared 3-member etcd pool `lab-pool`, by `hack/lab/density.sh`.
Per-control-plane numbers are the kubelet's working set and CPU for the tenant's pods, divided by the number Ready, taken 60-90 s after each step. Raw logs and tables: `hack/lab/results/density-*`. [M] = measured here.

## Result

| | Plain | KubeVirt |
|---|---|---|
| Control planes per node, as the scheduler allows | **73** [M] (3 sweeps stopped at 73; one capped at 60) | **12** [M] (3 of 3 sweeps) |
| What stops it | CPU **requests**: 135m per pod, lab-node8 has 9937m left (73.6) | memory **requests**: about 2072Mi per VM pod, 96% of lab-node8 requested |
| Memory in use per control plane | about 270 MiB (267-271) [M] | about 893 MiB (891-895 at N=12) [M] |
| CPU in use per control plane (idle) | about 41 m (40-44) [M] | about 83 m (83-84) [M] |
| Time to Available (p50 / slowest at the largest step) | 15-20 s / 30-33 s [M] | 44-46 s / 48-52 s [M] |
| Node disk per control plane | about 1 MiB [M] | about 8 MiB [M] |
| Shared pool memory per tenant | roughly 5-25 MiB, noisy [M] | roughly 5-10 MiB, noisy [M] |
| Controller (leader) memory at the largest step | up to 170 MiB at 73 [M] | up to 103 MiB at 12 [M] |

Spread across runs is small: Plain memory 267-271 MiB, KubeVirt 891-895 MiB; both backends stopped at the same number in every run that was not capped.

## What the numbers mean

- **The per-node ceilings above are set by declared resource requests, not by what the hardware can do.** Plain requests 135m CPU and 352Mi per pod but uses about 41m and 270Mi; a KubeVirt VM pod requests about 202m and 2072Mi (guest memory 1792Mi) but uses about 83m and 893Mi.
  Ipc8 still had about 6.8 GiB free at 73 Plain control planes and 16 GiB free at 12 KubeVirt ones.
  By actual use, and extrapolating from the measured slope (not measured), memory alone would allow roughly 90 Plain or roughly 28 KubeVirt control planes on a 32 GB node. Lowering the requests would raise both ceilings; the ratio of Plain to KubeVirt is about 3.3x by use and about 6x by request.
- Plain was first thought to stop at 73 because of inotify limits. That was tested and **refuted** (the limit was raised from 128 to 1024 temporarily, runtime only, and restored; the sweep still stopped at 73). The cause was confirmed with a probe of 80 pause pods requesting 135m each: 73 Running, 7 Pending "Insufficient cpu", node CPU requests 99%.
- Time to Available for KubeVirt is about 3x Plain's, and it grows slowly with load on both.

## Problems found while measuring

- The first sweep OOMKilled both Arcology controller replicas while it deleted 73 control planes (limit was 128Mi, the kubebuilder default). Raised to 512Mi (request 128Mi); later sweeps peaked at 170 MiB and had no restarts. Commit d38b991.
- Namespace deletion after a sweep takes several minutes while Replicasets and Services are garbage collected; it finished by itself every time and left nothing behind.

## Limits of these measurements (what is NOT shown)

- One node (lab-node8), one datastore pool, idle control planes only. **There is no "light load" measurement yet**, which the plan lists; the numbers are idle.
- **Kata is not measured** (it needs lab-node9, which is held for the Pelagos cold-start evidence of 2026-11-30). The scorecard cannot be re-scored for Kata, and G14 needs tables for every backend.
- Memory is the pod's working set as the kubelet reports it; for KubeVirt that is the virt-launcher pod including the guest's touched memory, not the guest's own view.
- Pool memory per tenant is noisy (metrics move up and down between steps; etcd's memory does not shrink after tenants are deleted) and is not a clean per-tenant cost. The datastore pool's own maximum (its `maxTenants`, and etcd size limits) was not pushed.
- Raw data glitches: Plain run of 15:13 has one step without a sample (N=30) and one bad disk value; the 17:45 batch of 75 prints "0 control planes Available" because of a harness quirk; the last line of each sweep is a sample taken after the stop and includes the stuck control planes.
- A15/M13 is closed, but the paper's scorecard has not been re-scored yet (task 4 of M14).

## Run list

Plain: `density-Plain-20261129-144822` (step 10, controller OOM), `-151305` (cap 60), `-162046`, `-174545` (75 at once), `-175324` (inotify limit raised). KubeVirt: `density-KubeVirt-20261129-184256`, `-190637`, and `-193026`; smoke runs `-144721` (Plain) and `-183934`.

## Kata on lab-node9 (added 2026-11-29, partial: no clean ceiling)

Same harness, one microVM per control plane pod (three containers per pod), step 4, Available bound 600 s, on lab-node9 (12 cores, 32 GB, Pelagos 0.65.119, Kata runtime-rs with QEMU and virtio-fs). Four sweeps went past 24 (the first, and runs A, B and C of the #659 repro); a 2-control-plane smoke test was clean (`hack/lab/kata-repro.sh`, results in `hack/lab/results/kata-repro-*`).

| Kata, up to 24 control planes | measured |
|---|---|
| Memory in use per control plane (kubelet working set, includes the microVM; checked against node free memory and the QEMU RSS) | about 605-610 MiB [M] |
| CPU in use per control plane (idle) | about 56 m at 2, 68-87 m at 4-24 [M] |
| Time to Available | about 13-15 s at the median, 17-20 s at worst [M] |
| Requests per pod | 135m CPU, 352Mi (same as Plain); limits 1Gi, 256Mi, 128Mi |

**Kata has no clean per-node ceiling on this node: it falls off a cliff.** Every sweep that went that far was clean up to 20 or 24 control planes. The next step (creating 25 to 28, or in the first sweep 21 to 24) did not just leave the new ones Pending: it made the pods that had been Ready fail too (3 of 28 Ready after 600 s in runs A and C, 0 of 28 in run B, 6 of 24 in the first sweep), with load average 20-28 on 12 cores and about 12 GB of memory still free. The failure is pelagos#659's signature: `pelagos-cri` logged "sandbox shim rejected Create" (ENOENT from the guest agent, ttrpc "Request deadline elapsed", "channel closed") and "its shim has rejected 3 consecutive container Creates". The long-lived `cs-kata` control plane also went down each time.
It was **not** changed by raising `create_container_timeout` from 30 to 120 (run B), or by turning on debug logging (run C); the first rejected Create was a deadline in run A and "channel closed" in B and C. So the usable number today is "about 24 Kata control planes per node, then collapse", not a ceiling from requests (CPU requests alone would allow about 66) or memory. It is open until the Pelagos agent has analysed the captures; do not quote 24 as a capacity.

Not shown: whether a slower creation rate (smaller steps, or one at a time) avoids the collapse and how many steady-state microVMs the node can hold; the sweeps always created 4 at once. Also, lab-node9 is the only Kata node, so this is one node.

## Kata update 2026-11-30: runs D, E and F (the collapse is tied to the /dev/shm cap)

Fresh boot of lab-node9 each time, one control plane at a time (`STEP=1`, next only after the previous is Ready, 600 s bound, `SETTLE=20`), `hack/lab/kata-repro.sh D|E|F`. Raw: `hack/lab/results/kata-repro-{D,E,F}/`, `density-Kata-20261130-*`.

| Run | Change | Clean up to | First failure | `/dev/shm` at the first rejected Create |
|---|---|---|---|---|
| D | one at a time, default 50% `/dev/shm` (15626 MB) | 25 | at 26 | not sampled (shared 15607 MB in the capture) |
| E | as D, plus limits sampled at N=10, 20, 22 and up | 25 | at 26 | 16G used, 0 avail |
| F | as E, `/dev/shm` remounted `size=70%` (21876 MB), reverted afterwards | **36** | at 37 | 22G used, 0 avail |

- **One at a time does not avoid the collapse** (run D): same cliff as the 4-at-a-time runs A to C, so it is not concurrent creation. Load average was 18 at the first reject; CPU PSI some avg10 was about 1 until then.
- **Guest RAM is file-backed on `/dev/shm`** (`memory-backend-file,mem-path=/dev/shm,share=on`, found by the Pelagos agent in the QEMU command line). Shared memory grows linearly, about 590 MB per control plane (E: 6476 MB at N=10, 12392 at 20, 14774 at 24, 15361 at 25, 15719 at 26). The tmpfs cap is half of RAM by default, so it is exhausted at the 26th control plane while `available` memory is still about 12.9 GB (shared memory is not reclaimable).
- **Raising the cap moved the cliff in proportion** (run F: 21876/15626 x 25 = 35; observed 36 clean, 37 failed with `/dev/shm` at 0 avail and 6.4 GB memory still available). That ties the collapse to the tmpfs filling, not just coincident with it.
- **Ruled out in run E** (sampled at N=10 to 26): inotify instances (29 at every N, limit 128), open files (5452 to 10541 of about 2e9), threads (725 to 1188), mounts, sockets. Raising `create_container_timeout` (run B) and debug logging (run C) changed nothing.
- **Not shown:** the failing system call itself (SIGBUS or ENOSPC) in a guest or log; the last link is still an inference. Whether sizing `/dev/shm` for the number of guests is the right fix, or Pelagos/Kata should not back guest RAM with a size-capped tmpfs, is the Pelagos agent's call. The cap was restored to 50% after run F (verified).
- **So the Kata number is not "about 24":** it is "about `(cap / 590 MB)` per node", 25 at the default cap and 36 at 70%, with a hard collapse (not a graceful Pending) when the cap is hit. The raised cap leaves less memory for everything else (about 6.4 GB available at 37), so the safe size for a production node is a separate question.
