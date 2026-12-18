# Kata nodes: size `/dev/shm` before you deploy

**Prerequisite for the Kata backend.** Each Kata control plane keeps its guest RAM in a file on the node's `/dev/shm`, a memory-backed
filesystem (tmpfs). The default cap is **50% of the node's RAM**. That cap, not CPU or scheduler memory, is what limits how many Kata
control planes one node can hold.

## What was measured

- Guest RAM is about **590 MiB of `/dev/shm` per control plane** (a small one; the pod's own overhead is larger, see the
  [operator guide](operator-guide.md)).
- On a 31 GB node, at the default 50%: **25 control planes ran clean, the 26th collapsed the node's Kata pods** (the VMM was killed with SIGBUS,
  and every Kata pod on the node went with it). At 70% the cliff moved to 36 and 37 ([kata-design-review.md](kata-design-review.md)).
- With a slot cap (a scheduler limit on Kata pods per node) 32 ran clean at 70%.
- Pelagos 0.65.120 and later (pelagos PR #667) add an **admission guard**: it refuses a Kata sandbox when free `/dev/shm` is below the pod's
  memory limit (640 MiB if it has none) plus 256 MiB. With the guard at the default size, 23 were admitted and the 24th was refused. These
  figures come from one lab, on the Pelagos runtime. Whether containerd behaves the same is untested.

## Working out the density for your nodes

```
shm_capacity   = node RAM x shm_fraction            (default fraction 0.50)
control planes ~ (shm_capacity - 256 MiB) / 600 MiB   (leave a margin; do not plan to the last pod)
```

Computed from the formula, not measured (the measured cliffs were 25 and 36/37 on the 31 GB node, so plan below these):

| Node RAM | `/dev/shm` at 50% | about | `/dev/shm` at 70% | about |
|---|---|---|---|---|
| 16 GB | 8 GB | 13 | 11 GB | 18 |
| 32 GB | 16 GB | 26 | 22 GB | 37 |
| 64 GB | 32 GB | 54 | 45 GB | 75 |

Raising the fraction is not free: tmpfs pages are only used when written, but they come out of the same RAM as everything else on the node.
Leave room for the kubelet, the runtime, the pods' own memory, and the host. On a 31 GB node, 70% left about 9 GB for all of that.

## Setting the size so it survives a reboot

A live remount is lost at reboot: `mount -o remount,size=70% /dev/shm`.

An `/etc/fstab` entry for `/dev/shm` was tried and **did not work** on the lab nodes (systemd's fstab generator accepted the line but created
no mount unit). What does work is a oneshot unit that runs the remount before the container runtime and the kubelet start:

```ini
# /etc/systemd/system/shm-size.service
[Unit]
Description=Size /dev/shm for Kata guest memory
After=local-fs.target
Before=containerd.service k3s.service k3s-agent.service
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/bin/mount -o remount,size=70% /dev/shm
[Install]
WantedBy=multi-user.target
```

Run `systemctl daemon-reload && systemctl enable --now shm-size.service`, then check `findmnt /dev/shm`. Adjust `Before=` for your runtime
(for Pelagos: `pelagos-cri.service`).

On Pelagos 0.65.121 and later, the shim-handlers script does this for you: `pelagos-cri-shim-handlers add kata=... --size-dev-shm 70%` installs the same kind of
unit, and without that flag it warns when `/dev/shm` is too small for the pod count you expect (`--shm-pods N`). See
[pelagos#669](https://github.com/pelagos-containers/pelagos/issues/669) and the Pelagos `docs/SHIM_HANDLERS_GUIDE.md`.

## What an operator sees when it is too small

With the guard (Pelagos 0.65.120+), the sandbox is refused and the pod stays Pending with a message like this (the numbers are illustrative):

```
/dev/shm has 118 MiB free but the sandbox needs 896 MiB (guest RAM is file-backed there); enlarge it (e.g. `mount -o remount,size=70% /dev/shm`)
or reduce Kata pod density (#659)
```

(The numbers vary with the pod's memory limit.) Without the guard, or on another runtime, the symptom is worse: the first sign is that **several
Kata pods on the node die together**, with the VMM exiting on SIGBUS and no clear error in the pod. Alert on `/dev/shm` use
(`node_filesystem_avail_bytes{mountpoint="/dev/shm"}`) and cap the Kata pods per node below the capacity you computed.

## Checklist

1. Compute the control planes per node you need, and the fraction that gives it, from the table above.
2. Check the node's memory headroom at that fraction.
3. Install the persistent remount, and verify with `findmnt /dev/shm` after a reboot.
4. Cap Kata control planes per node (slots) below the capacity, and alert on `/dev/shm` use.
