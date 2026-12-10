# Runbook: a control plane is Stalled

**Alert:** `ArcologyControlPlaneStalled` (a `Stalled` condition True for 15 minutes). **Time to recover:** record it in the drill table at the end.

**What it means.** The controller found a problem that retrying will not fix and stopped retrying hot. The running control plane, if any, keeps serving (static stability). Nothing is lost.

**Find the reason.**
1. `kubectl -n <ns> get vcp <name> -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'`
2. The `Stalled` reason names the cause. The common ones and what to do:

| Reason | Cause | Fix |
|---|---|---|
| `UpgradeSkipsVersions` | the spec asks for a jump of more than one minor version | put `spec.version` back, then step one minor at a time |
| `UpgradeStalled` | the new version's pods do not become ready (bad image, crash) | `kubectl -n <ns> describe pod`, fix or revert `spec.version`; the old version keeps serving, the rollout resumes by itself |
| `DataStoreNotReady` / pool reasons | the pool is not Ready or is full | follow `datastore-quota.md` or `pool-failure.md` |
| certificate or PKI reasons | a Secret was deleted or edited by hand | follow `certificate-expiry.md` (restore from root material backup if the CA is gone) |

3. Look at events: `kubectl -n <ns> get events --sort-by=.lastTimestamp | tail -20`, and the controller log: `kubectl -n arcology-system logs deploy/arcology-controller-manager | grep <name>`.

**Clear it.** Fix the cause. The controller reconciles again on the next change or within a minute; `Stalled` disappears by itself. Do not delete the control plane to "reset" it: that deletes tenant data if `deletePolicy` is `Delete`.

**Escalate** if the reason is not in the table: collect the condition message, events and controller log and file a Forgejo issue.
