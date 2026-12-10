---
title: "Arcology Implementation Plan"
subtitle: "A serialized path from the scaffold to a working virtualized control plane"
date: "2026-11-24 (draft for review)"
toc: true
toc-depth: 1
toc-title: "Contents"
numbersections: true
---

# How to read this plan {#sec-read}

This is the plan of record for building Arcology: a controller layer that runs Kubernetes control
planes as virtualized workloads (a Kata microVM or a KubeVirt VM) on a management cluster, to
compress them (fewer resources per control plane, fewer physical hosts). Design lives in
[design.md](design.md); conventions followed are in [conventions.md](conventions.md).

**It is serialized.** Milestones M0 to M15 run in this order. Each has ordered tasks, the tests
that prove them, and an **exit gate**: a checkable condition that must hold before the next
milestone starts. If a gate fails, the plan stops and the failure is fixed or the plan is changed
on purpose, not worked around. Sizes are relative (S, M, L), not durations.

**Evidence labels** match the design note: **[S]** sourced, **[M]** measured here, **[I]**
inferred, **[?]** unverified. Numeric targets are set from measurements in earlier milestones, not
guessed up front; where a number is needed before it can be measured, the plan says which
milestone sets it.

**Every task is done only when** it has tests at the level named, the design note and
`conventions.md` are updated where the task changed or settled something, and a runbook line
exists for any new failure mode.

# What "working" means {#sec-working}

The plan ends in an acceptance run that proves all of these, on each of the Kata and KubeVirt
backends (the Plain backend is the development baseline and also runs the suite):

| # | Acceptance criterion |
|---|---|
| A1 | Applying a datastore pool and a `VirtualizedControlPlane` produces a tenant API that reports `Available=True` and `initialization.controlPlaneInitialized=true` |
| A2 | The tenant API is usable: create namespaces and workloads, and a quick conformance run passes |
| A3 | A real worker node joins the tenant, runs a pod, and `kubectl exec` and `logs` work |
| A4 | Two tenants on one pool cannot see or change each other's data |
| A5 | Scaling replicas 1, 3, 2 keeps the API available within a bound set in M8 |
| A6 | A patch upgrade and a minor upgrade complete with the API available within a bound set in M8 |
| A7 | Certificates rotate on a live control plane with no outage beyond the same bound |
| A8 | With the controller stopped for ten minutes, every tenant API stays available |
| A9 | Killing a replica, or draining its node, recovers without manual action |
| A10 | Losing one datastore pool member is survivable and recovers by the runbook |
| A11 | One tenant can be backed up and restored without affecting others (where the pool type supports it) |
| A12 | Deleting a control plane is clean, and the delete policy (Retain or Delete) is honoured |
| A13 | A Cluster API `Cluster` can reference a `VirtualizedControlPlane` and its conditions are mirrored |
| A14 | Density numbers (footprint per control plane, control planes per node) exist for each backend |
| A15 | Every alert fires in a game day, and each failure mode has a runbook that was followed |

# Test strategy {#sec-tests}

## Levels

| Level | What it tests | Runs where | When |
|---|---|---|---|
| L0 Unit | Pure logic: condition helpers, aggregation, certificate contents, flag rendering (golden files), clock-driven rotation | Anywhere, no cluster | Every change |
| L1 API validation | CRD schema, defaults, CEL rules, scoping, samples, against a real API server | envtest | Every change (exists today: 23 specs) |
| L2 Controller integration | Reconcilers against a real API server with fake backend and fake provisioner | envtest | Every change |
| L3 Driver integration | The etcd (and, if chosen, Postgres) driver against real datastores, including the isolation matrix from experiment 37 | envtest's etcd binary; a Postgres process if needed | Every change |
| L4 Real components | Real `kube-apiserver` (bundled with envtest) running with our rendered flags, our PKI and our datastore binding | Local | Every change from M5 |
| L5 Lab end to end | Whole control planes on the lab cluster, the same suite for every backend | Lab cluster, throwaway namespaces | Nightly and on demand |
| L6 Nested end to end | Kata backend and Cluster API conformance, which the lab runtime cannot host | A k3s VM inside KubeVirt (the experiment 36 recipe) | On demand and before release |
| L7 Reliability and density | Failure injection, static stability, cold start, backup drills, density sweeps | Lab and nested | Per milestone gate and before release |

The end-to-end suite is **parametrized by backend**: one set of scenarios, run once per backend.
A backend is correct when it passes the same scenarios as Plain.

## Environments

