# Operator guide

Day-two operation of Arcology. Install: [install-guide.md](install-guide.md). Upgrade the controller: [upgrade-guide.md](upgrade-guide.md). Fields: [api-reference.md](api-reference.md).
Every claim cites where it was measured; things not measured are marked.

## What to watch

| Signal | Where | Meaning |
|---|---|---|
| `Ready`, `Available`, `Stalled`, `Paused` conditions on each `VirtualizedControlPlane` | `kubectl get vcp -A` | `Available` is true only when `/readyz` answered 200 *through the endpoint*; `Stalled` has a reason (`UpgradeSkipsVersions`, `UpgradeStalled`, ...) |
| `Ready` and `Full` on each pool | `kubectl get virtualizedcontrolplanedatastores` | `Full` at `maxTenants`, at 80% of `sizeLimitBytes`, or on a storage alarm |
| Prometheus alerts | `config/prometheus/rules/arcology.rules.yaml` (`make test-alerts` runs promtool tests) | eight rules below |
| Grafana dashboard | `config/grafana/arcology-dashboard.json` | tenant counts, time to Available, pool size and maintenance, reconcile errors |

Metrics are served over authenticated HTTPS on :8443; the leader's pod is labelled `arcology.skeptomai.com/leader=true` so a Service can select only it
([runbooks/monitoring.md](runbooks/monitoring.md): the lab wiring, NodePort 30843, a scrape ServiceAccount with GET /metrics only).

## Alerts and runbooks

| Alert | Runbook |
|---|---|
| `ArcologyControlPlaneStalled` | [control-plane-stalled.md](runbooks/control-plane-stalled.md) |
| `ArcologyCertificateExpirySoon` | [certificate-expiry.md](runbooks/certificate-expiry.md) |
| `ArcologyPoolNearSizeLimit` | [datastore-quota.md](runbooks/datastore-quota.md) |
| `ArcologyPoolNearMaxTenants` | [pool-capacity.md](runbooks/pool-capacity.md) |
| `ArcologyTimeToAvailableHigh` | [slow-to-available.md](runbooks/slow-to-available.md) |
| `ArcologyNoLeader` | [controller-down.md](runbooks/controller-down.md) |
| `ArcologyReconcileErrors` | [controller-down.md](runbooks/controller-down.md) |
| `ArcologyPoolMaintenanceSlow` | [pool-capacity.md](runbooks/pool-capacity.md) |

Other runbooks: [pool-failure.md](runbooks/pool-failure.md) (lose one etcd member), [node-drain.md](runbooks/node-drain.md), [tenant-backup-restore.md](runbooks/tenant-backup-restore.md),
[root-material-backup.md](runbooks/root-material-backup.md). Backup/restore and root-material runbooks were written by their author and **not yet followed by a second person**
(the A15 exercise was waived at M13, [outcomes/M13.md](outcomes/M13.md)).

## Controller flags

`--leader-elect` (on in the install manifests), `--metrics-bind-address=:8443`, `--metrics-secure` (default true), `--health-probe-bind-address=:8081`,
`--image-registry` (a pull-through mirror for control plane images; default registry.k8s.io), `--max-concurrent-reconciles`, `--kube-api-qps` (50) and `--kube-api-burst` (100),
`--backup-store-url` and `--backup-store-token-file` (durable per-tenant backups; empty keeps them **in memory, lost on restart**), `--openbao-addr`, `--openbao-mount` (arcology),
`--openbao-token-file`, `--openbao-ca-file` (root-material export; empty disables it and the controller logs that root material is not backed up outside the cluster).
Memory: the manifests set a 512 Mi limit (the 128 Mi default was OOM-killed at 73 tenants created at once, M14).

## Everyday operations

- **Scale** `spec.replicas` (1, 3, 2 kept the API available within the bound in `lifecycle.sh`). **Upgrade** `spec.version`: patch and minor steps; a bad image stalls with the old version still serving.
- **Pause** reconciliation with `spec.paused` or the Cluster API pause annotation; the tenant keeps running.
- **Delete**: `Retain` (default) keeps the tenant's datastore data, `Delete` removes it. Deleting is clean in both (A12).
- **Back up one tenant**: annotate with `arcology.skeptomai.com/backup-now=<id>`; restore with `arcology.skeptomai.com/restore-from=<backup id>` (status shows both). Restore of one tenant did not affect another (A11, 24 s).
- **Certificates** rotate on a live control plane with no outage beyond the bound (A7); the controller reissues before expiry (`status.certificatesExpire`).

## Capacity: what to plan for

Measured on i5-12500 nodes with 32 GB, one control plane = 1 replica at light load ([results/](results/), [outcomes/M14.md](outcomes/M14.md)):

| Backend | Memory idle / loaded | Per node | What happens at the limit |
|---|---|---|---|
| Plain | 265 / 296 MiB | 73 by CPU request (about 55 by use) | scheduler refuses (Pending) |
| Kata | 609 / 628 MiB | 32 clean with a slot cap | **every Kata pod on the node fails together** when `/dev/shm` fills (pelagos#659) |
| KubeVirt | 854 / 918 MiB | 12 by memory request | scheduler refuses; pushing past it with overcommit was **not tested** |

One three-member etcd pool carried 136 idle Plain control planes with flat fsync latency (about 21 MiB of member memory, 11 m CPU, 1.2 MiB database per tenant); one run, one pool.

## Security notes

Read [security-review.md](security-review.md): the controller holds cluster-wide Secret access (tenant namespaces are dynamic); metrics are authenticated but self-signed unless cert-manager is
enabled; the lab NodePort 30843 is a lab wiring. Tenant network isolation: see the note on design versus code in [hosted-control-planes-tutorial.md](hosted-control-planes-tutorial.md).

## Known gaps

pelagos#659 (Kata collapse, open) and #642 (VMM death leaves the sandbox ready) affect the Kata backend on Pelagos; production on containerd was not tested. No heavy-load or
many-tenant-under-load measurement. A real multi-person runbook exercise has not been done.
