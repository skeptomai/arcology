# Runbook: an etcd pool is full or near its quota

**Why this matters.** The etcd quota is pool-wide. One tenant filling its key range makes etcd
raise a `NOSPACE` alarm and refuse writes from **every** tenant until an operator clears it. Reads
keep working. Measured in experiment 37 and again in the driver's L3 test.

**Signals.** Pool condition `Full` with reason `SizeLimitNear` (80% of `sizeLimitBytes`) or
`StorageAlarm`; pool `Ready` False with `NOSPACE` in the message once the alarm is raised;
`arcology_datastore_pool_size_bytes` against `arcology_datastore_pool_size_limit_bytes`; tenant
control planes showing write errors (`database space exceeded`).

**Before the alarm (`SizeLimitNear`).** The controller already stops binding new control planes. Find
the largest tenant (`etcdctl get /tenants/ --prefix --keys-only`, count by prefix), then either move
it to a larger or dedicated pool (a new control plane restored from backup, see M8/M13), delete
data that should not be there, or raise `--quota-backend-bytes` and `sizeLimitBytes` together.
Compaction and defragmentation run hourly; a manual run is safe.

**After the alarm (writes refused).** Operator steps, about two seconds of commands (experiment 37):

1. Identify the offending tenant prefix (largest key range).
2. Delete the offender's data, or a clearly disposable part of it: `etcdctl del --prefix /tenants/<ns>/<name>/<part>`.
3. Compact to the current revision, then defragment every member:
   `etcdctl compact <rev> --physical` and `etcdctl defrag --endpoints=<each member>`.
4. Disarm: `etcdctl alarm disarm`. A tenant cannot do this itself (denied while an alarm is active).
5. Confirm: the pool turns `Ready` again on the next health check (30 s) and writes succeed.

Use the root credentials from the pool's credentials Secret with the gRPC client. Do not use the JSON gateway: it
ignores certificate authentication.

**Afterwards.** Add an alert on `Full`, lower `maxTenants` for the pool if one tenant can dominate,
and consider a request-rate limit on that tenant's apiserver.
