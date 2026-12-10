# Kata backend: design review (before further testing)

Written 2026-12-03. Prompted by the finding that the Kata backend and its node install were built on Kata's defaults without reviewing how Kata
allocates guest memory (see the paper's section "A known weakness of this comparison"). This review reads Kata 4.4.0's source (the version installed
on lab-node9) and documentation first, lists the options with their costs, and says what to test. Source: `kata-containers` tag 4.4.0, cloned read-only;
paths below are relative to its root. [S] = read in source or docs, [M] = observed on this cluster, [I] = inference, [?] = unknown.

## 1. What the current design does

- The backend (`internal/backend/kata`, 104 lines) layers one `RuntimeClass` (`arcology-kata`, no overhead) and a memory limit of 4 times the request
  on the Plain backend. The node install script (`hack/envs/kata-node/install.sh`) installs the stock 4.4.0 static tarball and the stock
  `runtime-rs` QEMU configuration with `shared_fs = "virtio-fs"`.
- Result [M]: each microVM's guest RAM is a file in the host's `/dev/shm` (`memory-backend-file`, `share=on`, size 1440M), a tmpfs capped at 50% of RAM.
  About 590 MB is touched per control plane, so 25 fit; at 70% cap, 36. Past the cap the Ready ones fail too.

## 2. Why Kata does this [S]

`src/runtime-rs/crates/hypervisor/src/qemu/cmdline_generator.rs` (around lines 3040 and 3290): if `shared_fs` is unset or `none`, QEMU gets
`memory-backend-ram` (anonymous memory). If virtio-fs is on, `add_virtiofs_share()` installs `memory-backend-file` at `/dev/shm` with `share=on`,
because `virtiofsd` is a separate process that must map the guest's memory. The path is hard-coded; the runtime-rs configuration has no setting for
it. `qmp.rs` (line 551) applies the same rule to hot-added memory. So **the tmpfs backing is a consequence of choosing virtio-fs, not an independent
Kata setting**, and avoiding it means avoiding virtio-fs.

## 3. What Kata itself recommends [S]

- **`RuntimeClass.overhead`:** Kata's own Helm chart (`tools/packaging/kata-deploy/helm-chart/kata-deploy/templates/runtimeclasses.yaml`) declares
  `overhead.podFixed` of **320Mi memory and 250m CPU for `qemu-runtime-rs`** by default (130Mi / 250m for Cloud Hypervisor, Dragonball and
  Firecracker). It says the VMM runs inside the pod cgroup, so too little overhead gets it OOM-killed. We declared none. Our measured extra
  footprint (609 minus 265 = 344 MiB) matches Kata's number, so this was a gap we could have closed from upstream's own default.
- **Sizing:** `docs/how-to/how-to-size-sandbox-overhead-runtime-rs.md`: with static sandbox sizing (the runtime-rs default),
  `vm_memory = requested_memory + overhead_memory`, so the guest size follows the pod's memory **limits** and limits must be set. Our limit factor of 4
  therefore directly sets the 1440 MB guest. It says `podFixed` depends on the file-sharing mechanism (virtio-fs versus others) and offers several
  RuntimeClasses by size as an option.
- **Block-based images instead of virtio-fs:** `docs/kata-deploy-runtimeclasses.md` and `docs/how-to/how-to-use-erofs-snapshotter-with-kata.md`:
  the packaged runtime-rs class for this setup (listed in `docs/kata-deploy-runtimeclasses.md`) sets `shared_fs = "none"`, uses a minimal `qemu-no-shared-fs` build (shipped in our `/opt/kata/bin`),
  and delivers container layers as block devices through **containerd's EROFS snapshotter** (containerd 2.2 or newer, erofs-utils 1.8.2 or newer),
  "avoiding a shared-filesystem daemon" and giving "smaller memory footprints".

## 4. Options

| | What changes | Fixes the shared-tmpfs failure | Cost and risk | Status |
|---|---|---|---|---|
| **A. Keep virtio-fs, configure it properly** | Size `/dev/shm` for the per-node count (a persistent mount option); declare `overhead.podFixed` (about 320Mi, 250m); cap Kata control planes per node (see below) | Avoids it by never reaching the cap; the failure mode remains if the cap is missed | Smallest change; works on Pelagos today. The tmpfs is host-global, so one tenant type can starve other users of `/dev/shm`. Overhead alone does not stop it: requests of 352 + 320 MiB allow about 46 per node, but 25 fit in the default tmpfs [I] | **tested 2026-12-03, see `results/kata-option-a.md`**: 32 slots ran clean, extra slots hit the tmpfs at 36 |
| **B. `shared_fs = none` with block-based images** | Anonymous guest RAM; no `virtiofsd` per pod; EROFS snapshotter delivers layers | Removes the cause. Guest memory is then ordinary cgroup-charged memory, so exceeding a limit would be a per-pod OOM kill, not a node-wide tmpfs failure [I] | **Needs containerd 2.2+ with the EROFS snapshotter. The lab runs Pelagos, which is not containerd, so this likely needs Pelagos work or cannot be run here [I].** The target management cluster is containerd; its version is not known here [?]. Also unknown: how Secrets, ConfigMaps, projected tokens and `emptyDir` volumes reach the guest without a shared filesystem [?]; control planes depend on Secret volumes for PKI | untested; key unknown |
| **C. Other VMM** | Cloud Hypervisor (`configuration-clh-runtime-rs.toml`) or Dragonball (built-in VMM) instead of QEMU | Unknown. Dragonball's default memory type is `shmem` (`dragonball/inner.rs`), Cloud Hypervisor exposes `shared`, `hugepages` and `prefault` options (`ch-config/src/lib.rs`); whether either avoids a size-capped tmpfs with virtio-fs was not established here [?] | Smaller VMM footprint (Kata's overhead default is 130Mi against QEMU's 320Mi); different device model; whether Pelagos's shim integration supports them is unknown [?] | not read in depth |
| **D. Huge pages** | `enable_hugepages = true` | Moves guest RAM to hugetlbfs, a separate pool; trades the tmpfs cap for a pre-reserved huge page pool | Node-level reservation, memory not shared with other pods; changes the capacity arithmetic completely [I] | untested |
| **E. Do nothing, state the limit** | Document 25 per node (36 at 70%) | No | Leaves the C1 score as is; not a design | what the paper says now |

### Admission cap (part of A)

The scheduler has no notion of the tmpfs. Options: an extended resource on the Kata node (for example `arcology.io/kata-slots`) set to the tmpfs
size divided by the measured touched memory, requested by each Kata pod; or a lower `maxPods` on the Kata node; or `ResourceQuota` on pod count.
The extended resource is the most direct, because it makes the limit visible to the scheduler instead of discovered at failure [I].

## 5. What I would test, in order

1. **Option A, fully configured.** `/dev/shm` sized at about 90% of RAM or a computed value, `overhead.podFixed` 320Mi / 250m, and a slot
   resource set below the measured collapse point. Re-run the density sweep with Kata past the old limit (to the new cap) and confirm: no collapse,
   the scheduler stops at the cap, and what actually fails when memory runs out (the system call that was never observed).
2. **Read how runtime-rs delivers Secret and `emptyDir` volumes when `shared_fs = none`** (a source read, no cluster time). **Done, see "Option B,
   documented" below:** volumes are delivered, so B is viable on the volume question.
3. **If B is viable and a containerd 2.2 node is available** (not the Pelagos nodes), measure it: per-control-plane memory, density, and failure
   behaviour. If only Pelagos is available, record B as untestable here and name what Pelagos would need.
4. **Option C only if A and B leave a gap.** Check Cloud Hypervisor's memory backing with virtio-fs by source first.

## 6. Decisions for the owner

- Whether Pelagos nodes are the right place to judge Kata at all, since options that depend on containerd features (B) cannot run on them, and the
  work target is containerd.
- Whether to apply option A's pieces to `hack/envs/kata-node/install.sh` and the backend (overhead on the RuntimeClass, the slot resource,
  the tmpfs size) as the baseline configuration, so later results are for a configured Kata, not a default one.
