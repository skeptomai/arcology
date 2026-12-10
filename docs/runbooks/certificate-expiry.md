# Runbook: a control plane certificate is about to expire

**Alert:** `ArcologyCertificateExpirySoon` (earliest certificate expires in under 7 days; rotation should have happened already).

**What it means.** Certificates rotate `rotateBeforeSeconds` before expiry, done by the controller. Under 7 days left means rotation did not happen: the controller is down, paused, or the control plane is stalled. The tenant is fine today and fails at expiry.

**Steps.**
1. Is the controller up and leading? `kubectl -n arcology-system get pods; kubectl -n arcology-system get lease` (see `controller-down.md`).
2. Is the control plane paused? `kubectl -n <ns> get vcp <name> -o jsonpath='{.spec.paused}'` (a paused object is not rotated; unpause it).
3. Is it stalled? See `control-plane-stalled.md`.
4. No manual rotation is needed: once the controller is healthy and the object is not paused, rotation happens on the next reconcile. Check `arcology_control_plane_earliest_certificate_expiry_timestamp_seconds` moved forward.
5. Workers keep trusting the cluster CA, which rotation does not change. If the CA itself is gone, restore the root material: `root-material-backup.md`.
