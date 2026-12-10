# Plain backend: hardening gaps

Status: working notes, 2026-11-30. Written from a read of `internal/backend/plain/plain.go` and
`internal/render/render.go` plus a search of the repo for security and scheduling settings. Nothing
here was run against a cluster; items marked **[verify]** need a check before anyone relies on them.

## Why this note exists

The Plain backend runs each hosted control plane (kube-apiserver, kube-controller-manager and
kube-scheduler in one pod, decision D8) as an ordinary Deployment. It is the densest backend
(73 per node measured, against 12 for KubeVirt) and the baseline for every comparison. The design
says "the plain backend is not a candidate" (`docs/design.md`), because it gives up the separate
guest kernel that the VM backends provide. This note lists what would have to be added for Plain to
be considered as the backend, so the decision can be made on a list and not on a feeling.

The goal stays density. Nothing below is about making tenants unrelated to each other; it is about
limiting what a compromised or misbehaving control plane pod can do to the host and its neighbours,
which is what the guest kernel was bounding.

## What Plain already does

| Setting | Where | Effect |
|---|---|---|
| `AutomountServiceAccountToken: false` | `plain.go:234` | The pod gets no token for the management cluster's API. |
| `EnableServiceLinks: false` | `plain.go:235` | No service environment variables from the namespace. |
| Secret volumes mounted `ReadOnly`, per-key where a component needs only some keys | `plain.go:223` | A component sees only the key material it needs. |
| One Deployment, rolling update with `maxUnavailable 0` and surge 1, progress deadline 180 s | `plain.go` Reconcile | A bad new version does not replace a good one. |
| PodDisruptionBudget, `maxUnavailable 1` | `plain.go:178` | Drains proceed one replica at a time. |
| Placement through `nodeSelector` | `plain.go` `plainNodeSelector` | Operator can keep tenants off chosen nodes. |
| Tenant API exposure through LoadBalancer, ClusterIP or **SharedSNI** | `internal/endpoint` | One shared address can serve many tenants, so the 11-address MetalLB pool is not a ceiling. |
| Datastore access by per-tenant credentials and key prefix in a shared pool | `internal/datastore`, `render.go` | Same for every backend. |

## Gaps

Priority: **P1** should be done before Plain hosts anything that matters; **P2** is needed for
density to be safe at scale; **P3** is polish.

### P1-1. No pod or container securityContext

The pod spec built in `podTemplate` sets no `securityContext` at pod or container level. Whether the
processes run as root, can gain privileges, keep Linux capabilities or have a writable root
filesystem is decided by the image defaults and the runtime defaults. The controller's own
manifest (`config/manager/manager.yaml`) does set `runAsNonRoot`, a seccomp profile and
`readOnlyRootFilesystem`, so the project already knows the pattern; it is just not applied to tenants.

- Add: `runAsNonRoot: true`, a fixed non-zero `runAsUser`, `seccompProfile: RuntimeDefault`,
  `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]`, `readOnlyRootFilesystem: true`
  (with an `emptyDir` for any path a component writes, **[verify]** which paths those are).
- **[verify]** Whether the upstream `registry.k8s.io` control plane images run as root by default and
  whether they read the secret volumes with a non-root UID (mounted secret files default to mode 0644,
  so likely yes, but the private keys need `defaultMode` and `fsGroup` checked).
- Note `--allow-privileged=true` on the hosted apiserver (`render.go:155`) is about the tenant's
  own workloads, not this pod, but it is worth a deliberate decision.
- Test: golden render test for the pod spec; suite step that runs the tenant pod under a
  `restricted` Pod Security Admission namespace label and checks it is admitted and Ready.

### P1-2. No per-tenant NetworkPolicy

The design says each control plane gets its own namespace with a default-deny network policy (`docs/design.md`, cross-cutting behaviour), but a search of the code found nothing that creates either: nothing in the repo creates a NetworkPolicy for tenant namespaces (the only one is the controller's
metrics policy, `config/network-policy/`). Under Cilium a tenant pod can reach any other pod,
including the other tenants' control planes, the shared etcd pool and the management API server.
(The design notes call the datastore protected by credentials, which holds, but the network path is
open.)

- Add per tenant namespace: default deny; allow ingress to 6443 from the endpoint mode's sources
  (LoadBalancer or SharedSNI proxy, or the workers); allow egress only to DNS, the datastore pool
  endpoints and, if needed, the tenant's kubelets.
