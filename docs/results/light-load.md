# M14: light-load measurement, Plain, Kata and KubeVirt

Measured 2026-12-02 by `hack/lab/lightload.sh` (load generator `hack/lab/loadgen.py`), one control plane at a time on the shared `lab-pool`, three
runs per backend. Plain and KubeVirt on lab-node8 (12 cores, 32 GB), Kata on lab-node9, Pelagos 0.65.119, Kubernetes v1.35.5 tenants. Raw tables and logs:
`hack/lab/results/lightload-{Plain,Kata,KubeVirt}-*`. [M] = measured here.

## What "light load" means here

For each run: create one one-replica control plane, wait for Ready, settle 45 s, record 90 s idle (kubelet working set and CPU of the tenant's pods,
sampled every 15 s), then run the load for 240 s while sampling every 15 s. The load is **40 requests per second, steady**: four workers each loop
over create, get, list (limit 50), update and delete of a ConfigMap, plus one watch kept open on ConfigMaps. About 9,600 requests per run. It is
what a lightly used cluster's API sees, not a stress test; it was chosen to be repeatable and to move the control plane off idle without
saturating it. Every run completed with **zero errors** (28,803 requests per backend).

## Results [M]

Means of three runs, with the range in brackets.

| Per control plane | Plain | Kata | KubeVirt |
|---|---|---|---|
| Time to Ready | 10 s (10-11) | 16 s (15-16) | 45 s (44-46) |
| Memory idle | 265 MiB (257-277) | 609 MiB (603-619) | 854 MiB (843-860) |
| Memory under load, mean (peak) | 296 MiB (312) | 628 MiB (643) | 918 MiB (938) |
| CPU idle | 38 m (36-41) | 67 m (62-70) | 74 m (72-77) |
| CPU under load, mean (peak) | 188 m (224) | 220 m (246) | 228 m (253) |
| Request latency p50 / p95 / p99 | 10.5 / 20.8 / 25.3 ms | 12.9 / 24.3 / 29.3 ms | 13.7 / 25.0 / 30.3 ms |
| Errors | 0 | 0 | 0 |

The spread between runs is small (memory within about 5%, CPU within about 5%, latency within 1 ms), so the differences between backends are real
at this load.

## What it shows

1. **The idle ordering holds under load, and the gaps narrow in CPU.** Memory: Kata is about 2.1 times Plain and KubeVirt about 3.1 times, as at idle.
   CPU under load is much closer (188, 220 and 228 m): the API work dominates, not the runtime. Latency differs by only 4 to 5 ms at p99; none of the
   three is a bottleneck at this rate.
2. **Light load costs about 30 to 65 MiB and 150 m of CPU.** Memory grows by 31 MiB (Plain), 19 MiB (Kata) and 64 MiB (KubeVirt). CPU rises about five
   times for Plain (38 to 188 m), 3.3 times for Kata and 3.1 times for KubeVirt, because most of the CPU is the API server's.
3. **The idle-based density ceilings are optimistic.** Plain requests 135 m CPU per pod and the 73-per-node ceiling came from those requests; under
   this light load a control plane uses **about 188 m, 1.4 times its request**. At 73 per node and this load the node would need about 13.7 cores of
   a 12-core machine. The practical Plain ceiling under light load is therefore nearer 50 to 60 per node by CPU, not 73. (Extrapolated from one
   tenant's usage; not measured at 73 under load, so treat it as an estimate.) KubeVirt's pod requests about 202 m and uses 228 m (1.1 times), so its
   ceiling moves least.
4. **Kata's requests understate its real memory by 1.8 times, because the RuntimeClass declares no overhead.** `kubectl get runtimeclass
   arcology-kata` shows an empty `overhead`, so the scheduler counts only the containers' requests (352 MiB) while the pod's working set is 609 to
   628 MiB. Kubernetes' own mechanism for this is `RuntimeClass.overhead.podFixed`; setting it (about 350 MiB of memory, measured as 609 - 265 = 344
   MiB at idle, and some CPU) would make the scheduler account for the microVM. Without it a requests-based fit for Kata (about 85 per node by
   memory request) would overcommit memory long before reaching it; in practice the `/dev/shm` cap (25 per node by default) bit first.
   This is a recommendation for `hack/envs/kata-node/install.sh`; it has not been applied or tested.

## The Kata memory-limit factor (open M14 item)

The Kata backend gives each container a memory limit of 4 times its request, because Kata sizes the guest from the pod's limits (limits 1 GiB,
256 MiB and 128 MiB; a guest of about 1,440 MB). **Measured use is 609 MiB at idle and 643 MiB at peak under light load, about 2.2 times below the
guest size.** Because only touched pages occupy the guest's memory file (shared memory grew about 590 MB per control plane, not 1,440 MB), the factor
sets the guest's maximum, not the density cost: lowering it would not make more control planes fit by use, it would only cut the headroom before
the guest runs out of memory. A factor of 2 (a guest of about 720 MB) would leave under 12% headroom over the light-load peak, which is too little
for a control plane under heavier load; a factor of 3 (about 1,060 MB) leaves 1.6 times. **Recommendation: keep 4**, and revisit only with a heavier
load run that shows the guest's peak. It is a headroom setting, not a density lever; the density levers are the per-pod requests (or the
RuntimeClass overhead) and the `/dev/shm` size.

## Limits of this measurement

- **Light means light.** 40 requests per second on one tenant; no concurrent tenants (so no neighbour effects, and the pool had only 4 tenants), no
  large objects, no controller churn, no real workers. Heavier or many-tenant load may reorder the CPU numbers.
- **One node per backend.** Plain and KubeVirt on lab-node8, Kata on lab-node9 (the only Kata node). The two nodes are the same hardware class but not the same
  machine.
- **Working set, not guest view.** For Kata and KubeVirt it is the pod's working set as the kubelet reports it, which includes the VM's touched
  memory but not the guest's own accounting.
- **The pool cost per tenant under load** (database growth 3 to 4 MiB per 240 s run at this write rate) is recorded in the CSVs but is dominated by
  the load generator's ConfigMap writes and by compaction between runs (the database size drops between some runs), so it is not a per-tenant cost.
