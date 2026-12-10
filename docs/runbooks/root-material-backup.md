# Runbook: root material (CA and service-account keys) backup and restore

**Why.** The cluster CAs and service-account signing keys cannot be regenerated: losing them strands every tenant cluster (workers stop trusting the endpoint). They are backed up outside the management cluster, into OpenBao.

**Status: implemented and drilled (2026-11-28, `hack/lab/rootmaterial.sh`, 23 of 23 checks passed).** Backup is the controller's export hook into OpenBao (`--openbao-addr`, `--openbao-token-file`, `--openbao-ca-file`, overlay `config/lab-openbao`); restore is `hack/openbao/restore-root-material.sh`. The OpenBao is the in-cluster one: a backup there survives a controller or tenant mistake, **not the loss of the whole cluster**.

**Backup.** Run by the controller's export hook (see the M13 outcome for the exact path): for each control plane, the CA certificate and key, the front-proxy CA and the service-account key pair go to OpenBao under `arcology/<namespace>/<name>/`.

**Restore.** Pause the control plane first: `kubectl -n <ns> annotate vcp <name> cluster.x-k8s.io/paused=true`. If it is not paused, the controller mints a new CA the moment the old Secret is gone, and a new CA strands every worker. Then run `hack/openbao/restore-root-material.sh <namespace> <name>`: it recreates `<name>-ca`, `<name>-proxy` and `<name>-sa` (type `cluster.x-k8s.io/secret`, the cluster-name and managed-by labels) from `arcology/<namespace>/<name>/` and never overwrites a Secret that exists (`FORCE=1` to replace). Remove the pause annotation: the controller adopts the restored CA, service-account key and front-proxy CA and reissues only the leaf certificates. Verify with a worker or the saved admin credentials: they must still validate the serving certificate and authenticate, with no change on the worker.

**What the drill showed** (two disposable tenants, one restored, one control left unrestored): the OpenBao copies equal the Secrets; after the loss and a restore the CA certificate, front-proxy CA and service-account key equal the originals; the controller then issued a new API server serving certificate from the restored CA and the API server served it within 6 s; the original CA and original admin credentials still worked; the control tenant got a new CA and the original credentials were rejected. Control plane back and checked 17 s after unpausing.

**Limits.**
- Only the root Secrets are backed up (CA, front-proxy CA, service-account pair). Leaf certificates, kubeconfigs and the join token are reissued by the controller.
- The OpenBao token is a copy in Secret `arcology-openbao` (keys `token`, `ca.crt`): the `ca.crt` goes stale if the internal CA is rotated (exports then fail with "unknown authority"; see home-network/openbao.md).
- The restore script reads with the scoped token (`~/.config/arcology/openbao-token`); the token cannot delete a backup by design.
- Not drilled: restoring into a different cluster (whole-cluster loss), and a restore while workers are connected (the drill used saved client credentials as the stand-in for a worker).