| Env | What it is | Used for |
|---|---|---|
| E1 local | envtest: real API server and etcd, no kubelet | L0 to L4 |
| E2 lab | The k3s cluster (lab-node4 to lab-node9), runtime **Pelagos**, KubeVirt v1.8.4 [M, experiments 35 and 36] | Plain and KubeVirt backends, lab end to end |
| E3 nested | A throwaway KubeVirt VM on a lab worker running k3s with containerd and Kata (nested virtualization) | Kata backend, Cluster API conformance |
| E4 worker | A KubeVirt VM running kubelet, used as a real tenant worker node | A3, conformance |
| E5 KWOK | Simulated nodes in a tenant cluster | Scheduler, controller-manager and scale checks without kubelets |

## Facts about this lab that shape the plan

- **The lab runs Pelagos, not containerd [M].** Kata needs a containerd-style shim v2 host, so the
  Kata backend cannot be tested on the lab nodes. It is tested in E3. The production management
  cluster is stated to be containerd [S, stated assumption], so this is a lab limit, not a design limit.
- **No CI runner exists on Forgejo [M]** (only Forgejo itself and an operations runner used for the
  nightly verification). CI is a decision in M0.
- **The load balancer pool is small.** MetalLB hands out `.240` to `.250` and Traefik already uses
  `.240` [S, lab docs]. One address per control plane cannot reach density, so the endpoint strategy
  is a decision in M5.
- **Images are built with Pelagos on the cluster and pushed to the local registry**, never with
  Docker on the workstation. The pattern is `experiments/33-custom-controller-kube-rs/build-job.yaml`.
- **The cluster shuts down at 21:00 and starts at 05:00 [S, `docs/cluster-night-mode.md`].** That is a
  free daily cold-start test, used in M13.
- **Namespaces with a NetworkPolicy need the kubelet-probe allow policy** under Cilium [S, `docs/cilium.md`].

## Blast-radius rules for lab tests

Every lab test runs in its own namespace named `arcology-e2e-<random>`, pinned by node affinity to
the workers lab-node7 to lab-node9 unless a test needs otherwise, with resource limits and a label that a
sweeper uses to delete leftovers. No test touches an existing namespace, a control-plane node's
taints, or the cluster's own etcd. Each cluster-changing step is run deliberately.

## Make targets

`make test` (L0 to L2, fast), `make test-integration` (L3, L4), `make test-lab` (L5),
`make test-nested` (L6), `make test-reliability` (L7), `make acceptance` (the whole proof).

# Order at a glance {#sec-order}

| Milestone | Delivers | Size | Gate in one line |
|-----------|----------------------------------|------|-------------------------------------|
| M0 | Published repo, CI decision, foundations, image build, manager runs on the lab | M | Clean-clone build, manager deploys and holds its lease |
| M1 | The first datastore pool type is decided with data | M | Decision record D1 signed |
| M2 | Shared controller machinery | M | Condition, pause, finalizer and field-manager tests green |
| M3 | PKI stage | M | Real `kube-apiserver` accepts our certificates |
| M4 | Datastore controller and driver | L | Isolation matrix passes through the driver |
| M5 | Render, endpoint decision and endpoint stage | L | Two real apiservers on one pool, endpoints published |
| M6 | Backend interface and Plain backend: first working control plane | L | A1 and A4 on Plain |
| M7 | Status, probe, addons, join material | M | Condition truth tables pass; failure injection recovers |
| M8 | Delete, pause, scale, upgrade, rotation | L | A5, A6, A7, A12 on Plain |
| M9 | Cluster API integration | M | A13 |
| M10 | Real workers and conformance | L | A2 and A3 on Plain |
| M11 | Kata backend | L | Full suite passes on Kata in E3 |
| M12 | KubeVirt backend | L | Full suite passes on KubeVirt in E2 |
| M13 | Reliability and operability | L | A8 to A11 and A15 |
| M14 | Density measurement | M | A14 and the paper's scorecard re-scored |
| M15 | Acceptance and release | M | Whole acceptance run green three times in a row |

# The serial plan {#sec-plan}

## M0: Publish and foundations (size M) {#sec-m0}

**Goal.** A published, buildable project with a decided CI approach, so every later milestone runs
on solid ground.

**Depends on.** Nothing.

**Tasks, in order.**

1. Create the repository on the self-hosted Forgejo and push (needs the owner to create the
   repository or sign in to the password manager; push-to-create is disabled there [M]). Move the
   canonical design note into `docs/design.md`.
