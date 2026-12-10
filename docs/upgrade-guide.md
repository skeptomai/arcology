# Upgrading the controller

This is about upgrading Arcology itself. Upgrading a tenant's Kubernetes version is `spec.version` on the `VirtualizedControlPlane` (patch and minor steps; a two-minor jump is refused
with `Stalled=UpgradeSkipsVersions`).

## Before

1. Read the release notes and [outcomes/](outcomes/) for API changes. The API is `v1alpha1`: **a change can be breaking.** Example: in M9 `status.versions` changed type; objects
   written by older builds needed `kubectl patch vcp NAME --subresource=status --type=json -p '[{"op":"remove","path":"/status/versions"}]'` before the new manager could read them.
2. Check health: all pools `Ready`, no `Stalled` control planes, no firing Arcology alerts.
3. Back up (optional but advised): trigger a backup of the tenants you care about (annotation `backup-now`, see [runbooks/tenant-backup-restore.md](runbooks/tenant-backup-restore.md)) and make
   sure the root material is exported ([runbooks/root-material-backup.md](runbooks/root-material-backup.md)).

## Upgrade

1. `make install` (or `kubectl apply -f` the new CRDs) first: the CRD schema may gain fields; the old controller ignores them.
2. Roll the controller: `make deploy IMG=<new image>`. The Deployment has two replicas with leader election and a PodDisruptionBudget; the leader is replaced and the other takes over
   (measured: leader failover 18 s, 0 failed tenant requests, [outcomes/M13.md](outcomes/M13.md)).
3. Running tenants do not depend on the controller: with the controller stopped for ten minutes every tenant API stayed available (criterion A8). Tenants' control plane images do not change
   unless `spec.version` does.
4. Check: `kubectl get vcp -A` all `Ready`; `kubectl -n arcology-system logs deploy/arcology-controller-manager` has no repeated errors.

## Rollback

Redeploy the previous image. If the new version wrote status fields the old one cannot read, clear them as in "Before" item 1. The CRD is not rolled back (the old schema is a subset, the extra
fields are pruned on the next write).

## Not verified

No controller-to-controller upgrade has been rehearsed across a released version (there is only one, `v0.1.0`); the procedure above is the design, exercised piecewise by the M13 failover and
static-stability tests.
