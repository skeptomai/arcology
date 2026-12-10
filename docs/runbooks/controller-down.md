# Runbook: the controller is down, has no leader, or keeps failing

**Alerts:** `ArcologyNoLeader`, `ArcologyReconcileErrors`.

**First, what does NOT happen.** Running control planes keep serving without the controller (static stability, test A8). Only changes (scale, upgrade, create, delete) and certificate renewal wait. There is time to fix this calmly.

**No leader.** (`ArcologyNoLeader` fires when Prometheus gets no answer from the leader: the `arcology-metrics-leader` Service only has an endpoint while some pod carries the label `arcology.skeptomai.com/leader=true`; check `kubectl -n arcology-system get pods -L arcology.skeptomai.com/leader`.)
1. `kubectl -n arcology-system get pods -o wide` : two replicas should run on different nodes. With one replica dead the other becomes leader within the lease duration (15 s by default).
2. `kubectl -n arcology-system get lease` : the holder identity should name a running pod.
3. If no pod runs: `kubectl -n arcology-system describe deploy arcology-controller-manager`, then `kubectl -n arcology-system rollout restart deploy/arcology-controller-manager`.
4. If pods run but nobody leads: check RBAC for leases (`kubectl auth can-i update leases -n arcology-system --as system:serviceaccount:arcology-system:arcology-controller-manager`) and the API server's health.

**Reconcile errors.**
1. `kubectl -n arcology-system logs deploy/arcology-controller-manager --tail=200 | grep -i error` : the error names the object.
2. One object failing: see `control-plane-stalled.md`. Every object failing: look at the API server and at the datastore pool (`pool-failure.md`).
3. A bad deploy: roll back with `kubectl -n arcology-system rollout undo deploy/arcology-controller-manager`.