- Whether the same review should now be done for the KubeVirt backend (memory request sizing, `virt-launcher` overhead, what happens past 12 per
  node), since the comparison is uneven until it is.

## 7. What this review did not do

It did not run anything on the cluster beyond reading lab-node9's config and a live QEMU command line. Every "fixes the failure" statement above is
inference until option A is run. Cloud Hypervisor and Dragonball were identified from option names in source, not read for their memory behaviour.

## 8. Option B, documented (not run here: Pelagos is not containerd)

Decision (owner, 2026-12-03): do not pursue B on the lab. The lab's runtime is Pelagos, which has no containerd image store or snapshotters, and the
EROFS path is a containerd 2.2 feature. B is recorded here so it can be evaluated on a containerd node (such as the target management cluster).

**What B is.** `shared_fs = "none"` in the runtime-rs configuration, a QEMU without shared-filesystem devices (the 4.4.0 tarball ships
`qemu-system-x86_64-no-shared-fs`), and container image layers delivered as block devices by containerd's EROFS snapshotter (containerd 2.2 or newer,
erofs-utils 1.8.2 or newer, kernel `erofs` module). Kata's packaged runtime-rs class for this setup is the example, and `kata-deploy` can set up
the snapshotter on a node (`docs/how-to/how-to-use-erofs-snapshotter-with-kata.md`, `docs/kata-deploy-runtimeclasses.md`) [S].

