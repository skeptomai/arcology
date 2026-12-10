---
title: "Hosted Control Planes: A Developer's Guide"
subtitle: "How the Arcology code base works, and how plain pods, Kata microVMs and KubeVirt VMs compare as runtimes"
date: "2026-11-30"
toc: true
toc-depth: 2
toc-title: "Contents"
---

# Who this is for, and how to use it

You have been asked to work on, extend or evaluate a system that runs many Kubernetes control
planes as workloads on a shared cluster. This guide teaches you the system by taking it apart:
what problem it solves, how the code is laid out, how one control plane gets built step by step,
where the runtime choice plugs in, how it is tested, and what we measured when we ran the same
control planes three different ways.

The system is **Arcology**, a Go controller (controller-runtime, Kubebuilder layout, Apache-2.0).
It is a from-scratch implementation with no dependency on any other hosted-control-plane
project. Its job is to take one resource,

```yaml
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: dn-1, namespace: demo}
spec:
  version: v1.35.5
  replicas: 1
  virtualization:
    backend: Plain               # or Kata, or KubeVirt
    plain: {nodeSelector: {node-class: performance}}
  dataStoreRef: {name: lab-pool, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
```

and make a working Kubernetes control plane (API server, controller manager, scheduler) appear,
reachable, certified, backed by a datastore, and ready for worker nodes to join.

