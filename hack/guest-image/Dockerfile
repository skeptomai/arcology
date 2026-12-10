# Guest image for the KubeVirt backend (decision D5): a container disk that boots a Debian guest running the Kubernetes control plane as
# systemd units, started by the guest agent. Built on the cluster with Pelagos (`make guest-image K8S_VERSION=v1.35.5`), never Docker.
# One image per Kubernetes version. Inputs are pinned: the base image tag, the Debian suite, and a SHA-256 for every kube binary
# (hack/guest-image/versions.txt).
#
# Output layout (what KubeVirt expects):
#   /disk/disk.qcow2   the root file system (ext4 written by mkfs.ext4 -d, no loop device or root needed), compressed qcow2
#   /boot/vmlinuz      kernel (direct kernel boot, no bootloader)
#   /boot/initrd       initial ramdisk
ARG BASE_IMAGE=golang:1.26
ARG DEBIAN_IMAGE=debian:bookworm-slim

FROM ${BASE_IMAGE} AS agent
WORKDIR /workspace
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/guest-agent cmd/guest-agent
COPY internal/guestagent internal/guestagent
COPY internal/guestmanifest internal/guestmanifest
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/guest-agent ./cmd/guest-agent

FROM ${DEBIAN_IMAGE} AS rootfs
ARG K8S_VERSION
ENV DEBIAN_FRONTEND=noninteractive
RUN test -n "${K8S_VERSION}" || (echo "set --build-arg K8S_VERSION=vX.Y.Z" >&2; exit 1)
RUN apt-get update -qq \
 && apt-get install -y -qq --no-install-recommends systemd systemd-sysv systemd-resolved udev kmod iproute2 ca-certificates procps util-linux \
      linux-image-cloud-amd64 initramfs-tools e2fsprogs qemu-utils curl \
 && rm -rf /var/lib/apt/lists/*

COPY hack/guest-image/versions.txt /versions.txt
RUN set -eu; for c in kube-apiserver kube-controller-manager kube-scheduler; do \
      h="$(awk -v v="${K8S_VERSION}" -v c="$c" '$1==v && $2==c {print $3}' /versions.txt)"; \
      test -n "$h" || { echo "no pinned checksum for ${K8S_VERSION} $c in versions.txt" >&2; exit 1; }; \
      curl -fsSL -o "/usr/local/bin/$c" "https://dl.k8s.io/release/${K8S_VERSION}/bin/linux/amd64/$c"; \
      echo "$h  /usr/local/bin/$c" | sha256sum -c -; \
      chmod 0755 "/usr/local/bin/$c"; \
    done

COPY --from=agent /out/guest-agent /usr/local/bin/guest-agent
RUN set -eu; \
    printf '[Unit]\nDescription=Arcology guest agent\nAfter=local-fs.target systemd-networkd.service\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/guest-agent\nRestart=always\nRestartSec=2\nStandardOutput=journal+console\nStandardError=journal+console\n\n[Install]\nWantedBy=multi-user.target\n' > /etc/systemd/system/arcology-agent.service; \
    printf '[Match]\nName=e*\n\n[Network]\nDHCP=yes\n' > /etc/systemd/network/10-dhcp.network; \
    printf 'virtiofs\nvirtio_net\nvirtio_blk\n' > /etc/modules-load.d/arcology.conf; \
    systemctl enable arcology-agent.service systemd-networkd.service systemd-resolved.service; \
    ln -sf /run/systemd/resolve/stub-resolv.conf /etc/resolv.conf; \
    echo arcology-guest > /etc/hostname; : > /etc/machine-id; \
    passwd -l root >/dev/null; \
    rm -f /etc/systemd/system/getty.target.wants/* 2>/dev/null || true

# The builder injects its own resolv.conf and hosts into every build step, and the copy below packages them, so the guest's own are put
# back: resolv.conf is the systemd-resolved stub (the DNS servers and search domains from DHCP then apply) and hosts is minimal.
# (No comment lines inside a RUN: Pelagos' parser ends the instruction at one.)
# Pack the root file system into an ext4 image without root-only tools: mkfs.ext4 -d copies a directory into the new file system.
RUN set -eu; mkdir -p /rootfs /out; \
    tar -C / --exclude=./rootfs --exclude=./out --exclude=./proc --exclude=./sys --exclude=./dev --exclude=./run --exclude=./tmp \
        --exclude=./versions.txt -cf - . | tar -C /rootfs -xf -; \
    mkdir -p /rootfs/proc /rootfs/sys /rootfs/dev /rootfs/run /rootfs/tmp; chmod 1777 /rootfs/tmp; \
    rm -f /rootfs/etc/resolv.conf /rootfs/etc/hosts; ln -s ../run/systemd/resolve/stub-resolv.conf /rootfs/etc/resolv.conf; \
    printf '127.0.0.1 localhost\n127.0.1.1 arcology-guest\n' > /rootfs/etc/hosts; \
    cp /boot/vmlinuz-* /out/vmlinuz; cp /boot/initrd.img-* /out/initrd; \
    used="$(du -sm /rootfs | cut -f1)"; size=$(( used + used / 4 + 128 )); \
    truncate -s "${size}M" /out/disk.img; mkfs.ext4 -F -q -L arcology-root -d /rootfs /out/disk.img; \
    qemu-img convert -f raw -O qcow2 -c /out/disk.img /out/disk.qcow2; rm /out/disk.img; \
    chmod 0644 /out/vmlinuz /out/initrd /out/disk.qcow2; ls -l /out

FROM scratch
COPY --from=rootfs /out/disk.qcow2 /disk/disk.qcow2
COPY --from=rootfs /out/vmlinuz /boot/vmlinuz
COPY --from=rootfs /out/initrd /boot/initrd