2. **Decide D4, CI.** Options: run a Forgejo runner on lab-host as a Pelagos container (Forgejo
   Actions workflows are already scaffolded in `.github/workflows/`); or run the test targets from
   a scheduled job like the existing nightly verification. Until decided, `make ci` is run by hand.
3. Make `make lint` pass, including the custom linter build the scaffold configures.
4. Wire the test levels to the Make targets above, using Ginkgo labels (`envtest`, `lab`,
   `nested`, `reliability`) so each level can be selected.
5. Build the manager image on the cluster with the Pelagos build-job pattern and push it to the
   local registry. Add `make image` that submits that job.
6. Add the install manifests (`config/default`) to deploy the manager into `arcology-system`.
7. Add `hack/sweep-e2e.sh`, which deletes leftover `arcology-e2e-*` namespaces.

**Tests.**

- `make ci` (lint, L0 to L2) passes on a **fresh clone** in an empty directory.
- Image builds on the cluster and pulls on a worker node.
- `make deploy` into `arcology-system` on the lab: the manager pod runs, acquires its leader-election
  lease, serves `/healthz`, `/readyz` and metrics. `make undeploy` leaves no residue (checked with
  a listing of the namespace, CRDs and cluster-scoped objects).

**Exit gate G0.** The three tests above pass, CI decision D4 is recorded, and the repository is
published.

## M1: Datastore pool decision (size M) {#sec-m1}

**Goal.** Choose the first pool type, shared etcd or shared Postgres under kine, using measurements.