**What you need first.** You should be comfortable reading Go and know the basics of Kubernetes
controllers. If words like *reconcile*, *CRD*, *RuntimeClass* or *requests and limits* are new,
read [Appendix A](#sec-appendix-a) first; it is short.

**A word on the goal.** What Arcology optimises is *density*: how many control planes fit on a
machine, and so how few machines you need. A separate kernel per control plane comes with the
VM-based runtimes and is a real benefit, but it is a side effect of the mechanism, not the target.
That framing decides how the runtimes are judged later.

**How the guide is organised.** Parts 1 to 5 are about the code: the idea behind it, a map, the
reconcile pipeline, the backend interface and the three backends (with a checklist for adding a
fourth). Part 6 is testing, Part 7 is measuring density, Part 8 is your day-to-day workflow, and
Part 9 is how to choose a runtime and what we did not measure.

# Part 1. The problem, and the one idea that shapes the code

A control plane has three programs that matter: the **API server** (the front door), the
**controller manager** (runs the built-in control loops) and the **scheduler** (decides which node
runs each pod), plus a **datastore**, usually etcd. A normal cluster dedicates three machines to
these. If you run fifty small clusters, that is a hundred and fifty machines doing little.

Hosting turns the three programs into pods on a shared "management" cluster. That raises
questions that every hosted-control-plane system meets, and each one is a place in the code:

| Question | Where Arcology answers it |
|---|---|
| Where does each control plane's state live? | the datastore pool and its driver (`internal/datastore`) |
| How do clients reach it? | the endpoint stage (`internal/endpoint`) |
| Who makes and rotates its certificates? | the PKI stage (`internal/pki`) |
| What exactly runs? | the renderer (`internal/render`) |
| **How is it run?** | **the backend (`internal/backend/*`)** |
| How is a new cluster made usable? | the addons and join stage (`internal/tenant`) |

The bold row is the subject of this guide, and it is what the code is organised around.

**The shaping idea: most of the work does not depend on the runtime.** Deciding which components
run, with which flags, which certificates and which datastore credentials is identical whether the
control plane ends up in a plain container, a microVM or a VM. So the code splits in two:

- a **core** that does all of that and produces a runtime-neutral description, a
  `ControlPlaneSpec`;
- a narrow **backend interface** that takes that description and makes it run, with one
  implementation per runtime.

```mermaid
flowchart LR
  A["Control plane<br/>resource"] --> C["Core<br/>pipeline"]
  C --> S["Control-plane<br/>spec"]
  S --> B["Backend"]
  C --> D["Datastore<br/>driver"]
  B --> P["Plain"]
  B --> K["Kata"]
  B --> V["KubeVirt"]
```

Two consequences matter for everything that follows. First, adding or changing a runtime means
touching one package, not the whole system. Second, **any difference you measure between runtimes
is a difference in the runtime**, because everything else is shared. Keep that property when you
change the code: a comparison is only fair while the backends differ in nothing but the runtime.

# Part 2. A map of the repository

Read the layout once, then use this table as an index.

| Path | What is there |
|---|---|
| `api/v1alpha1/` | the API: `VirtualizedControlPlane`, `VirtualizedControlPlaneDataStore`, condition names (`conditions.go`) |
| `cmd/main.go` | the manager's entry point: flags, wiring, and the map of backends |
| `cmd/guest-agent/`, `cmd/backupstore/` | the in-VM agent (KubeVirt) and the backup store |
| `internal/controller/` | the reconcilers; `virtualizedcontrolplane_controller.go` is the centre of the system |
| `internal/render/` | the renderer: components, flags, probes, mounts for a given spec |
| `internal/backend/` | the interface (`backend.go`), a fake for tests, and `plain/`, `kata/`, `kubevirt/` |
| `internal/pki/` | certificate authorities, issuing, kubeconfigs, expiry and rotation (`stage.go`) |
| `internal/datastore/` | the provisioner interface, the etcd driver, a fake and in-memory stores |
| `internal/endpoint/` | the Service or load balancer, and the shared-address (SNI) route |
| `internal/tenant/` | what is installed into the new cluster (DNS and so on) and the join material |
| `internal/conditions/`, `lifecycle/`, `observability/`, `probe/` | status helpers, pause and finalizers, events and metrics, the readiness probe |
| `internal/guestagent/`, `guestmanifest/` | the program that runs inside a KubeVirt guest and its input format |
| `config/` | CRDs, RBAC, the manager's deployment, samples, dashboards |
| `hack/lab/` | the real-cluster test suites and the density tools |
| `docs/` | the design, the implementation plan, per-milestone outcomes, results, runbooks |

**A suggested first reading order**, about two hours:

1. `api/v1alpha1/virtualizedcontrolplane_types.go` and `conditions.go`: the vocabulary.
2. `internal/controller/virtualizedcontrolplane_controller.go`, the `Reconcile` function: the
   skeleton.
3. `internal/render/render.go`: what a control plane actually consists of.
4. `internal/backend/backend.go`: the whole contract in 146 lines.
5. `internal/backend/plain/plain.go`: the reference implementation.
6. `internal/backend/kata/kata.go`: how little a second backend can be.
7. Then whichever stage you will work on: `pki/stage.go`, `datastore/`, `endpoint/`, `tenant/`.

The design document (`docs/design.md`) explains the reasons behind these shapes, and
`docs/implementation-plan.md` lists the milestones (M0 to M15), each with an outcome note in
`docs/outcomes/`. The outcome notes are the best record of what was tried and what surprised us.

# Part 3. How one control plane gets built: the reconcile pipeline

## The skeleton

`Reconcile` in `internal/controller/virtualizedcontrolplane_controller.go` follows a pattern you
will recognise from any controller, with one twist: it is a **pipeline of stages**, and each stage
reports its own state so you can see exactly where a control plane is stuck.

1. Fetch the object. If it is gone, forget its metrics and stop.
2. If it is being deleted: clean up the workload through the backend, release the datastore
   binding (honouring the delete policy), remove the finalizer.
3. Work out whether reconciliation is **paused** (a switch on the object, or on its owning Cluster
   API cluster).
4. Ensure the finalizer, initialise the status conditions.
5. Run the stages (below).
6. Derive the summary conditions, write the status if it changed, and ask to be requeued when
   something is time-driven (a certificate about to expire, a pool not ready yet).

## The stages

The design lists eight stages. The code groups them like this:

```mermaid
flowchart LR
  V["1 Validate"] --> D["2 Datastore"]
  V --> E["5 Endpoint"]
  V --> P["3 PKI"]
  D --> W["4+6 Render,<br/>workload"]
  E --> W
  P --> W
  W --> R["7 Probe"]
  R --> A["8 Addons,<br/>join"]
```

| Stage | What it does | Code |
|---|---|---|
| Validate | spec check, plus the backend's own check | `b.Validate(vcp)` in `reconcileWorkload` |
| Datastore | wait until the named pool is Ready and not Full, then bind credentials | `reconcileDataStore`, `internal/datastore` |
| Endpoint | create the Service or shared route, publish the address into the spec | `reconcileEndpoint`, `internal/endpoint` |
| PKI | authorities, serving and client certificates, kubeconfigs, expiry tracking | `reconcilePKI`, `internal/pki/stage.go` |
| Render | turn the spec into a runtime-neutral `ControlPlaneSpec` | `render.Render` |
| Workload | hand that spec to the backend | `reconcileWorkload`, `internal/backend/*` |
| Probe | call `/readyz` through the published endpoint with an admin certificate | `probeEndpoint` |
| Addons and join | install DNS and friends into the new cluster; publish join tokens | `reconcileAddons`, `internal/tenant` |

Three details are worth knowing before you change anything.

**Ordering comes from waiting, not from a script.** Datastore, endpoint and PKI have no data
dependency on one another, so they run in the same pass. The workload stage does depend on all
three, and `reconcileWorkload` simply checks: if there is no datastore binding it reports
`WaitingForDataStore`, if the endpoint host is empty `WaitingForEndpoint`, if certificates are not
valid `WaitingForCertificates`, and returns a short requeue. The reason string lands in the status,
which is how an operator finds out what a stuck control plane is waiting for.

**The endpoint comes before the PKI** in the pass so that the serving certificate carries the
address the first time it is issued. (The PKI also reissues when the address appears later.)

**Only the probe says "Available".** The workload stage reports `WorkloadAvailable`, but
`Available` and `Ready` are set only after `/readyz` answers through the real endpoint. This is the
"truthful status" rule: a control plane must never claim to be up while it is not, and the failure
tests check exactly that.

## Status, in the standard forms

Conditions have positive polarity (True means healthy) except `Reconciling` and `Stalled`, which
follow the kstatus convention. The set is: `Ready`, `Available`, `Paused`, `DataStoreBound`,
`CertificatesValid`, `WorkloadAvailable`, `AddonsInstalled`, `Reconciling`, `Stalled`.
`settle()` derives the summary conditions from what the stages reported; a stage that hits a
problem needing an operator calls `p.stall(reason, message)`.

The project follows existing Kubernetes and Cluster API conventions on purpose and marks them in
code comments (`K8s convention`, `CAPI contract`). The list and the reasoning are in
`docs/conventions.md` and `docs/design.md`. When you add API fields, check those first.

# Part 4. The backend interface

This is the file to understand best, because it is where the runtime choice lives.
`internal/backend/backend.go`:

```go
type Backend interface {
    Name() string
    Validate(vcp *VirtualizedControlPlane) field.ErrorList
    Reconcile(ctx, vcp, desired ControlPlaneSpec) (WorkloadStatus, error)
    Observe(ctx, vcp) (WorkloadHealth, error)
    Roll(ctx, vcp, plan RollPlan) (RollProgress, error)
    Deliver(ctx, vcp, changed []MaterialRef) (bool, error)
    Cleanup(ctx, vcp) error
    Capabilities() Capabilities
}
```

## What the core hands over

`ControlPlaneSpec` is the runtime-neutral description, rendered once and identical for every
backend:

- **Components**: kube-apiserver, kube-controller-manager and kube-scheduler. Each has an image, a
  command and arguments, ports, startup, liveness and readiness probes, resource requests and
  limits, and mounts.
- **Material**: the Secrets that must exist (certificates, keys, kubeconfigs, the datastore
  credentials), each marked `RestartOnChange` if the component reads it only at start.
- **Mounts** say which material appears at which path, optionally only some keys, so the API server
  can read the CA certificate without ever seeing the CA key.
- The **endpoint** the API is published at.

The backend never decides flags or certificates. It decides only *how to run what it is given*.

## What each method must do

| Method | Contract |
|---|---|
| `Validate` | check the backend's own block of the spec (for example Kata requires a RuntimeClass name); return field errors, so an invalid spec stalls with `InvalidSpec` |
| `Reconcile` | make the workload match `desired`; **idempotent**; touch only objects owned by this control plane |
| `Observe` | report health: is it running, how many replicas, which versions (two during an upgrade), has a rollout stopped making progress |
| `Roll` | drive an upgrade and report when it is done |
| `Deliver` | get changed secret material into running components; return whether a restart is needed |
| `Cleanup` | delete what `Reconcile` created (the finalizer calls it) |
| `Capabilities` | say what the runtime can do: live material update, in-place upgrade, live migration, so the core can choose between a live update and a restart |

A backend whose workloads are objects the controller does not already watch (KubeVirt's
`VirtualMachine`) also implements `Watcher`, and the controller watches those kinds only when they
are installed in the cluster, so the manager runs fine on a cluster without KubeVirt.

## Where backends are registered

`cmd/main.go` builds a map from backend name to implementation:

```go
backends := map[Backend]backend.Backend{
    BackendPlain:    &plain.Backend{...},
    BackendKata:     kata.New(...),
    BackendKubeVirt: &kubevirt.Backend{...},
}
```

and the reconciler picks one with `backendFor(vcp)`. A control plane whose backend is missing from
the map waits with reason `NoBackend` instead of failing.

# Part 5. The three backends in the code

## 5.1 Plain: the reference implementation

`internal/backend/plain/plain.go` (about 360 lines). Per control plane it creates:

- one **Deployment** whose pods each hold all three components as containers (design decision D8);
- one **PodDisruptionBudget** that lets one replica be disrupted at a time;
- secret volumes mounted read-only, one volume per material and key set, so a component sees only
  the keys it needs;
- a rolling update with `maxUnavailable: 0` and a surge of one, with a progress deadline of 180 s,
  so a bad new version never replaces a working one.

Two small details teach a lot about how the whole system behaves. A **material hash** annotation on
the pod template changes when restart-only material changes, which makes the Deployment roll the
pods one at a time: that is how a certificate rotation reaches the components without downtime.
And `AutomountServiceAccountToken: false` keeps the management cluster's API credentials out of a
tenant pod.

Plain also sets resource *requests* only (135 millicores and 352 MiB per pod by default, from the
renderer's `tune` function). Keep that in mind in Part 7: requests, not use, decide how many fit.

**What plain pods give and cost.** The smallest footprint (about 270 MiB, 41 m CPU idle), the
fastest start (15 to 20 s), no hardware requirements, and the easiest debugging (`kubectl logs`,
`kubectl exec`). The cost is that every pod shares the host kernel. A kernel or runtime escape
reaches the host and the other tenants on it. As the code stands the Plain backend also sets no pod
or container security context, creates no per-tenant network policy and sets no resource limits by
default; those are gaps in the backend, not properties of plain pods, and they are listed with
fixes in `docs/plain-hardening-gaps.md`. Judge Plain with that in mind.

## 5.2 Kata: about a hundred lines on top of Plain

`internal/backend/kata/kata.go` is 104 lines, and that is the point. A Kata pod is an ordinary pod
with a **RuntimeClass**: the pod spec names a runtime handler on the node and the container
runtime starts a small virtual machine (its own guest kernel and a hypervisor, QEMU here) instead
of a container. So the Kata backend *embeds* the Plain backend and supplies a `Shape` function that
adjusts the pod after it is built:

```go
func shape(vcp, spec *corev1.PodSpec) {
    rc := RuntimeClassName(vcp)
    spec.RuntimeClassName = &rc
    // node selector from the Kata block, then give every container a memory limit
}
```

Everything else is Plain's code: the Deployment, the rollout, the secret handling, the cleanup.

The one non-obvious thing it does is set a **memory limit** on every container (four times the
request), because Kata sizes the guest VM from the pod's limits. With no limit the guest gets the
runtime's default (about 2 GiB). Files reach the guest over **virtio-fs**, a shared-filesystem
protocol served by a host helper (`virtiofsd`); secret volumes use it.

**What Kata gives and costs.** A separate guest kernel per pod (verified: guest 6.18 against host
7.0) while staying an ordinary pod with the same tooling; about 600 MiB per idle control plane and
a start of about 14 s. It needs hardware virtualization and a runtime that supports the
RuntimeClass, it cannot live-migrate, and it adds moving parts (guest image, kernel, hypervisor,
shim, file-sharing daemon). During development the tests found real runtime bugs this way (a killed
hypervisor left the pod looking healthy); they were fixed upstream and the suites re-run green.
There is also a limit nobody listed, covered in Part 7.

## 5.3 KubeVirt: a different shape entirely

`internal/backend/kubevirt/` does not reuse the Plain Deployment. It creates **one
`VirtualMachine` per replica**, handled as unstructured objects so the project takes no
dependency on KubeVirt's Go module. The control plane runs inside the guest, which needs more
machinery:

- `units.go` renders the runtime-neutral spec into **systemd unit files** and a manifest.
- A **guest image** (a container-disk image, one per Kubernetes version, built by
  `make guest-image`) boots the VM.
- `internal/guestagent` and `cmd/guest-agent` are a small standard-library-only program inside the
  guest that does what the kubelet does for the other backends: mounts the shared material, gives
  each component a view of only its keys, installs and starts the units, and restarts a component
  whose start-only material changed.
- A hash of the rendered units and the start-only material decides whether a VM must be
  **replaced**, one at a time; readiness is the API server's own `/readyz`.

**What KubeVirt gives and costs.** A complete guest with its own kernel and a real systemd, live
migration (the backend declares it) and a natural fit where KubeVirt already runs VMs. The costs:
about 890 MiB and 83 m CPU per idle control plane, a start of 44 to 46 s, and a VM *replacement* of
1.5 to 3 minutes, so a rolling update or a certificate rotation takes minutes per replica instead
of seconds. You also own a guest-image pipeline.

## 5.4 Side by side

| Question | Plain | Kata | KubeVirt |
|---|---|---|---|
| Object the backend creates | Deployment and PodDisruptionBudget | the same, with a RuntimeClass | VirtualMachine per replica |
| Backend code | about 360 lines | 104 lines (embeds Plain) | a package plus a guest agent |
| What makes it "ready" | pod readiness probes | pod readiness probes | the API server's `/readyz` in the guest |
| Secret updates reach it by | kubelet, about a minute | kubelet and virtio-fs, 63 to 89 s | shared files, then a unit restart if start-only |
| Upgrade | rolling pod replacement | rolling pod replacement | replace VMs one at a time |
| Live migration | no | no | yes |
| Kernel | the host's | own guest kernel | own guest kernel and OS |
| Needs hardware virtualization | no | yes | yes |

## 5.5 Adding a fourth backend

This is the exercise that shows whether you understood the design. The checklist:

1. **API.** Add the enum value and a settings block to the types (the project uses a union: a
   block may be set only when it matches `backend`, enforced in the CRD and tested), then run
   `make manifests generate`.
2. **Implement the interface** in `internal/backend/<name>/`. If the runtime is "a pod with a
   special setting", embed Plain and supply a `Shape` function like Kata. If it is a different kind
   of object, follow KubeVirt, including `Watcher` if you create kinds the controller does not
   already watch.
3. **Declare honest `Capabilities`**; the core relies on them.
4. **Register** it in the `backends` map in `cmd/main.go`.
5. **Test it at every level** (Part 6): the same lab suites that Plain passes must pass, plus a
   few checks specific to your runtime (Kata's proof that a VM really exists is the model).
6. **Wire the lab**: add a case to `virt_block` in `hack/lab/backend.sh` and a Make target.
7. **Measure it** with the density sweep (Part 7) so the comparison stays fair.

The rule that makes this tractable: a backend is correct when it passes the same scenarios as
Plain.

# Part 6. Testing

## The levels

Tests are organised in levels, each answering a different question, and cheap levels run on every
change.

| Level | What it tests | Where it runs |
|---|---|---|
| L0 Unit | pure logic: condition helpers, certificate contents, flag rendering (golden files), clock-driven rotation | anywhere, no cluster |
| L1 API validation | the CRD schema, defaults, validation rules, against a real API server | envtest |
| L2 Controller | the reconcilers against a real API server with a **fake backend** and **fake datastore** | envtest |
| L3 Driver | the etcd driver against real datastores | envtest's etcd binary |
| L4 Real components | a real `kube-apiserver` running with our rendered flags, PKI and datastore binding | local |
| L5 Lab end to end | whole control planes on a real cluster, **the same suite for every backend** | the lab cluster |
| L6 Specific end to end | runtime-specific checks (Kata, KubeVirt), nested environments, Cluster API conformance | lab or nested |
| L7 Reliability and density | failure injection, static stability, cold start, backup drills, density sweeps | lab |

`make test` runs L0 to L2 with no cluster and is what CI runs on every push (`make ci` adds lint).
`make test-integration` runs L3 and L4.

**Two things make this work.** First, `internal/backend/fake.go` and `internal/datastore/fake.go`
let the reconciler tests run the whole pipeline against an in-memory backend and datastore, so
most logic is tested without any runtime. Second, the end-to-end suite is **parametrised by
backend**: one set of scenarios, run once per backend, selected by `BACKEND=Plain|Kata|KubeVirt`.
That is the executable form of "all backends differ only in the runtime".

## The lab suites (L5 to L7)

All of these run against a real cluster from `hack/lab/`. Each creates its own throwaway tenant.

- **End to end** (`e2e.sh`): the tenant becomes Ready, `kubectl` works against it, two tenants
  cannot see one another, the datastore binding is created and deleted correctly.
- **Lifecycle** (`lifecycle.sh`): scale 1-3-2, patch and minor upgrade, a two-minor jump is
  refused, a bad image stalls and recovers, certificate rotation, delete policy. Each runs with a
  request prober that counts failed requests and the longest outage and checks them against a bound.
- **Failure injection** (`failure.sh`): break the datastore credentials, the workload, the
  endpoint; status must turn unhealthy with a specific reason and never say Ready while broken.
- **Scale simulation** (`kwok.sh`) and **workers** (`worker.sh`): simulated nodes, a real worker
  joining a tenant, and a quick conformance run.
- **Runtime-specific**: `kata.sh` proves a VM is really in use (the hypervisor holds `/dev/kvm`,
  the API server is not in the host's process table, the guest kernel differs), checks secret
  propagation, and kills the hypervisor and the shim to watch recovery. `kubevirt.sh` checks a
  silently stopped component, a killed VM and cloud-init delivery.

```
make lab-preflight BACKEND=Kata        # is the lab ready: nodes, manager, pool, RuntimeClass, leftovers
make test-lab-all BACKEND=Kata RUNS=3  # a milestone gate: every suite, three runs each
```

Two rules matter. A **milestone gate is three clean runs in a row**; routine checks are one run.
And when a test fails against the runtime, that is a finding, not a flake: the Kata VM-kill and
shim-kill tests failed on real runtime bugs, were reported, fixed upstream and re-run to green.

# Part 7. Measuring density

## The method

`hack/lab/density.sh` runs a sweep:

1. Pin everything to **one node**, so the result is per node.
2. Add identical one-replica control planes a step at a time.
3. After each step wait for them to be Ready within a bound (300 s, or 600 s for VMs), settle, then
   record the kubelet's own numbers: memory and CPU per control plane, time to Ready, the node's
   free memory and the datastore pool's cost.
4. Stop when one misses the bound, when free memory falls under a safety floor, or at a maximum.
5. Delete everything the sweep created, even on interrupt.

Two choices are worth copying: the numbers come from the kubelet, not guesses, and the sweep stops
*before* the node is starved because other work lives there. Hooks (`STEP_HOOK`, `PRE_CLEANUP`) let
a run take read-only snapshots at fixed sizes, which turned out to matter.

## Results on our hardware

| Idle control plane | Plain | Kata | KubeVirt |
|---|---|---|---|
| Memory in use | about 270 MiB | about 605 MiB | about 893 MiB |
| CPU in use | about 41 m | about 56 to 87 m | about 83 m |
| Time to Ready | 15 to 20 s | 13 to 15 s | 44 to 46 s |
| What stops the sweep | CPU requests | `/dev/shm` full, then collapse | memory requests |
| Control planes per node | 73 | 25 (default) or 36 (raised cap) | 12 |

One 12-core 32 GB node, a shared three-member etcd pool, **idle** control planes. These show
relative size, not what your hardware will do.

## Lessons the numbers taught us

**1. The ceiling is usually what you *ask for*, not what you use.** Plain pods request 135 m CPU and
352 MiB but use about 41 m and 270 MiB. The node stopped at 73 because the requests ran out of CPU
while it still had about 6.8 GiB free. Lowering requests would raise both the Plain and KubeVirt
ceilings. When you read a density number, ask whether it is a capacity limit or an accounting limit.

**2. Test the explanation before you believe it.** Plain first looked limited by the kernel's
inotify instance limit (128). We raised it to 1024, ran the sweep again, and it still stopped at 73.
A probe of 80 idle pods requesting 135 m each confirmed the real cause: 73 Running, 7 Pending
"Insufficient cpu". The wrong theory was cheap to refute and would have been expensive to act on.

**3. A collapse is different from a ceiling, and its cause may be a limit nobody listed.** Kata did
not stop at a number. It ran cleanly to 24 or 25 control planes, then the next one made the running
ones fail too, with load average above 20 and about 12 GB of memory free. The errors were a mix of
"No such file or directory" from the guest agent, "Request deadline elapsed" and "channel closed"
from the runtime. We ruled things out one at a time:

| Hypothesis | Test | Result |
|---|---|---|
| Too many created at once | one at a time, next only after the previous is Ready | same cliff, at 26 |
| Creation timeout too short | raised from 30 s to 120 s | no change |
| A hidden error | debug logging on everywhere | no new errors |
| inotify, open files, threads, mounts | sampled at several sizes | flat, far below limits |
| Guest RAM filling a memory file | sampled `/dev/shm` use | full at exactly the cliff |

Kata's guest memory is backed by a file in `/dev/shm`, a memory-backed filesystem whose default cap
is half the machine's RAM (about 15.6 GB here). Each idle control plane touched about 590 MB of it,
so it filled at the 26th, while "available" memory still looked healthy because shared memory is
not reclaimable. The decisive test raised the cap to 70% and repeated the sweep: the cliff moved
from 25 to 36 clean, with the 37th failing as `/dev/shm` reached zero again, in proportion to the
cap. The collapse is causally tied to that cap. We have not yet seen the failing system call itself
(an out-of-space or bus error) in a guest log, so the last link is still an inference.

The general lesson: **sample the resources that scale with count** (file systems, descriptors,
sockets, mounts, threads) at several sizes *before* the failure. Our first capture was taken after
cleanup and showed nothing; a hook that fires at fixed sizes during the sweep found the answer.

**4. Time to ready matters as much as footprint.** A KubeVirt control plane is ready in 45 s and
takes minutes to replace. That changes how upgrades and rotation work, not just how fast a tenant
appears.

**5. Measure your own harness.** The first Plain sweep killed the controller itself with an
out-of-memory error while it deleted 73 control planes (its limit was the 128 MiB scaffold default;
now 512 MiB). A density test stresses your management software as well as your nodes.

# Part 8. Your day-to-day workflow

**Make a change without a cluster.**

```
make test                 # L0 to L2: unit, API validation, controller tests
make lint                 # golangci-lint
make manifests generate   # after changing API types: regenerates CRDs and deepcopy
```

**If you change the API** (`api/v1alpha1/`): edit the types, run `make manifests generate`, update
the validation tests in `internal/controller/api_validation_test.go` (they run against a real API
server and check enums, bounds, the backend union and immutability), and check the conventions list
before choosing names and shapes.

**If you change what is rendered** (`internal/render/`): the golden tests cover each supported
Kubernetes minor version; update them deliberately and read the diff, because a changed flag
changes every tenant.

**Try it on a cluster.**

```
make image                     # build the manager image on the cluster (this lab uses Pelagos, not Docker)
make deploy IMG=<registry>/arcology/manager:<tag>
hack/lab/setup-pool.sh         # a shared etcd pool for tenants
make lab-preflight BACKEND=Plain
make test-lab BACKEND=Plain
```

In this lab the commit must be pushed before the image is built, because the build runs on the
cluster from the repository.

**Density sweep.**
`BACKEND=Plain SWEEP_NODE=<node> STEP=5 MAXN=60 BOUND=300 hack/lab/density.sh`. For the finer
Kata investigation, `hack/lab/kata-repro.sh A|B|C|D|E|F` does a fresh boot of the node first and,
in E and F, samples resource limits at fixed sizes.

**Cautions.** The sweeps stress a node, so use one you can afford to restart. Tearing down many
microVMs takes minutes. And check the lab's calendar: in our lab the cluster powers off nightly.

# Part 9. Choosing a runtime, and what we did not measure

## Choosing

Use this as a starting point, not a rule.

| If you care most about | Lean toward |
|---|---|
| Fewest machines for a given set of control planes | Plain, with the hardening applied |
| A separate kernel per control plane at moderate cost | Kata, once its memory cap is understood and sized |
| A full guest OS, live migration, or an existing KubeVirt estate | KubeVirt |
| Running anywhere, including machines without virtualization and CI | Plain |
| Fast upgrades and rotation | Plain or Kata, not KubeVirt |
| Operating the fewest components | Plain |

Because the choice is one block in the resource, a **mixed fleet** is reasonable: low-risk tenants
on Plain, others on a VM runtime, on different node pools, under one controller.

**The honest caveat about Plain.** Even hardened, a plain pod shares the host kernel. Whether that
residual risk is acceptable depends on who the tenants are. The point of a density comparison is
to put a price on the alternatives, not to pretend the difference away.

## What we did not measure

- **No load.** Every number is an idle control plane. A control plane serving real traffic uses more
  and may reorder the results.
- **One node, one pool, one hardware class.** The Kata results come from a single node.
- **Kata's cause is strongly supported, not closed** (lesson 3).
- **Requests were not tuned.** Lowering them would raise the Plain and KubeVirt ceilings.
- **Plain was not hardened** when measured, so its footprint excludes what hardening adds.
- **Separation was tested, not attacked.** The suites check that tenants cannot see one another and
  that the VM boundary exists. They are not a security audit.

# Appendix A. Kubernetes ideas worth knowing {#sec-appendix-a}

**Control plane components.** The *API server* is the only component other things talk to; it
validates requests and reads and writes state. The *controller manager* runs loops that make
reality match objects (it creates the pods for a Deployment). The *scheduler* picks a node for each
new pod. A cluster's *nodes* run a *kubelet* that starts the pods assigned to them.

**etcd.** The key-value store that holds all cluster state, the part that must not be lost. Hosted
control planes either share one etcd pool (each tenant gets its own key prefix and credentials) or
run a datastore per tenant.

**Objects and controllers.** You describe what you want in an object (a *resource*); a *controller*
runs a loop (*reconcile*) that compares the object to reality and fixes the difference, repeatedly.
A *CustomResourceDefinition* (CRD) adds a new kind of object, such as `VirtualizedControlPlane`.
Reconcile functions must be **idempotent**: running one twice must give the same result as once.
A *finalizer* is a marker that stops an object being deleted until the controller has cleaned up.

**Pods and containers.** A *pod* is the unit the scheduler places: containers that share a network
address and volumes. A *Deployment* keeps a number of identical pods running and replaces them on
update. A *PodDisruptionBudget* limits how many may be down during voluntary disruptions such as a
node drain.

**Requests and limits.** A container's *request* is what the scheduler reserves; its *limit* is the
most it may use. The scheduler places pods using requests, not actual use, which is why a node can be
"full" while mostly idle. A memory limit is enforced by the kernel (an over-limit container is
killed); a CPU limit throttles.

**Container runtime, CRI and RuntimeClass.** The kubelet asks a *container runtime* to start
containers through the *Container Runtime Interface*. A *RuntimeClass* names an alternate runtime
handler for a pod; Kata is selected this way. In our lab the runtime is Pelagos, which also supplies
the Kata handler.

**Virtual machines in Kubernetes.** KubeVirt represents a VM as an object and runs it inside a pod
with QEMU and the kernel's KVM. *Virtio-fs* shares a host directory with a guest; *virtio-vsock* is
a host-to-guest socket. Both appear in the failure messages in Part 7.

**Services and endpoints.** A *Service* gives a stable address to a set of pods. A hosted control
plane is reached through one: a cluster-internal address (`ClusterIP`), its own load-balancer
address, or a shared address that routes by the TLS server name (*SNI*), which avoids one address
per tenant.

**Secrets and certificates.** Certificates, keys and kubeconfigs are *Secrets*, mounted into pods as
files. The kubelet refreshes mounted Secrets about once a minute, so a rotation reaches a running
pod without a restart, but only if the program re-reads the file. Some material is read only at
start, which is why a rotation can force a restart.

**Security settings for pods.** A *securityContext* sets the user, dropped Linux capabilities,
whether privilege escalation is allowed, whether the root filesystem is read-only and the seccomp
(system-call filtering) profile. *Pod Security Admission* can refuse pods that do not meet a
profile. A *NetworkPolicy* limits which pods may talk to which. Under Cilium a namespace with a
network policy also needs a rule allowing the kubelet's health probes, or those probes are
blocked, which is a good example of an easily missed detail.

**Health probes.** *Startup*, *liveness* and *readiness* probes tell the kubelet whether a container
has started, is stuck, or can take traffic. "Ready" in every table above means readiness passed.

# Appendix B. Where to read more in the repository

- `docs/design.md`: the API, the backend interface and why it is shaped as it is.
- `docs/implementation-plan.md`: the test levels, environments and milestones M0 to M15.
- `docs/outcomes/`: what each milestone actually produced, including the Kata and KubeVirt gate runs.
- `docs/results/density-plain-kubevirt.md`: the full density tables, run list and glitches.
- `docs/plain-hardening-gaps.md`: what Plain needs before it is a candidate.
- `docs/conventions.md`: the Kubernetes and Cluster API conventions the API follows.
- `hack/lab/README.md`: how the lab suites are run, and known runtime gaps that fail tests.