- Cilium quirk: any namespace with a NetworkPolicy also needs the `allow-kubelet-probes`
  CiliumNetworkPolicy (`docs/cilium.md`, `manifests/cilium-netpols/`), or probes are blocked. This
  must be part of the same change, not a follow-up.
- Test: a suite step that tries a connection from tenant A's pod to tenant B's apiserver and to the
  management API, and expects both to fail while A's own workers still join.

### P1-3. No resource limits by default

`render.go` `tune` sets **requests only** (the density doc: 135m CPU and 352Mi requested, about
41m and 270Mi used) unless the user overrides `resources`. Without limits one tenant can use all of
a node's CPU or memory and starve its neighbours, and an OOM kill chooses by QoS class (Burstable
pods are chosen before Guaranteed ones).

- Decide a default: memory limit with headroom over the measured 270 MiB (memory limits are the
  important one, because it is what protects the node); CPU limits are debatable (throttling
  affects API latency), so start with a memory limit only.
- Revisit the requests: they set the density ceiling (73 per node), not actual use. Lowering
  CPU requests raises the ceiling and is the cheapest density gain available. Measure first.
- Test: the density sweep again with the new defaults, and a deliberate memory-hog tenant.

### P2-1. Soft spread only, no anti-affinity, no priority

Topology spread uses `ScheduleAnyway` (`plain.go:237`), so replicas of one tenant can land on the
same node, and there is no `PriorityClass`. With replicas greater than 1, losing one node can
take a whole tenant down; under node pressure the control planes are evicted in the same
order as any other pod.

- Use `DoNotSchedule` (or required anti-affinity) when `replicas > 1` and the node count allows;
  keep soft spread for single-replica tenants.
- Add a PriorityClass for control plane pods, higher than ordinary workloads on the same nodes.
- Test: a 3-replica tenant, kill a node, tenant stays Available; drain test (the suite already has
  drain and kill drills in `hack/lab/drills.sh`).

### P2-2. No per-namespace ResourceQuota or LimitRange

Nothing stops a tenant namespace from growing beyond its intended pods (a controller bug or a
manual edit). A ResourceQuota per tenant namespace, sized for its replicas, bounds that.

### P2-3. Shared kernel exposure beyond the tenant pod

Plain pods on the same node share the kernel, the container runtime and host resources such as
`/dev/shm` and inotify limits. Both of those were measured as limits on this cluster (inotify was
tested and ruled out as the Plain ceiling; `/dev/shm` is the current Kata lead, runs E and F). Any
host-wide limit is shared by every tenant on the node. Record such limits as a node-level
capacity check in preflight.

### P2-4. Failure handling for a single replica

A one-replica tenant is down during a node drain, a node failure or a rolling update (the PDB lets a
drain proceed). KubeVirt can live-migrate and Kata/KubeVirt restart the VM; Plain only
reschedules. Document the recovery time (pod restart was measured at about 15 s) and decide
whether single-replica Plain is acceptable for any tenant class.

### P3. Smaller items

- Mounted secrets reach a running pod through the kubelet in about a minute (the backend
  declares `LiveMaterialUpdate: true`); fine, but it means a rotation window that depends on
  kubelet sync, not on an event.
- `--bind-address=0.0.0.0` on all three components (`render.go:49`). Reachability is then
  decided by NetworkPolicy (P1-2), which makes that item load-bearing.
- Pod Security Admission labels on tenant namespaces (`pod-security.kubernetes.io/enforce:
  restricted`) once P1-1 lands, so a regression is rejected at admission.
- Supply chain: images come from `registry.k8s.io` or a mirror by tag; pin by digest for
  production.

## Order of work

1. P1-1 and P1-2 together (they need each other: a hardened pod with open networking, or the
   reverse, is half a fix), with their golden and suite tests.
2. P1-3 limits, then re-run the density sweep to see what the limits and any lower requests do to
   the 73-per-node figure.
3. P2 items as the tenant count grows.

Then re-run the comparison (Plain, Kata, KubeVirt) with the hardened Plain pod, so that the
difference being measured is the guest kernel and not a missing securityContext.

## What this does not settle

Even fully hardened, a Plain pod shares the host kernel. A kernel or runtime escape reaches the
host and its other tenants, which a guest kernel contains. Whether that residual risk is
acceptable for a given tenant is the decision this list is meant to inform. It is also the
reason the Kata and KubeVirt backends exist, and why the density comparison should always be
read together with what each approach does and does not bound.
