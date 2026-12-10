# D1: The first datastore pool type

**Status:** decided 2026-11-24 (milestone M1). **Decision:** the first pool type is **shared etcd** (a
three-member, mutually authenticated pool). Postgres under kine stays a second driver behind the same
`DataStoreProvisioner` interface.

## Context

Control planes bind to shared datastore pools. The first pool type had to be chosen between shared etcd and
shared Postgres under kine. The datastore pool spike (`experiments/datastore-pool-spike/`, with all raw results and
scripts) ran both against the same workload on the lab cluster: real `kube-apiserver` v1.35.5 tenants, the
same load generator, and the same criteria. Tenant counts went from 1 to 20 at 50 and 150 operations per
second per tenant.

## Evidence (one run each, all [M])

| Criterion | Shared etcd (3 members) | Postgres under kine (1 instance) |
|---|---|---|
| Create p99, 20 tenants at 50/s | **72.6 ms** | 224.9 ms |
| Create p99, 20 tenants at 150/s | **103.8 ms** | 299.4 ms |
| Datastore CPU at 1,000 ops/s | **about 2.8 cores** across three members | **5.99 cores, pinned at the 6-core limit** |
| Per-tenant sidecar | none | kine: about 30 MiB, 20 mCPU idle; tenant pods use about 2x the CPU |
| Lose a member / the primary | about 1 s, 7 to 14 failed requests of about 30,000 | about 10 s, 3,383 failed requests of about 29,000 (no failover: single instance) |
| Noisy neighbour (one tenant, 20 KB writes) | others' p99 +17% to +41% | others' p99 +2% to +7% |
| Maintenance under load | compact plus defragment: 0 errors, one slow second (989 ms worst) | VACUUM: 0 errors, no slow seconds |
| Per-tenant restore | **works**: 0.12 s dump, 0.5 s replace, 9 s downtime, content identical, neighbour untouched | works: `pg_dump`, 12 s downtime, content identical, neighbour untouched |
| Cross-tenant isolation | keys fully isolated; leases protected when keyed; TTL readable | database-level isolation; a tenant can still reach the `postgres` database and see other databases' names (fixable) |
| Per-tenant limits | none | per-role connection limit; per-database size visible; no hard size quota |
| Shared failure mode | **one pool-wide quota: one tenant filling its own prefix blocked every tenant's writes** | not tested; a full disk would hit the instance [I] |

Full tables, caveats and the discarded invalid run are in `experiments/datastore-pool-spike/README.md`.

## Decision and reasons, in order of weight

1. **Density is the goal, and etcd is cheaper.** About half the CPU for the same load, and no sidecar per
   tenant. At 20 tenants Postgres under kine saturated a 6-core allowance.
2. **etcd scales with lower latency.** Create p99 at 20 tenants is 73 ms against 225 ms.
3. **Replication comes with it.** A member loss costs about a second. A replicated Postgres would cost more
   and would be a separate piece of work.
4. **Per-tenant restore is practical on etcd** with a small tool, which was the main argument for Postgres.

Postgres under kine remains the better choice on noisy-neighbour isolation, on per-role limits, and on routine
maintenance, so it stays as a second driver.

## What this decision obliges the pool controller to do (measured, not assumed)

- **Issue and rotate per-tenant client certificates** from the pool's own CA. A real `kube-apiserver`
  authenticates to etcd only with a client certificate; isolation is certificate CN, mapped to an etcd user,
  mapped to a role limited to the tenant's key prefix.
- **Compact and defragment the pool centrally.** The apiserver keeps its compaction key at the root of the
  keyspace, outside its prefix, so a prefix-limited role is denied it and tenants would collide on it. Tenant
  apiservers run with `--etcd-compaction-interval=0`.
- **Take per-tenant backups** by consistent prefix dump, and provide the restore procedure (stop the tenant's
  apiserver, replace its range, start it). Use etcd's gRPC client: the JSON gateway ignores certificate-CN
  authentication.
- **Watch pool size against the quota and alert early.** The quota is pool-wide with no per-tenant limit, so
  a full pool blocks every tenant. Operator recovery (delete the offender's data, compact, defragment,
  disarm) took about 2 s, but only an operator can do it.
- **Keep pools small** (`maxTenants`) to bound the blast radius, and consider request-rate limits on tenant
  apiservers to contain a noisy tenant.

## Risks and caveats

- The comparison is not like for like on replication: etcd is three replicated members, Postgres was a single
  instance. That flatters Postgres on durability and availability.
- One run each, one load generator, shared nodes. Large gaps are meaningful; small ones are not.
- The first Postgres sweep ran at 2 CPUs and was invalid for comparison (the datastore was pinned at its
  limit); the figures above are the 6-CPU rerun, matching the etcd pool's aggregate limits.
- Tenant apiservers had no controller-manager or scheduler, so a real control plane adds load.

## Revisit if

Pool sizes needed for density make the shared quota or noisy-neighbour effects intolerable, a replicated
Postgres offering becomes available, or the tenant mix turns out to need hard per-tenant limits.
