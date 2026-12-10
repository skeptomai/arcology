# Datastore pools (etcd driver)

How an operator prepares an etcd pool for the controller, and what the controller does with it.
Decision D1 chose shared etcd; see [decisions/D1-datastore.md](decisions/D1-datastore.md).

## What the operator provides

1. A running etcd (three members for a real pool) with **client certificate authentication on**
   (`--client-cert-auth --trusted-ca-file <pool CA>`) and **authentication enabled** (a `root` user
   with the `root` role, then `etcdctl auth enable`). The controller never enables authentication
   or changes etcd's trust: that is a deployment decision.
2. A **credentials Secret** (any namespace, referenced from `spec.credentialsSecretRef`) with keys:
   `ca.crt` and `ca.key` (the CA etcd trusts for client certificates; tenant certificates are issued
   from it), and `root.crt` and `root.key` (a client certificate whose CN is the etcd `root` user).
3. A `VirtualizedControlPlaneDataStore` with `type: Etcd`, `endpoints`, `credentialsSecretRef`,
   `maxTenants`, and, strongly recommended, `sizeLimitBytes` set to the value of
   `--quota-backend-bytes` (etcd cannot report its own quota).

## What the controller does

- **Bind** (per control plane): creates an etcd user and role named `tenant-<namespace>-<name>`,
  limited to `/tenants/<namespace>/<name>/`, issues a client certificate with that CN from the pool CA
  and stores it in the Secret `<name>-datastore` (type `kubernetes.io/tls`, plus `ca.crt`) in the
  control plane's namespace. The tenant apiserver must use `--etcd-prefix=/tenants/<namespace>/<name>`
  and **`--etcd-compaction-interval=0`** (the pool compacts centrally).
- **Release**: deletes the user, role and Secret. With the `Delete` policy it also deletes the data;
  with `Retain` (default) the data stays under the prefix.
- **Health, size and capacity**: `Ready` (members reachable, no alarm), `Full` (at `maxTenants`, at
  80% of `sizeLimitBytes`, or a storage alarm), tenant count, database size, and metrics
  `arcology_datastore_pool_*`.
- **Maintenance**: compacts all history and defragments each member once an hour, recording the
  duration of each step.
- **Backup and restore** (driver level; durable storage arrives in M13): consistent dump of one
  tenant's prefix, and replacement of the range from a dump. Stop the tenant's apiserver first.

## Not done by the controller

- **Pool CA rotation.** The CA belongs to etcd's deployment; rotating it means redeploying etcd's
  trust. Replace `ca.crt`/`ca.key` in the credentials Secret after etcd trusts both CAs and the
  controller reissues tenant certificates on the next reconcile.
- **Creating the etcd members.** Pools are operator-managed workloads (the design: tenant data
  never goes into the management cluster's own etcd).

See [runbooks/datastore-quota.md](runbooks/datastore-quota.md) for the pool-full runbook.
