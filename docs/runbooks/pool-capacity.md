# Runbook: a datastore pool has almost no tenant slots left

**Alert:** `ArcologyPoolNearMaxTenants` (90% or more of `maxTenants` in use).

**What it means.** The pool stops binding new control planes at `maxTenants`; existing ones are unaffected. A new control plane would wait with a pool-full reason.

**Steps.**
1. `kubectl get virtualizedcontrolplanedatastore` shows `TENANTS` and `MAX`.
2. Either add another pool (copy the existing pool object with a new name and point new control planes at it with `spec.dataStoreRef`), or raise `maxTenants` if the pool's size and quota allow it (check `ArcologyPoolNearSizeLimit` and `datastore-quota.md` first: tenant count and database size both matter).
3. Do not move an existing control plane between pools by editing `dataStoreRef`: it is immutable. Use backup and restore (`tenant-backup-restore.md`) into the new pool.
