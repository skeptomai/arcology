# Runbook: a node is drained or killed under tenant control planes

**What happens by design.** Each backend declares it:
- **Plain and Kata:** the pod is evicted respecting the PodDisruptionBudget (replicas 2 or more keep one up); with one replica a drain waits or the tenant restarts elsewhere in seconds to a minute. A killed node: the pod is rescheduled after the node is marked unreachable.
- **KubeVirt:** `spec.virtualization.kubeVirt.evictionStrategy` decides. The default `None` evicts the VM's pod and the VM starts again on another node (about one guest boot, under a minute in the lab), while the PodDisruptionBudget keeps another replica serving. `LiveMigrate` or `LiveMigrateIfPossible` make KubeVirt migrate the VM first; that needs storage and a network a VM can be migrated with, and otherwise the drain BLOCKS until its timeout (seen in the lab, drill `hack/lab/drain.sh`).

**Steps.**
1. Before a planned drain: `kubectl get pdb -A`; a PDB at 0 allowed disruptions blocks the drain, which is the intended protection.
2. After the node returns: `kubectl uncordon <node>`; nothing to do for tenants.
3. If a Kata tenant stays Pending after its node died: Kata tenants are pinned to a Kata node (`spec.virtualization.kata.nodeSelector`); with a single Kata node in the lab they wait for it. Bring the node back.
