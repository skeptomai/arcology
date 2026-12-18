# Install guide

Arcology is a Kubernetes controller that runs hosted control planes (`VirtualizedControlPlane`) on a management cluster. This guide installs the controller and the
first datastore pool. Statements marked [lab] were done on the project's lab cluster (k3s v1.35.5); the rest follow from the manifests and were not run on another cluster.

## Prerequisites

| Need | Why |
|---|---|
| A management cluster, Kubernetes 1.35 or newer | the controller and the tenants' control planes run here |
| A running etcd for the pool (three members for a real pool) with client-certificate auth and authentication enabled | tenant data lives here; the controller never creates etcd members. See [datastore-pools.md](datastore-pools.md) |
| For tenant API endpoints: Traefik with the `ingressroutetcp` CRD (`traefik.io`) and a LoadBalancer address | the shared SNI endpoint (decision D2); the controller writes `IngressRouteTCP` objects |
| For the **Kata** backend: nodes with `/dev/kvm`, Kata 4.4 (runtime-rs), a RuntimeClass `arcology-kata`, and `/dev/shm` sized for guest memory | see [Backends](#backends) and [results/kata-option-a.md](results/kata-option-a.md) |
| For the **KubeVirt** backend: KubeVirt (lab: v1.8.4) and a guest image per Kubernetes version (`make guest-image K8S_VERSION=v1.35.5`) | the control plane runs inside a VM |
| Optional: OpenBao (root-material backup), a backup store (per-tenant backups), Prometheus | see the operator guide |

## 1. Install the CRDs and the controller

```
make install                                   # the two CRDs
make deploy IMG=<registry>/arcology/manager:<tag-or-digest>
```

Or render a single manifest: `make build-installer IMG=...` writes `dist/install.yaml` (CRDs, namespace `arcology-system`, RBAC, a two-replica Deployment with leader
election, a PodDisruptionBudget, the metrics Service). The Deployment runs as non-root with a read-only root filesystem. **Use a digest in `IMG` for anything but a lab**
(see [security-review.md](security-review.md), finding 2). The repository's `config/manager` currently points at the lab registry; the release replaces it.

The image is built on the cluster with Pelagos (`make image`), not with Docker; any OCI builder works for others.

Check: `kubectl -n arcology-system get deploy arcology-controller-manager` shows 2/2 and `kubectl get crd | grep arcology` lists both CRDs.

## 2. Create a datastore pool

1. Prepare etcd and the credentials Secret as in [datastore-pools.md](datastore-pools.md).
2. Apply a `VirtualizedControlPlaneDataStore` (see `config/samples/`): `type: Etcd`, `endpoints`, `credentialsSecretRef`, `maxTenants`, `sizeLimitBytes`.
3. Wait for `Ready`: `kubectl get virtualizedcontrolplanedatastores`.

[lab] `hack/lab/setup-pool.sh` creates a three-member pool `lab-pool` and its credentials.

## 3. Create a control plane

```
kubectl apply -f config/samples/arcology_v1alpha1_virtualizedcontrolplane.yaml
kubectl get vcp -w                              # Ready and Available turn True
kubectl get secret tenant-a-kubeconfig -o jsonpath='{.data.value}' | base64 -d > tenant-a.kubeconfig
```

Time to `Available` measured in the lab: Plain about 10 s, Kata about 16 s, KubeVirt about 45 s ([results/light-load.md](results/light-load.md)).
Workers join with the join token in `<name>-join-token` (see the tutorial and [outcomes/M10.md](outcomes/M10.md)).

## Backends

| Backend | `spec.virtualization.backend` | Use when | Measured per node (lab, i5-12500) |
|---|---|---|---|
| Plain | `Plain` | tenants trust each other (ordinary pods) | 73 by CPU request |
| Kata | `Kata` | tenants must be isolated at the VM level | 32 clean with a slot cap, collapse at 38 without; 25 at default `/dev/shm` |
| KubeVirt | `KubeVirt` | VM isolation with live migration | 12 by memory request (sizing, see [kubevirt-design-review.md](kubevirt-design-review.md)) |

**Kata nodes must be configured deliberately.** Guest memory lives in `/dev/shm`; when it fills, every Kata pod on the node fails together unless the runtime refuses the pod first
(Pelagos 0.65.120 and later do; pelagos#659). Cap the number of Kata control planes per node below the `/dev/shm` capacity (about 590 MiB per control plane) or raise the `/dev/shm` size
persistently, and alert on its use. How to size it, and what the refusal looks like: [kata-shm-sizing.md](kata-shm-sizing.md).

## Uninstall

Delete the control planes first (the delete policy `Retain` or `Delete` decides what happens to datastore data), then the pools, then `make undeploy` and `make uninstall`.