**Depends on.** G0. This milestone continues experiment 37 in the `k3s-experiments` repository
(issues #26 to #29 there); its results are copied into `docs/design.md` and
`docs/decisions/D1.md` here.

**Done so far [M].** Shared etcd pool running; key isolation holds; leases protected when keyed;
one tenant at 61 MB tripped the pool-wide quota and blocked every other tenant's writes; operator
recovery took about 2 s.

**Tasks, in order.**

1. Build the **shared load generator** (creates, updates, deletes and watches against a tenant
   API) so both pool types run an identical workload.
2. Run **tenant `kube-apiserver`s** against the etcd pool (per-tenant client certificate, prefix,
   service-account keys): confirm that the apiserver authenticates to etcd only with a client
   certificate, and measure p50 and p99 request latency at N = 1, 5, 10 tenants and upward until it
   degrades.
3. Request-rate **noisy neighbour**: one tenant at a high write rate; effect on the others.
4. Compaction and defragmentation effect on every tenant's latency.
5. Member failure and leader failure: tenant impact and recovery.
6. **Per-tenant backup and restore** on etcd (prefix read at a revision, replay) and the effort
   involved.
7. Repeat tasks 2 to 6 on the **Postgres-under-kine** pool: one database and role per tenant, kine
   topology and per-tenant overhead, `pg_dump` restore of one tenant, per-role limits, primary
   failover.
8. Fill the results tables and write **decision record D1**.

**Tests.** The spike criteria are the tests: isolation correctness, restore granularity,
performance at N tenants, noisy neighbour, limit behaviour, failure behaviour, idle cost. Identical
procedure and metrics for both pool types.

**Exit gate G1.** D1 is written with the numbers behind it; every [I] in the design note's datastore
table that the spike settled is now [M]; the first driver is named for M4.

**Abort or change plan if.** Neither pool type gives tolerable p99 at the tenant count the density
goal needs; then M4's scope changes to dedicated-first and the plan is revised.

## M2: Shared controller machinery (size M) {#sec-m2}

**Goal.** The pieces every reconciler uses, built and tested once.

**Depends on.** G1 (so the shared pieces are not built for the wrong pool).

**Tasks, in order.**

1. Condition helpers: set, get, per-condition `observedGeneration`, transition times, polarity
   (positive except `Reconciling` and `Stalled`), and the `Ready` aggregation rule.
2. Event recorder with specific CamelCase reasons; logger conventions (capital first letter, no
   final period, past tense, object type named, key-value pairs).
3. Metrics: the standard controller-runtime set plus time to `Available`, earliest certificate
   expiry, tenants and size per pool.
4. Finalizer helpers that are idempotent.
5. Pause logic: the owning Cluster's `spec.paused` and the `cluster.x-k8s.io/paused` annotation,
   with the `Paused` condition.
6. Server-side-apply field manager for the one spec field the controller writes
   (`controlPlaneEndpoint`).
7. An injectable clock, and a test harness with a **fake backend** and **fake provisioner**.
8. Manager wiring: leader election, rate limits, work-queue back-off, `MaxConcurrentReconciles`.

**Tests.**

- L0: condition truth tables; `Ready` aggregation over every combination; pause matrix (Cluster
  paused by annotation); clock behaviour.
- L2: first reconcile sets every condition (Unknown if need be); events carry the expected reasons;
  metrics registered with expected names; finalizer add and remove are idempotent; two field
  managers writing different fields never conflict.
- A lint-style test that controller log lines follow the style.

**Exit gate G2.** All of the above pass; no reconciler yet does real work.

## M3: PKI stage (size M) {#sec-m3}

**Goal.** The control plane's certificates, kubeconfigs and keys, following the Cluster API contract
for naming.

**Depends on.** G2.

**Decision D6.** Built-in certificate authority first; cert-manager integration only after the
built-in path is complete [I; revisit if the owner prefers cert-manager first].

**Tasks, in order.**

1. Certificate authorities: cluster CA, front-proxy CA.
2. Leaf certificates: apiserver serving (SANs from `dnsNames`, the endpoint and in-cluster service
   names), apiserver-to-kubelet client, front-proxy client, controller-manager, scheduler, admin.
3. The service-account signing keypair (never rotated automatically).
4. Kubeconfigs, written to Secrets named per the contract (`<cluster>-kubeconfig`, `<cluster>-ca`
   and the other certificate names), with the contract's type and label.
5. Rotation: re-issue leaf certificates before expiry (`rotateBeforeSeconds`), keep the CA,
   set `CertificatesValid` and `status.certificatesExpire`.
6. Root-material export hook (interface only; implemented in M13).

**Tests.**

- L0: certificate contents (subject, SANs, key usages, validity); rotation timing with the fake
  clock; the CA and service-account key are untouched by rotation.
- L2: Secrets exist with the right names, types and labels; idempotent re-reconcile; a deleted
  Secret is recreated; an expired certificate turns `CertificatesValid` False and recovery turns
  it True.
- L4 (early form): a real `kube-apiserver` started with our serving certificate and CA accepts a
  client using our admin kubeconfig.

**Exit gate G3.** The real apiserver accepts our PKI, and rotation tests pass with the fake clock.

## M4: Datastore controller and driver (size L) {#sec-m4}

**Goal.** Pools are real: they report health, hand out per-tenant access and take it back.

**Depends on.** G3 (the etcd driver issues per-tenant client certificates from the pool's CA) and G1
(which driver).

**Tasks, in order.**

1. The `DataStoreProvisioner` interface (`Bind`, `Release`, `Health`, `Backup`, `Restore`,
   `Capabilities`) as in the design note.
2. The pool controller: `Ready` and `Full` conditions, tenant count, database size, pool CA and its
   rotation.
3. The first driver, **Etcd** (D1): per-tenant client certificates from the pool CA, an etcd user and a
   prefix role per tenant, idempotent `Bind`, `Release` honouring `Retain` and `Delete`.
   3a. **Central compaction and defragmentation** of the pool (tenant apiservers run with
   `--etcd-compaction-interval=0`), with metrics for the duration of each run.
   3b. **Per-tenant backup** by consistent prefix dump through etcd's gRPC client (the JSON gateway ignores
   certificate authentication) and the stop, replace, start restore procedure.
   3c. A **quota watch**: pool size against the quota, with an early alert and an operator runbook (delete
   the offender's data, compact, defragment, disarm).
4. Stage 2 of the VCP pipeline: wait for the pool to be `Ready` and not `Full`, bind, record
   `status.dataStoreBoundName`, set `DataStoreBound`.
5. Capacity enforcement at `maxTenants`.
6. Pool alerts and metrics.

**Tests.**

- L2 with the fake provisioner: capacity limit, `Full`, ordering (a control plane waits for a
  pending pool), tenant count correct across create and delete.
- L3 against real datastores: the **isolation matrix from experiment 37 as automated tests**
  (cross-tenant read, write, list and watch denied; admin operations denied; leases protected when
  keyed); `Bind` and `Release` idempotent; concurrent `Bind` safe; `Release` with `Retain` keeps
  data and with `Delete` removes it; credentials revoked on `Release`.
- Quota behaviour documented as a test that records, not asserts, the pool-wide blast radius.

**Exit gate G4.** The matrix passes through the driver and the pool controller reports accurate
state under create, delete and failure of a binding.

## M5: Render, endpoint decision, endpoint stage (size L) {#sec-m5}

**Goal.** The runtime-neutral description of what to run, and the published endpoint.

**Depends on.** G4.

**Decision D2, endpoint strategy.** Options: (a) one `LoadBalancer` address per control plane
(simple, but the lab pool has about ten); (b) one shared address with SNI routing and TLS
passthrough (through the existing Traefik or Gateway API) so many control planes share an address.
Because density is the goal, (b) is expected to be needed; the decision is made on a test of 20
control-plane endpoints behind one address. This may change the API: `serviceType` gets a new value
or a `shared` mode, which v1alpha1 permits.

**Tasks, in order.**

1. The renderer: `ControlPlaneSpec` and `ComponentSpec` for kube-apiserver, kube-controller-manager
   and kube-scheduler, per supported Kubernetes version, with images resolved from the version
   (through the mirror) and probes.
2. Golden files for rendered arguments per version.
3. Run D2's experiment, decide, and update the API and design note if needed.
4. The endpoint stage: Service or shared route, DNS names, and writing `spec.controlPlaneEndpoint`
   with the controller's own field manager.

**Tests.**

- L0: golden files for each supported version; the render is deterministic and identical for every
  backend.
- L4: **two real `kube-apiserver`s on one datastore pool**, started with the rendered flags, each
  with its own PKI and binding: both serve `/readyz`; tenant A cannot read tenant B; deleting a key
  in one is invisible in the other.
- L2: the endpoint field is written once by the controller's manager; a simulated GitOps applier
  applying the same object does not fight the controller (server-side-apply field ownership test).
- Lab: 20 endpoints published; all reachable by name; address use measured.

**Exit gate G5.** D2 decided with data; the real-apiserver test passes; endpoint publishing passes.

## M6: Backend interface and Plain backend, the first working control plane (size L) {#sec-m6}

**Goal.** A real, working control plane end to end, unvirtualized, so every later difference between
backends is only the backend.

**Depends on.** G5.

**Decision D8.** One workload per replica holding all three components (assumed in the design); the
alternative, one per component, is rejected unless M6 testing shows a problem.

**Tasks, in order.**

1. The `Backend` interface and `Capabilities`, with the fake backend promoted to a test double.
2. The Plain backend: Deployment, Service wiring, PodDisruptionBudget, topology spread,
   resources, probes, mounted Secrets.
3. Run the real `kube-controller-manager` and `kube-scheduler` alongside the apiserver (images from
   the mirror).
4. The Probe stage: `/readyz` through the endpoint with a real client certificate.
5. The lab end-to-end suite skeleton, parametrized by backend.

**Tests.**

- L2: the backend reconciles, observes, rolls, delivers material and cleans up against a real API
  server; owner references set; a deleted workload object is recreated.
- **L5 lab end to end, scenario S1 to S4:** apply a pool and a `VirtualizedControlPlane` (Plain);
  `Available` and `controlPlaneInitialized` become True; the `<cluster>-kubeconfig` Secret works
  with `kubectl` (`get --raw /readyz`, create a namespace, create a ConfigMap and read it back);
  two control planes side by side are isolated (A4); teardown leaves no orphans; time to
  `Available` is recorded.

**Exit gate G6 (first working control plane).** S1 to S4 pass on Plain, three runs in a row.
Time-to-`Available` and resource use are recorded as the baseline.

## M7: Status, probe truthfulness, addons, join material (size M) {#sec-m7}

**Goal.** Status that is always true, and a tenant cluster that is ready for workers.

**Depends on.** G6.

**Tasks, in order.**

1. Full condition logic: `Available`, `Ready`, `Reconciling`, `Stalled`, `Paused`, every per-stage
   condition, with reasons and messages.
2. Status fields: `replicas`, `readyReplicas`, `availableReplicas`, `upToDateReplicas`, `versions`,
   `selector`, `observedGeneration`; the one-way `controlPlaneInitialized`.
3. Events for every transition; metrics values.
4. Addons stage: CoreDNS in the tenant, honouring `addons.coreDNS`.
5. Join material: bootstrap token Secret and `cluster-info` in the tenant, in the format `kubeadm`
   expects.

**Tests.**

- L2: **truth-table tests** that drive the fake backend through every state and assert every
  condition; `controlPlaneInitialized` never returns to False; `observedGeneration` tracks.
- **Failure injection (L5):** break the datastore credentials, then the workload, then the endpoint,
  one at a time: `Available` goes False within a bound with a specific reason, recovers when fixed,
  and `Stalled` appears only when intervention is genuinely needed.
- L5: CoreDNS reaches Ready in the tenant; the bootstrap token validates against the tenant API.

**Exit gate G7.** Truth tables and failure injection pass; status is never optimistic in any injected
failure.

## M8: Lifecycle: delete, pause, scale, upgrade, rotation (size L) {#sec-m8}

**Goal.** Everything an operator does to a running control plane, safely.

**Depends on.** G7.

**Tasks, in order.**

1. Deletion: finalizer, backend cleanup, delete policy (`Retain`, `Delete`), deletion while
   reconciling and with the pool gone.
2. Pause and resume.
3. Scale: add and remove replicas without breaking the API.
4. Upgrade: plan (apiservers first, then controller-manager and scheduler, with version-skew rules),
   one-step-at-a-time rollout, health gate, `onFailure: Pause`.
5. Live certificate rotation using the backend's capabilities (live update or rolling restart).
6. Set the **availability bounds** used by A5, A6 and A7 from measurements taken here.

**Tests.**

- L5 with a **continuous probe loop** against the tenant API throughout each operation, recording
  failed requests: scale 1 to 3 to 2 (A5); patch and minor upgrades (A6); a bad image (the rollout
  pauses, the old version keeps serving, `Stalled` is reported, recovery on fix).
- Rotation (A7): validity set to the minimum and `rotateBeforeSeconds` close to it so rotation
  happens within minutes; the tenant API stays available; the kubeconfig in the Secret is refreshed.
- Deletion (A12): `Retain` keeps the tenant's data (read from the pool afterward), `Delete` removes
  it; no orphaned objects in the control plane's namespace, the pool or the cluster.
- Pause: with the annotation set, spec edits do nothing; after removal they apply.

**Exit gate G8.** A5, A6, A7 and A12 pass on Plain within the bounds recorded here, three runs in a
row.

## M9: Cluster API integration (size M) {#sec-m9}

**Goal.** A Cluster API `Cluster` can use a `VirtualizedControlPlane` as its control plane.

**Depends on.** G8.

**Decision D3, conformance environment.** Cluster API core installs cluster-scoped CRDs and
controllers. To keep the lab undisturbed it runs in the nested environment (E3), which exists anyway
for Kata. This needs `clusterctl` (installation requires the owner's approval).

**Tasks, in order.**

1. Resolve the unconfirmed contract details (issue #25 in `k3s-experiments`): the element type of
   `status.versions`, how the two pause checks combine, scale semantics, how `Available` mirrors.
2. Verify RBAC for the Cluster controller's owner references and labels.
3. Provision E3 and install Cluster API core there.

**Tests.**

- A `Cluster` with `controlPlaneRef` pointing at a `VirtualizedControlPlane`: the Cluster reports
  `ControlPlaneInitialized` and `ControlPlaneAvailable`; its endpoint is populated; the kubeconfig
  is retrievable through Cluster API tooling; pausing the Cluster pauses the control plane; deleting
  the Cluster deletes the control plane (A13).

**Exit gate G9.** A13 passes; the contract table in `conventions.md` has no "unconfirmed" entries
left.

## M10: Real workers and conformance (size L) {#sec-m10}

**Goal.** Prove the control plane works with real nodes, not just an API.

**Depends on.** G9.

**Decision D7.** The CNI used in tenant test clusters (a minimal one chosen for test fixtures).

**Tasks, in order.**

1. KWOK nodes in the tenant (E5) for scheduler, controller-manager and scale checks.
2. A real worker (E4): a KubeVirt VM on the lab that joins the tenant with the bootstrap token,
   installs the test CNI, and runs a pod.
3. Test both `nodeConnectivity: Direct` and, if needed for the lab network, `Konnectivity`.
4. A quick conformance run in the tenant.

**Tests.**

- KWOK: 50 simulated nodes register; a Deployment of 200 pods is scheduled and reaches Running;
  service-account token issuance and RBAC work.
- Real worker (A3): the node becomes Ready, a pod runs, `kubectl exec` and `logs` work (which proves
  the apiserver reaches the kubelet).
- Conformance (A2): `sonobuoy` in quick mode passes (needs installation approval).

**Exit gate G10.** A2 and A3 pass on Plain.

## M11: Kata backend (size L) {#sec-m11}

**Goal.** The Kata backend, a thin translation layer, passing the same suite.

**Depends on.** G10 (the suite exists and is green on Plain).

**Tasks, in order.**

1. Turn the experiment 36 recipe into a reusable harness, `hack/envs/nested-kata/`, that brings
   up E3 and tears it down.
2. Implement the backend: workload with `runtimeClassName`, node selection, VM sizing from pod
   resources, `Capabilities`.
3. Capture footprint metrics for the density milestone.

**Tests.**

- L2: backend unit and integration tests.
- **L6, the whole parametrized suite on Kata in E3:** S1 to S4, M7 and M8 scenarios, A3 (a real
  worker joining a control plane inside a Kata microVM), A13.
- Proof of virtualization: the control plane's pod reports a different kernel from the host and
  a virtiofs mount, as in experiment 36.
- Material rotation propagation time measured and compared with the 57 s of experiment 36.
- Failure injection: kill the shim or VMM process; the pod restarts and `Available` recovers.

**Exit gate G11.** The same scenarios that pass on Plain pass on Kata, three runs in a row.

## M12: KubeVirt backend (size L) {#sec-m12}

**Goal.** The KubeVirt backend, which carries the guest image pipeline and bootstrap.

**Depends on.** G11 (so the suite is proven on two backends and the harness is stable).

**Decision D5.** Guest base image and how components run (systemd units versus static pods under a
guest kubelet). The design assumes systemd units for simplicity [I]; confirmed or changed here.

**Tasks, in order.**

1. The **guest image pipeline**: built with Pelagos on the cluster, pushed to the local registry as
   a container disk; one image per Kubernetes version; contents are the kube binaries, a unit
   renderer, and a guest agent.
2. In-guest bootstrap: read the rendered `ControlPlaneSpec` and material (delivered by virtiofs),
   write unit files, start components, supervise them.
3. Implement the backend: `VirtualMachine` per replica, storage class, `Roll` by replacing one VM at
   a time, `Capabilities` that report live update only for virtiofs delivery.
4. Probe truthfulness for guests: the endpoint probe is the source of truth.

**Tests.**

- Image: builds reproducibly from pinned inputs; the guest boots to a serving apiserver.
- **The whole parametrized suite on KubeVirt in E2.**

- **Silent-failure test (the paper's D2):** kill the apiserver inside a running VM; the VM stays
  Running but `Available` must go False within the bound, with a specific reason.
- Material delivery both ways: with virtiofs rotation propagates without a restart; with cloud-init
  delivery `LiveMaterialUpdate` is false and the controller rotates by rolling.
- Roll: one VM at a time with the API available within the M8 bound.
- Node drain and VM kill: recovery without manual action (live migration only if storage allows it
  on the lab, which has no shared read-write storage by default [I]; otherwise a restart is the
  documented behaviour).

**Exit gate G12.** The same scenarios pass on KubeVirt, three runs in a row, and the silent-failure
test passes.

## M13: Reliability and operability (size L) {#sec-m13}

**Goal.** Prove the reliability and operability principles, not just the happy path.

**Depends on.** G12.

**Tasks, in order.**

1. Controller HA: two or more replicas with leader election.
2. Alerts and dashboards: the alert rules in the design note, as rules with unit tests; a Grafana
   dashboard; metrics wired into the lab's Prometheus.
3. Runbook per failure mode.
4. Backup and restore of one tenant (capability-gated) and **root material backup** to OpenBao
   (the CA and service-account keys), with a restore procedure.
5. A game-day script that injects each failure in turn.

**Tests (L7).**

- **Static stability (A8):** scale the controller to zero for ten minutes under a continuous probe
  loop on every tenant: zero failed requests.
- Leader failover: kill the leader; reconciliation resumes within the lease duration.
- **Cold start:** use the nightly shutdown and start-up; every control plane reaches `Ready` unaided,
  checked by a script the next morning; repeated on three nights.
- Pool failure (A10): kill a datastore member or primary; tenant behaviour and recovery follow the
  runbook.
- Drain and kill (A9) on both backends.
- Backup drill (A11): back up a tenant, delete a namespace in the tenant, restore it, confirm other
  tenants unaffected; root-material drill: delete a control plane and its Secrets, restore from
  OpenBao, confirm the tenant's identity (workers still trust the CA).
- Alerts (A15): every rule passes `promtool` unit tests and fires in the game day; each runbook is
  followed by someone who did not write it, and the time to recover is recorded.
- Controller load: reconcile latency and controller CPU and memory at 20 and 50 control planes
  (KWOK-sized tenants); API-server request rate from the controller stays within its rate limits.

**Exit gate G13.** A8 to A11 and A15 pass; runbooks exist for every alert.

## M14: Density measurement and feedback (size M) {#sec-m14}

**Goal.** Measure the property the project exists for, and feed it back into the decision.

**Depends on.** G13.

**Tasks, in order.**

1. Density harness: create identical control planes on one fixed node until `Available` fails or
   the node is exhausted; for each backend and for Plain.
2. Record per control plane: memory and CPU idle and under light load, boot time to `Available`, disk,
   and the datastore pool cost per tenant.
3. Record the maximum control planes per node and per pool at an agreed `Available` bound.
4. Re-score the comparison paper's scorecard with measurements; update the decision guide.

**Tests.** The sweep is repeatable (three runs, spread reported); numbers are stored as result
tables under `docs/results/`.

**Exit gate G14 (A14).** Tables exist for every backend; the paper's [I] scores that this settles
are changed to [M] or corrected; a recommendation is written.

## M15: Acceptance and release (size M) {#sec-m15}

**Goal.** The proof, and v0.1.0.

**Depends on.** G14.

**Tasks, in order.**

1. `make acceptance`: runs every criterion A1 to A15 as scripted scenarios on Kata (E3), KubeVirt
   (E2) and Plain (E2), and writes a report under `docs/acceptance/`.
2. A security review: RBAC is least-privilege; no secret material appears in logs, events or status
   (a test greps for it); webhook and metrics endpoints are authenticated; images are pinned.
3. Documentation: install guide, operator guide, API reference generated from the types, the
   runbooks, an upgrade guide for the controller itself.
4. Tag `v0.1.0`; the image is built and pushed; the install manifests are published.

**Tests.** The acceptance run, **three consecutive green runs** (flake control), each from a freshly
installed controller.

**Exit gate G15.** Three consecutive green acceptance runs, report committed, release tagged.

# Decisions and where they are made {#sec-decisions}

| ID | Decision | Milestone | Default if undecided |
|---|---|---|---|
| D1 | First datastore pool type (Etcd or KinePostgres) | M1 | **Decided 2026-11-24:** shared etcd, see `docs/decisions/D1-datastore.md` |
| D2 | Endpoint strategy (per-address or shared SNI) | M5 | Decided by the 20-endpoint test |
| D3 | Cluster API conformance environment | M9 | Nested (E3) |
| D4 | CI approach (runner on lab-host or scheduled job) | M0 | **Decided 2026-11-24:** Forgejo runner on lab-host, see `docs/decisions/D4-ci.md` |
| D5 | KubeVirt guest OS and how components run | M12 | systemd units |
| D6 | Built-in CA first, cert-manager later | M3 | Built-in first |
| D7 | CNI for tenant test clusters | M10 | A minimal one chosen then |
| D8 | One workload per replica or per component | M6 | Per replica |

# Tools that will need your approval to install {#sec-tools}

Per the working convention, none of these is installed without your yes: `clusterctl` (M9),
`sonobuoy` (M10), `kwok` (M7 and M10), `promtool` (M13, if not present on lab-host), a Postgres server
binary or container if D1 needs it (M1), and a Forgejo runner if D4 chooses one (M0). Envtest already
bundles `kube-apiserver`, `etcd` and `kubectl`.

# Risks {#sec-risks}

| Risk | Where it bites | Mitigation |
|---|---|---|
| Shared datastore noisy neighbour is worse than measured | M1, M13 | Small pools, `maxTenants`, move-to-dedicated designed in, alerts on pool size |
| Not enough load-balancer addresses for density | M5 | D2 tests a shared SNI address before the endpoint stage is built |
| Pelagos cannot host Kata on the lab | M11 | Nested environment E3; production is containerd [S] |
| Nested virtualization is flaky for long suites | M11, M9 | Keep the harness small, three-run rule, record failures |
| KubeVirt guest image pipeline is the long pole | M12 | Start the pipeline early in M12; the Plain and Kata backends already pass the suite |
| Test environments leak resources on the lab | Every lab test | Namespaced, labelled, swept, node-pinned to workers |
| A Cluster API contract detail differs from what the page says | M9 | Test against the reference provider's behaviour, not only the page |
| Cold-start ordering fails after the nightly shutdown | M13 | Ordering comes from conditions (the pool must be `Ready`); tested on three nights |
| Time-to-`Available` or availability bounds are set too optimistically | M6, M8 | Bounds are set from measurements, not guesses |

# Deferred on purpose {#sec-deferred}

ClusterClass and `ControlPlaneTemplate`; moving a tenant between pools on a live control plane
(designed in the datastore strategy, built after v0.1.0); the `Rollback` upgrade policy; in-place
upgrade of KubeVirt guests; multiple management clusters; a tenant-facing UI.
