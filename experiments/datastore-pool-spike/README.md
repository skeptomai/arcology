# Datastore pool spike (milestone M1)

Which pool type should the first shared datastore of the Arcology controller be: **shared etcd** or
**shared Postgres under kine**? Both were run against the same workload, with the same criteria, on the
lab cluster. Tracked as milestone M1 of the Arcology plan (issues
#26 to
#29 in the lab-cluster tracker). The decision is recorded as D1 in the
Arcology repository.

**Status: complete (2026-11-24).** Result: shared etcd first; see "Decision" below.

## What was built

| Pool | What it is |
|---|---|
| etcd | Three members (etcd v3.6.17), mutual TLS, pinned to lab-node7 to lab-node9, 2 GiB quota. Tenant isolation: client-certificate CN, mapped to an etcd user, mapped to a role limited to a key prefix |
| Postgres | One Postgres 17 server (single instance, no replication), 6 CPU and 6 GiB limits, one database and one role per tenant, with a kine v0.14.14 sidecar in each tenant pod |

Each tenant is a **real `kube-apiserver` v1.35.5** (not a mock), authenticating to its datastore with its own
credential, using the RBAC authorizer and one static admin token for the load generator.

## Safety

Everything runs in two throwaway namespaces, `spike-dspool` (etcd) and `spike-pg` (Postgres), pinned to the
workers lab-node7 to lab-node9 (the load generator and toolbox on lab-node6). `teardown.sh` removes the etcd one;
`kubectl delete namespace spike-pg` removes the other.

## Scripts

| Script | Purpose |
|---|---|
| `setup-step1.sh`, `gen-certs.sh`, `teardown.sh` | The etcd pool, its PKI (24 tenant certificates) and removal |
| `tenants.sh N` | Scale N tenant apiservers on the etcd pool (also creates the etcd users and roles) |
| `pg/10-postgres.yaml`, `pg/tenants-pg.sh N` | The Postgres pool and N tenant pods (apiserver plus kine) |
| `loadgen/main.go`, `run-load.sh`, `summarize.py` | The shared load generator, its in-cluster runner and the summarizer |
| `sweep.sh`, `pg/sweep-pg.sh` | The scale sweep for each pool |
| `events.sh`, `pg/events-pg.sh`, `with-event.sh` | Maintenance and failure events injected during load |
| `step2-isolation.sh`, `step4a-quota.sh`, `pg/isolation-pg.sh` | Isolation and quota probes |
| `backup-drill-etcd.sh`, `pg/backup-drill-pg.sh`, `tools/` | The per-tenant backup and restore drill |

The workload (`loadgen`): per tenant, a paced mix of create (40%), get (25%), update (20%), list (10%) and
delete (5%) on ConfigMaps of 1 KB, 4 workers, plus a watch measuring create-to-event lag. Each run is 10 s
warmup and 60 s measured, starting from an empty namespace. Results are in `results/`.

## Results

All numbers are one run each [M]. Latency is create p99 in milliseconds unless stated; "50/s" and "150/s" are
operations per second per tenant; every run below completed the full offered load with **0 errors** unless
noted.

### Scale

| Tenants, rate | etcd create p50 / p99 | Postgres+kine create p50 / p99 | etcd other ops p99 (get, update, list, delete) | Postgres other ops p99 |
|---|---|---|---|---|
| 1, 50/s | 10.9 / 20.2 | 21.4 / 26.5 | 15, 19, 16, 21 | 21, 12, 23, 25 |
| 5, 50/s | 16.8 / 28.9 | 28.5 / 39.2 | 31, 27, 98, 39 | 30, 16, 31, 34 |
| 10, 50/s | 21.0 / 36.1 | 38.5 / 57.0 | 43, 31, 107, 53 | 50, 43, 52, 56 |
| 20, 50/s | 24.6 / 72.6 | 40.9 / 224.9 | 85, 77, 115, 121 | 187, 195, 187, 224 |
| 10, 150/s | 22.8 / 44.7 | 24.2 / 137.4 | 60, 43, 87, 85 | 103, 128, 106, 151 |
| 20, 150/s | 26.8 / 103.8 | 41.2 / 299.4 | 125, 106, 134, 162 | 255, 285, 282, 312 |

Postgres in the 1-tenant row ran at 2 CPUs; the 5, 10 and 20 rows ran at 6 CPUs (see the caveats).

### Resource use at 20 tenants, 50/s each (1,000 operations per second in total)

| | etcd pool | Postgres+kine pool |
|---|---|---|
| Datastore CPU | about 2.8 cores across three members (0.8 to 1.2 each) | **5.99 cores, pinned at its 6-core limit** |
| Datastore memory | about 205 MiB per member | 635 MiB |
| Tenant pod CPU | about 230 mCPU | 420 to 555 mCPU (apiserver plus kine) |
| Per-tenant sidecar | none | kine, about 30 MiB and 20 mCPU idle |
| Tenant pod memory | 214 to 265 MiB | 231 to 275 MiB (apiserver plus the kine sidecar) |

### Failure and maintenance events (10 tenants at 50/s, event at +30 s)

| Event | etcd | Postgres+kine |
|---|---|---|
| Maintenance under load | compact plus defragment of all members: 0 errors; worst single request 989 ms, one slow second (defragment took 0.5 to 0.7 s per member on a 100 MB database) | VACUUM ANALYZE of every database: 0 errors; worst single request 131 ms |
| Lose a follower | 7 failed requests of about 30,000, all in one second; worst request 415 ms | not applicable (single instance) |
| Lose the leader or primary | 14 failed requests of about 29,000, all in one second; worst request 1.2 s; self-healed | **3,383 failed requests of about 29,000 over about 10 seconds** (HTTP 500), then recovered by itself; this is a single instance with no failover |

### Noisy neighbour (10 tenants at 50/s; tenant 3 unthrottled, 8 workers, 20 KB objects)

| | etcd | Postgres+kine |
|---|---|---|
| Normal tenants' create p99 (control to noisy) | 36.1 to 42.1 ms (+17%) | 58.8 to 59.8 ms (+2%) |
| Normal tenants' get / delete p99 | +30% / +41% | +7% / +7% |
| Errors | none | none |

### Isolation

| | etcd | Postgres+kine |
|---|---|---|
| Cross-tenant data access | Denied for read, write, list and watch of keys; admin operations denied. Leases holding another tenant's key cannot be listed, revoked or kept alive; a lease's TTL is readable by any tenant and an empty lease can be revoked (harmless) | Denied: no CONNECT on another tenant's database, cannot create roles or drop other databases. A tenant **can** connect to the `postgres` admin database (fixable by revoking PUBLIC connect) and can see the other tenants' database names |
| Per-tenant limits | None in etcd | Per-role connection limit works; per-database size is visible; no hard size quota |
| Shared failure | **One tenant filling its own prefix to 61 MB tripped the pool-wide quota and blocked every other tenant's writes** until an operator deleted, compacted and defragmented (about 2 s of commands); a tenant cannot clear the alarm | Not tested; a full disk would affect the whole instance [I] |

### Per-tenant backup and restore (200 ConfigMaps, 3.4 MB for etcd; tenant 4, neighbour 5)

| | etcd | Postgres+kine |
|---|---|---|
| Method | Consistent single-revision dump of only the tenant's key range with etcd's gRPC client, replay after stopping the tenant's apiserver | `pg_dump` of the tenant's database; drop, recreate and `pg_restore` after stopping the tenant's pod |
| Backup time | 0.12 s | 0.6 s |
| Tenant downtime | 9 s | 12 s |
| Correctness | content digest identical to the original | content digest identical to the original |
| Neighbour | untouched | untouched |
| Needs | a small custom tool (about 100 lines of Go); restored objects get new revisions | standard tools |

### Findings that change the design

1. **`kube-apiserver` authenticates to etcd only with a client certificate** (confirmed with a real apiserver).
   Per-tenant isolation is certificate CN, mapped to an etcd user, mapped to a prefix role. The datastore
   driver's `Bind` must therefore issue per-tenant client certificates from the pool's CA, so the pool needs
   its own CA and rotation.
2. **The apiserver keeps `compact_rev_key` at the ROOT of the keyspace, outside `--etcd-prefix`.** A
   prefix-limited role is denied it ("permission denied" on the first start), and tenants would collide on it
   anyway. Tenant apiservers must run with `--etcd-compaction-interval=0`, and **the pool must compact and
   defragment centrally**. That is a standing duty for the pool controller.
3. **etcd's JSON gateway ignores certificate-CN authentication**, so any tooling must use the gRPC client.
4. **Per-tenant restore on a shared etcd works** (prefix dump and replay), contrary to the earlier inference
   that restoring one tenant means rewinding the whole pool.
5. **The etcd quota is pool-wide with no per-tenant limit**, so containing a tenant needs monitoring and
   automation outside etcd (small pools, alerts, and request-rate limits on the tenant apiserver).
6. **Postgres-under-kine costs about twice the CPU for the same work** and pins a 6-core allowance at only
   1,000 operations per second. Under a 2-core limit it collapsed to about a third of the offered load.

## Caveats on the comparison

- **Replication differs.** The etcd pool is three replicated members; the Postgres pool is one instance. The
  Postgres numbers are therefore optimistic for durability and availability. A replicated Postgres would cost
  more and would be a separate piece of work.
- **Equal CPU needed a rerun.** The first Postgres sweep ran at 2 CPUs and Postgres was pinned at that limit,
  so it was unfair. Those results are kept as `load-pg2cpu-*` and the comparison above uses the 6-CPU rerun
  (matching the etcd pool's 3 x 2 CPU limits). Even then Postgres sat at its ceiling at N=20.
- **One run each**, one load-generator pod, and shared nodes (tenants and pools on lab-node7 to lab-node9). Differences
  of a few milliseconds are not significant; the large gaps (N=20 latency, failure behaviour, CPU) are.
- **An invalid run was discarded.** The first etcd run at N=20 and 150/s reported 6,326 failed creates. They
  were a harness artifact (leftover objects from the previous run caused name collisions because the reset
  was not verified). The load generator now confirms the namespace is empty, and the rerun had 0 errors. The
  invalid result is not kept in the tables.
- Defragmentation was measured on a small database (about 100 MB); with larger ones it blocks longer.
- The tenant apiservers had no controller-manager or scheduler, only the API server, so real control planes
  will add some load.

## Decision

**D1: the first pool type is shared etcd.** Reasons, in order of weight: it scales with lower latency
(create p99 73 ms against 225 ms at 20 tenants), it uses less than half the CPU for the same work (density is
the goal), it is replicated by default (a member loss costs about one second, against about ten seconds for a
single Postgres instance), it needs no per-tenant sidecar, and per-tenant restore works with a small tool.
Postgres-under-kine remains the better answer on noisy-neighbour isolation, per-role limits and routine
maintenance, so the driver interface keeps it as a second implementation. The costs the etcd choice accepts,
and which the pool controller must carry, are in the Arcology repository's `docs/decisions/D1-datastore.md`.

## Teardown

```
bash experiments/datastore-pool-spike/teardown.sh        # the etcd pool and its tenants
kubectl delete namespace spike-pg                           # the Postgres pool and its tenants
```
