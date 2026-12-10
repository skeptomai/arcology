# KubeVirt backend: design review (before further testing)

Written 2026-12-03, after the Kata review (`docs/kata-design-review.md`). Same question: was the backend sized and configured on defaults, and is the
12-per-node result a property of KubeVirt or of our design? Sources: the backend (`internal/backend/kubevirt/kubevirt.go`), the density results,
the KubeVirt user guide ("Node overcommit", `compute/node_overcommit.md`, main branch; the cluster runs v1.8.4), and the live KubeVirt CR.
[S] = read in code or docs, [M] = measured here, [I] = inference, [?] = unknown. **Nothing new was run for this review.**

## 1. What the current design does

- `guestMemory()` (`kubevirt.go:199`) sizes the guest as **384 MiB (OS floor) + each component's memory limit**, where the limit is 4 times its request
  (the same factor as the Kata backend). For the standard control plane that is 384 + 4 x 352 = **1792 MiB** [S].
- The VM spec sets only `domain.memory.guest` and one core. It sets **no `resources.requests.memory`** [S], so KubeVirt makes the virt-launcher pod request
  equal to the guest size plus its own overhead: **2072 MiB** requested (measured) [M]. `memoryOvercommit` is not set in the KubeVirt CR (the CR
  has only `developerConfiguration.featureGates: []`) [M].
- Measured use is **854 MiB idle and 918 MiB under light load** [M]. The scheduler therefore reserves about **2.3 times** what a control plane uses, and
  12 per node (lab-node8 had 16 GiB free at 12) is the limit of the request arithmetic, not of the hardware [M, density doc].

## 2. Why: KubeVirt cannot give memory back [S]

KubeVirt documents that it "does not yet support classical memory overcommit management or memory ballooning: VMIs can't give back memory they have
allocated". The request is therefore the scheduler's only protection, and by default it equals the guest size. Three documented levers reduce it:
1. **Remove graphics** (`autoattachGraphicsDevice: false`): saves a constant 16 MB per VM; disables VNC.
2. **`resources.overcommitGuestOverhead: true`**: stop requesting the virt-launcher overhead (about 280 MiB here, 2072 - 1792).
3. **Guest memory above the request** (`domain.memory.guest` greater than `resources.requests.memory`), or the cluster-wide `developerConfiguration.memoryOvercommit`
   (for example 200 means the request is set to half the guest size when none is given). The pod becomes Burstable and falls under normal node-pressure eviction.

## 3. Where the first design went wrong (the same shape as Kata's gap)

- **The 4 times factor sizes the guest, and the guest is fully charged.** For Kata the factor only sets a maximum (the VM's memory file is touched
  lazily, and the scheduler counts the 352 MiB request); for KubeVirt it sets the pod's whole request. The same constant has a different effect on
  density in each backend, and the paper compared the two without saying so [I].
- **Nothing in the design considered the overcommit options.** The plan and design documents do not mention `memoryOvercommit`, `overcommitGuestOverhead`
  or graphics removal (grep of `docs/` found none) [M]. The 12-per-node figure is the default behaviour under the memory sizing we chose.
- **Nothing was pushed past 12.** At the limit the scheduler returns Pending ("Insufficient memory"); what happens when the node is memory-overcommitted
  on purpose (several VMs touching their full guest) is unobserved. With overcommit KubeVirt shifts from a scheduler refusal to node memory pressure and
  eviction, **which is the same class of failure Kata had** (running control planes lost when the node runs out), only through the kubelet instead of a full tmpfs [I].

## 4. Options

| | What changes | Effect on density | Cost and risk | Status |
|---|---|---|---|---|
| **A. Smaller guest** | Lower the limit factor for KubeVirt (2 gives a 1088 MiB guest, request about 1368 MiB, about 21 per node by request) | 12 to about 21 [I] | Headroom for the control plane under load shrinks (guest 1088 MiB against 918 MiB at light load: 18% headroom); out-of-memory inside the guest kills a component | untested |
| **B. `overcommitGuestOverhead: true`** | Stop requesting about 280 MiB of launcher overhead; set per VM by the backend | 12 to about 13 (request 1792) [I] | Small gain; the overhead is real memory, so the scheduler under-counts by 280 MiB per VM | untested |
| **C. Request at expected use, guest at the limit** | Backend sets `resources.requests.memory` near the measured use (about 900 MiB to 1 GiB) and the guest stays 1792 MiB; or `memoryOvercommit: 200` in the CR | 12 to about 25 to 28 by request, the figure the density doc already extrapolated by use [I] | The scheduler can place VMs whose guests, if they all touch their memory, exceed the node. Eviction under pressure kills the whole VM with no grace unless soft thresholds are set; **this reproduces the Kata tmpfs-collapse class, so it needs its own cap and a test past the limit** | untested; the main candidate |
| **D. Remove graphics** | `autoattachGraphicsDevice: false` | 16 MB per VM (under 1%) | Loses VNC; consoles remain serial | not worth a run alone |
| **E. Do nothing, state the limit** | Document 12 per node | none | the paper's current figure | what the paper says |

## 5. What I would test, in order

1. **Option C with a cap,** the direct analogue of Kata's option A: request at about 1 GiB per VM (a backend change, or `memoryOvercommit` in the CR),
   a count cap below what the node can hold at full guest touch, and a sweep past the cap to see what fails when the node runs out of memory (the
   gap in the 12-per-node result). Record the density, time to Ready, and whether running VMs are evicted at the edge.
2. **Option A if C shows too little headroom or too much risk:** lower factor, sweep to the new ceiling.
3. **Compare Kata and KubeVirt at their configured best,** with the same limits stated: per node count, what fails past it, memory not shared with
   other uses.

## 6. Decisions for the owner

- **Changing the KubeVirt CR is a cluster-wide change** (`memoryOvercommit` applies to every VM that omits a request, including `cs-kubevirt-cp-0`, which is running now);
  the backend-side request avoids that and affects only Arcology VMs. Recommend the backend-side request for the experiment.
- Whether the sweep runs on lab-node8 (the node used before, shared with Plain results) and may push it into memory pressure, which also hosts other pods; a
  deliberate overcommit test can trigger node-level evictions, so it should run on a node the owner approves.
- Whether the memory figure to request is the light-load peak (918 MiB), the idle (854), or a heavier-load figure that has not been measured.

## 7. What this review did not do

It did not run anything and did not test any option; every density number in section 4 is arithmetic from the measured request (2072 MiB), use (854 to
918 MiB) and the documented behaviour. The KubeVirt documentation read is the main branch, not v1.8.4's. Ballooning or free-page reporting in newer
releases was not checked. CPU was not reviewed (a VM pod requests about 202 m and uses about 83 m idle and 228 m loaded; CPU did not bind at 12).
