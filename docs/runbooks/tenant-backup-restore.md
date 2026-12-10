# Runbook: back up and restore one tenant (A11)

**Status: drilled** (`hack/lab/backup.sh`: backup, damage, restore in 24 s, other tenant unaffected with zero failed requests). Root material (the CAs and service-account
keys) is backed up separately: `root-material-backup.md`. A backup holds the tenant's data in the pool (every object of the tenant cluster), not its Secrets in the management cluster.

**Where backups live.** On lab-host, as files in `/srv/lab-storage/arcology-backups/<id>.json`, written by the backup-store service (`arcology-backupstore.service` on lab-host,
`cmd/backupstore`, port 8480, bearer token in `/etc/arcology-backupstore/token`, copy in the Secret `arcology-backup-store` in `arcology-system`). The manager must be deployed with
`make deploy-lab` (flags `--backup-store-url`, `--backup-store-token-file`); without them backups are kept in memory and lost on restart.

**Back up.** `kubectl -n <ns> annotate vcp <name> arcology.skeptomai.com/backup-now="$(date +%s)" --overwrite` (a new value each time). Then
`kubectl -n <ns> get vcp <name> -o jsonpath='{.status.backup}'` shows `lastBackupID` and `lastBackupTime`; a failure shows in `message` and is retried every 30 s.

**Restore** (for example a namespace was deleted in the tenant).
1. Pick the id (`status.backup.lastBackupID`, or a file name in the backup directory without `.json`).
2. `kubectl -n <ns> annotate vcp <name> arcology.skeptomai.com/restore-from=<id> --overwrite`
3. The controller stops the tenant's replicas, waits until none run (at least 20 s), replaces only this tenant's key range, and starts the replicas again.
   `kubectl -n <ns> get vcp <name> -o jsonpath='{.status.restore}'` goes `Stopping`, `Restoring`, `Completed`. The tenant is unavailable during this (about 30 s in the lab).
4. Remove the annotation afterwards (`kubectl annotate ... arcology.skeptomai.com/restore-from-`), which also lets you restore the same backup again later.

**If the restore fails** (`phase: Failed`, `Stalled` reason `RestoreFailed`): the replicas stay stopped because the data may be half replaced. Read `status.restore.message`
(most often the backup id does not exist or lab-host is unreachable), fix the cause, remove the annotation, set it again. Other tenants are never touched: the driver only works under this tenant's prefix.

**Not covered.** Scheduled backups (`spec.backup` is not acted on yet), retention, restoring into a different control plane or pool, leases (keys with a TTL no longer expire after a restore).
