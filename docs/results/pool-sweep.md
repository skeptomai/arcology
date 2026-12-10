# M14: how many control planes one etcd pool carried (pool sweep)

Measured 2026-12-02 by `hack/lab/poolsweep.sh` on a **scratch pool** (`scratch-pool`, a three-member etcd pool built by `setup-pool.sh`, the same
shape as `lab-pool`: etcd v3.6.17, 100m CPU and 256 Mi requested per member, a 2 GiB backend quota, members on lab-node5, lab-node8 and lab-node4). Idle Plain
control planes were added ten at a time, alternating between lab-node8 and lab-node9, each step waiting up to 300 s for all of them to be Ready. After each
step the script recorded the pool's database size, its members' memory and CPU, the etcd write-ahead-log fsync and backend-commit p99 over the step,
a 20 s API probe on the first tenant (20 requests per second, `loadgen.py`) and the cluster API's own `/readyz` time (a guard for the k3s control
plane that shares nodes with the pool). Raw: `hack/lab/results/poolsweep-20261202-194706.{txt,csv}`. [M] = measured here.

## Result [M]

**The pool carried 136 idle control planes without showing a limit.** The sweep stopped at the step from 130 to 140 with 136 of 140 Ready after
300 s. The stop looks like **node capacity, not the pool**: the two nodes (lab-node8, lab-node9) each held about 68 Plain control planes, and Plain's ceiling
by CPU requests was already measured at 73 per node (fewer here, because these nodes also carry the pool's member and other pods). I could not confirm
it: the scheduling events were gone by the time I looked and the nodes had already been emptied. The pool itself reported no `Full`, used 170 MiB
of its 2 GiB quota (8%), and its latencies stayed flat. **So the pool maximum is not found: it is at least 136, and the next limit to meet is the
number of nodes, not etcd.**

| Control planes | DB (MiB) | Members, memory (MiB) / CPU (m), all three | WAL fsync p99 | Backend commit p99 | Probe p50 / p99 | Cluster `/readyz` |
|---:|---:|---:|---:|---:|---:|---:|
| 0 (empty pool) | 0 | 55 / 125 | | | | |
| 10 | 4.4 | 316 / 256 | 16 ms | 32 ms | 9.5 / 23 ms | 72 ms |
| 30 | 15.5 | 719 / 592 | 16 ms | 16 ms | 10.9 / 30 ms | 95 ms |
| 50 | 30.4 | 1,108 / 1,022 | 16 ms | 32 ms | 10.8 / 105 ms | 114 ms |
| 70 | 48.0 | 1,514 / 1,334 | 16 ms | 32 ms | 11.9 / 106 ms | 129 ms |
| 100 | 82.3 | 2,115 / 1,539 | 16 ms | 32 ms | 15.2 / 111 ms | 97 ms |
| 130 | 128.1 | 2,731 / 1,519 | 16 ms | 32 ms | 14.7 / 108 ms | 80 ms |
| 136 | 170.1 | 2,887 / 1,590 | 16 ms | 32 ms | 16.6 / 114 ms | 88 ms |

The fsync and commit figures are histogram bucket upper bounds (the next bucket above 8 ms and 16 ms), so "16 ms" means the p99 fell between 8 and 16 ms.

## What it shows

1. **Pool cost per tenant, measured over the whole sweep:** about **21 MiB of etcd member memory** (2,887 MiB across three members for 136 tenants,
   less the 55 MiB empty pool), about **11 millicores of member CPU** (1,590 m, less the 125 m empty pool, over 136), and about **1.2 MiB of database**
   at the end of the sweep. For orientation, a Plain control plane itself uses about 265 MiB and 38 m idle, so the shared pool adds **about 8% in
   memory and about 30% in CPU** per tenant at this scale. The earlier "pool memory per tenant" figures in the density doc (5 to 25 MiB, noisy) fit
   this.
2. **The datastore's latency did not degrade with count.** WAL fsync stayed at "8 to 16 ms" and backend commit at "16 to 32 ms" from 10 to 136
   tenants. They were already at those values at 10 tenants, so they reflect the disks (the node's storage) and not the load. That is above the 10 ms
   guidance in etcd's documentation for fsync, from the first step on, and is worth knowing for the target hardware.
3. **The probe's tail latency stepped up at about 50 tenants and then stayed there.** p50 stayed at 10 to 17 ms, but p99 went from 23 to 35 ms
   (10 to 40 tenants) to 105 to 115 ms (50 tenants and up). It did not grow further from 50 to 136. I did not find the cause (candidates: the load
   generator's node filling up with control planes, contention on the pool's leader, or the API server's own behaviour); the probe's node (lab-node8) was
   the busiest node. It stayed under 120 ms, but it is a step to understand before quoting a latency figure.
4. **The cluster underneath stayed healthy.** `/readyz` on the cluster API took 50 to 129 ms throughout, so the pool's members (one on lab-node4, which also
   runs the k3s control plane) did not disturb the cluster's own etcd noticeably at this load.
5. **Memory per member is large and unbounded.** About 960 MiB per member at 136 tenants against a 256 Mi request and no limit. At a few hundred
   tenants the members' memory would matter for placement; raise their requests before relying on a pool of that size.

## What this does not show

- **The pool's own maximum.** Not reached; the sweep ended on the nodes. A pool larger than about 140 tenants needs more nodes (or lower per-tenant
  requests) than this sweep had, and then its fsync and quota behaviour at 300 or more tenants is unmeasured.
- **Database growth is not a clean per-tenant figure.** It grew faster later in the sweep (0.4 MiB per tenant per step at 10, over 1.5 MiB at 130)
  and 42 MiB in the last five-minute step. Idle control planes write continuously (leases, events), so growth depends on elapsed time as well as on
  count, and I did not separate the two. The database size equals its in-use size at every step, so there was no free-space slack to read. The pool's
  maintenance (compaction, defragmentation) was not observed here. With a 2 GiB quota this is the figure to watch on a long run.
- **Idle only.** Each control plane did nothing but keep itself alive; a pool shared by tenants under load (the earlier datastore spike measured 20
  tenants at 50 to 150 requests per second) behaves differently.
- **One probe error per step.** The 20 s probe recorded exactly one error in each step from 20 tenants on (about 0.25% of its requests). The error
  kind was not kept in the CSV, so I do not know what it was; it did not grow with the number of control planes.
- **Plain control planes only**, on one node class, with the lab's pool configuration (default `maxTenants` 10 was raised for the sweep).

## Cleanup

The sweep's own cleanup deleted the 136 control planes in 15 s and removed the scratch pool. The namespaces were still terminating at the end of the
run; the control plane namespace took several minutes to go, as in the earlier sweeps. `lab-pool` was not touched and stayed Ready with its three
tenants.
