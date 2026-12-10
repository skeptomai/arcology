# M15 security review (first pass, 2026-12-04)

Scope: what the plan asks for in M15 task 2. This is a read of the manifests and `cmd/main.go` plus a scan of live lab objects. It is a first pass; the automated
leak test the plan asks for is not written yet (see "To do").

| Check | Result | Evidence |
|---|---|---|
| Controller pod is restricted | **Pass** | `runAsNonRoot`, `seccompProfile: RuntimeDefault`, `readOnlyRootFilesystem`, `allowPrivilegeEscalation: false`, all capabilities dropped (`config/manager/manager.yaml`) |
| Metrics endpoint authenticated | **Pass** | HTTPS on :8443 by default with `filters.WithAuthenticationAndAuthorization` (`cmd/main.go`); scrape role is a separate ClusterRole (`metrics_reader_role.yaml`) |
| Webhook endpoint authenticated | **Not applicable** | No webhook is enabled (`config/default/kustomization.yaml`, the `../webhook` section is commented out; no `internal/webhook`) |
| No secret material in logs, events, status [M, live scan] | **Pass for what was scanned** | On 2026-12-04: both controller pods' full logs, every Event message in the cluster, all `VirtualizedControlPlane` and datastore objects: 0 matches for PEM private-key headers, bootstrap-token-shaped strings and "bearer ". Limits: a regex scan of one moment, not a test; no search for base64 of key material |
| RBAC least-privilege | **Findings, see below** | `config/rbac/role.yaml` |
| Images pinned | **Partial** | see below |

## Findings

1. **The manager has cluster-wide Secret access** (`get list watch create update patch delete` on `secrets`, `configmaps`, `services`, in a ClusterRole). Tenant
   namespaces are created dynamically, so a fixed per-namespace Role is not possible as built. A compromised controller can read every Secret in the cluster, not only
   its tenants'. Options: document it as an accepted risk with the reason; or require tenants to live in namespaces the operator pre-creates and bind a Role per namespace
   (a design change, so the owner's decision). Also cluster-wide: `deployments` and `poddisruptionbudgets` write, `kubevirt.io virtualmachines` write, `traefik.io
   ingressroutetcps` write, `pods` patch.
2. **The base manifest uses `image: controller:latest`**, and the lab overlay pins a tag (`1e3a1f8`), not a digest. For the release the image must be referenced by digest
   in the published install manifests. The CI runner images already pin every download by SHA-256 (`deploy/ci/README.md`, `deploy/ci-lab/README.md`).
3. **Lab-only cluster-admin:** `ClusterRoleBinding arcology-lab-ci` gives ServiceAccount `arcology-ci/arcology-lab-ci` cluster-admin. This belongs to the staged lab CI runner
   (D9) and must not be in the published install manifests or documented as part of the install. It is not part of `config/`.
4. **The leader NodePort 30843** (`config/prometheus/scrape/leader-service.yaml`) exposes the metrics endpoint on every node's LAN address; it is protected only by the
   token authentication above. Lab-only wiring for lab-host's Prometheus, not part of the default install, but the operator guide should say so.
5. Metrics TLS uses controller-runtime's self-signed certificate unless `config/default/cert_metrics_manager_patch.yaml` (cert-manager) is enabled; Prometheus on lab-host
   scrapes with TLS verification skipped. Acceptable for the lab, to be stated in the operator guide.

## To do before G15

- Write the automated leak test (the plan: "a test greps for it"): create a tenant, collect controller logs, Events and CR status, fail on key-material patterns and on
  the actual join token and CA key bytes of that tenant (a stronger check than shapes).
- Finding 1: **accepted by the owner on 2026-12-04** (cluster-wide Secret access stays; the namespace model does not change for v0.1.0). The install guide and operator guide state it; revisit if a namespaced mode is ever wanted.
- Pin the image by digest in the release manifests (task 4).
