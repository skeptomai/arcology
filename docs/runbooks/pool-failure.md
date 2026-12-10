# Runbook: a datastore pool member or the whole pool failed

**Signals.** Pool `Ready` False; tenants answering with errors (`etcdserver: ...`, timeouts); `ArcologyReconcileErrors`.

**What happens by design.** A tenant API server reads and writes the pool through its own key range. With one member of a three-member pool down, etcd keeps quorum and tenants keep working. With quorum lost, tenants fail until the pool is back; their processes keep running and recover on their own.

**Steps.**
1. `kubectl get virtualizedcontrolplanedatastore <pool>` and `kubectl -n <pool namespace> get pods -o wide`.
2. One member down: the pod restarts by itself; if its node is down it stays Pending until the node returns or the PVC is rebound. Nothing else to do. Wait for `Ready`.
3. Quorum lost (two of three, or the only member): bring the nodes back first. Do not delete the PVCs. When the members are up etcd elects a leader by itself.
4. Data loss (all members' volumes gone): restore the pool from its backup (`tenant-backup-restore.md`), then each tenant's root material from `root-material-backup.md` if their Secrets were lost with it.
5. Afterwards: `kubectl -n <ns> get vcp` shows Available again and the tenant's workers reconnect without any action.