**What it removes.** With no virtio-fs, `cmdline_generator.rs` gives the guest anonymous RAM (`memory-backend-ram`), not a file in `/dev/shm`, and
there is no `virtiofsd` process per pod. The shared tmpfs ceiling goes away: guest memory is charged to the pod's cgroup like any process memory, so
running out would be a per-pod event bounded by the pod's limits [I]. Kata's own documentation claims lower overhead and smaller memory footprints [S],
which is not measured here [?].

**Do Secret, ConfigMap and `emptyDir` volumes still work?** Yes by source reading (`resource/src/volume/share_fs_volume.rs`, `volume/mod.rs`) [S], which
was the key unknown for a control plane that mounts PKI as Secrets:
- A Secret, ConfigMap or projected volume is a host directory from the kubelet. With no shared filesystem, runtime-rs **copies the directory into
  the guest through the agent** at start and, for watchable volumes, runs a watcher that copies changes in afterwards. This is the same polling
  mechanism the paper already describes for virtio-fs (experiment 36 measured 57 s through it), so live updates are expected to keep working [I].
- An `emptyDir` is handled as guest-local storage (or a block-backed volume depending on the emptyDir mode), with a logged warning that the kubelet
  cannot enforce a `sizeLimit` eviction [S]. It lives in the guest's memory or disk, so it counts against the guest's size.
- The copies and any guest-local `emptyDir` are guest memory, so the `memory` limit (which sizes the guest) must cover them [I].

**What would have to be true to adopt B.** A containerd 2.2 or newer node with the EROFS snapshotter and differ configured; Kata and the CRI pointed at
the snapshotter; a re-measurement of per-control-plane memory (the 609 MiB figure is for virtio-fs) and of the failure behaviour at a memory limit;
and a check that the control plane's Secrets (PKI rotation, the largest being the Secret sizes against the watcher's limits) still propagate. **Not
known:** the containerd version on the target, and whether the EROFS snapshotter is supported on the target's node image [?].

**What B does not fix.** The scheduler still needs `RuntimeClass.overhead` for the VMM's own memory (about 320Mi for QEMU), and Kata's guest size still
follows the pod's memory limits. A and B are compatible: B removes the shared ceiling; A's overhead and sizing stay.

## 9. Option A, tested (2026-12-03)

Result file: `docs/results/kata-option-a.md`. With `/dev/shm` at 70%, overhead 320Mi/50m plus one slot, and 32 slots, 32 control planes ran clean and the
33rd to 36th were refused by the scheduler (no collapse). With 48 slots, 36 fit (tmpfs 100% used) and at 38 running control planes were lost (VMM exit
status 255; no SIGBUS or ENOSPC line seen). So option A closes the failure at capacity, provided the slot count stays below tmpfs size divided by
touched memory per VM (36 here). Decisions still open for the owner: persist the tmpfs size (`PERSIST=1`) and make the sized class the default
`arcology-kata`; the install script's RuntimeClass now declares 320Mi/50m overhead (CPU measured, not Kata's 250m default), but not the slot resource.
