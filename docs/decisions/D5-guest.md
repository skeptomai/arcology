# D5: Guest image and how components run (KubeVirt backend)

**Status:** decided 2026-11-25 (milestone M12), owner approved the direction: **systemd units** inside the guest.

## Context

The Kata backend runs the stock upstream component images as containers. A KubeVirt VM has no container runtime to run those images, so the
backend must put the Kubernetes binaries into a guest and start them. The design (docs/design.md, "The backends") assumed systemd units
[I]; the plan asks M12 to confirm or change that before building the image pipeline (decision D5).

## Decision

1. **Components run as systemd units** in the guest, one unit each for `kube-apiserver`, `kube-controller-manager` and `kube-scheduler`,
   rendered from the same `ControlPlaneSpec` every backend gets (Command, Args, Env, Ports, Mounts, Resources). Units use `Restart=always`
   and `Type=simple`. There is no kubelet, no container runtime and no static-pod machinery in the guest.
2. **A small guest agent** (a Go binary, a unit of its own, started first) does what the kubelet does for the Kata backend:
   - mounts the virtiofs shares that carry the material under `/run/arcology/material/<name>/`;
   - builds each component's view of that material: a directory per mount path with **symlinks** to only the listed keys (this preserves
     the "limited keys" behaviour, for example the CA certificate without the CA key); symlinks into a virtiofs share update as the Secret updates;
   - reads the rendered unit files from a share, enables and starts them, restarts a component whose `RestartOnChange` material changed;
   - runs the component HTTPS probes locally and publishes the result; **the endpoint probe from the controller stays the source of truth**.
3. **Guest image: a container disk per Kubernetes version**, built with Pelagos on the cluster (never Docker) and pushed to the local registry:
   a minimal Debian root file system (systemd, ca-certificates, iproute2, the guest agent, the pinned kube binaries each verified by SHA-256),
   written as an ext4 image with `mkfs.ext4 -d` (no root, no loop devices), booted with KubeVirt direct kernel boot (kernel and initrd from the same
   pinned Debian package set). One image per Kubernetes version; the image tag is the version, and the build is reproducible from pinned inputs.
4. **Material delivery:** virtiofs by default (live update, no restart; `Capabilities.LiveMaterialUpdate` true). CloudInit delivery
   stays supported as the non-live fallback (`LiveMaterialUpdate` false, so the core rotates by rolling).
5. **Workload:** one `VirtualMachine` (run strategy Always) per replica; `Roll` replaces one VM at a time; the PodDisruptionBudget and topology
   spread match the Plain backend; VM eviction strategy is the field `spec.virtualization.kubeVirt.evictionStrategy`, default `None`: a drain evicts the VM's pod and the VM starts again elsewhere. M13 first used `LiveMigrateIfPossible`, expecting it to fall back to a restart where the lab has no shared storage; the real drain showed that is wrong (the evacuation migration blocks the drain until it times out, and in the lab its target pod could not even pull the image, pelagos#662).
6. **Silent failure** (the paper's D2): the VM can stay Running while the apiserver inside it is dead. `Observe` reports VM state only; the
   endpoint probe decides `Available`, with a specific reason when it fails.

## Why

- **Smallest thing that works.** Three long-running processes do not need an orchestrator. Static pods would add a kubelet, a container
  runtime and image distribution inside every guest, which costs memory per control plane, and density is the goal.
- **Same inputs for every backend.** The units are a rendering of the same `ComponentSpec`; nothing in the core changes.
- **Rotation without restart** works with virtiofs (measured in experiment 36), and symlinks keep per-component key limits without copying secrets.
- **Reproducible and Pelagos-only.** `mkfs.ext4 -d` plus direct kernel boot needs no bootloader, libguestfs or privileged loop mounts in the build.

## Alternatives not taken

- **Static pods with a guest kubelet and containerd:** reuses the stock images, but a guest runs a full node stack for three processes.
- **Cloud-init only:** simple, but material never updates, so every rotation becomes a roll.
- **A distro cloud image customised after the fact (virt-customize):** needs libguestfs, and probably /dev/kvm, in the build job.

## Risks and open points (checked early in M12)

- Direct kernel boot and the virtiofs gate need to work on the lab's KubeVirt v1.8.4 and Pelagos; verify with a spike (a VM that boots, mounts a virtiofs share and serves HTTPS) before building the rest.
- Pod-network binding for the VM and how the endpoint Service reaches it (the worker VM in M10 already uses bridge binding on the pod network).
- Guest sizing: VM memory and CPU come from the component resources, with a floor for the guest OS.
- Probe truthfulness: the guest agent's local probes are advisory only.
