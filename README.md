# Arcology

Run Kubernetes control planes as virtualized workloads on a management cluster, to **compress
them**: fewer resources per control plane, more control planes per physical host, fewer hosts.
Each control plane runs inside a VM (a Kata microVM or a KubeVirt VM). Isolation between
control planes comes with that boundary; density is the goal.

An *arcology* is Paolo Soleri's term for a compact, dense, self-contained habitat.

> **Status: experimental reference implementation (`v1alpha1`).** The controller creates, upgrades, repairs, backs up and deletes hosted
> control planes on three backends (Plain pods, Kata microVMs, KubeVirt VMs). It passed its own acceptance gate: three consecutive green runs per
> backend plus a game day, on one six-node lab cluster under light load ([result](docs/acceptance/G15-result.md)). It has **not** been scale-tested,
> and it is not production software. Read it as a reference design, a starting point and a set of measurements.

## What this is for

- **A reference design** for a controller that hosts Kubernetes control planes as VMs: a narrow `Backend` interface, shared datastore pools,
  per-cluster PKI and rotation, tenant backup and restore, and the Cluster API control-plane contract. Start with [docs/design.md](docs/design.md).
- **Measurements** of the three backends side by side: footprint, density, time to Ready, recovery and failure behaviour
  ([docs/results](docs/results/)). Raw logs are not published (see [hack/lab/results](hack/lab/results/README.md)).
- **A worked example of acceptance testing** for a controller: criteria A1 to A15, a gated runner and its reports ([docs/acceptance](docs/acceptance/)).
- **A decision analysis** of Kata against KubeVirt for this job, which uses this prototype for its numbers:
  [the paper](https://github.com/skeptomai/k3s-experiments/blob/master/docs/hosted-control-plane-isolation.md).

## Limits

- Measured on one six-node cluster of small machines, with light load. Nothing here is a many-tenant or heavy-load figure.
- The Kata and KubeVirt backends were validated on the Pelagos container runtime, not on containerd. Whether they behave the same on containerd is untested.
- Kata keeps guest memory in a node tmpfs (`/dev/shm`) that is capped at half the RAM by default. Size it for the number of control planes per node
  (see [docs/kata-shm-sizing.md](docs/kata-shm-sizing.md), [docs/kata-design-review.md](docs/kata-design-review.md) and the [paper](https://github.com/skeptomai/k3s-experiments/blob/master/docs/hosted-control-plane-isolation.md)).
- The lab harness and CI (`hack/lab`, `hack/ci`, `deploy/ci*`, `.forgejo`) describe the author's lab. Hostnames and addresses in them are placeholders
  (`lab-host`, `lab-nodeN`, `192.0.2.0/24`, `198.51.100.0/24`); adapt them before use. The unit tests and `make test` do not need a lab.

## Maintenance

This repository is published as a reference and is not actively maintained. Issues and pull requests may go unanswered. Forks are welcome.
See [CONTRIBUTING.md](CONTRIBUTING.md) and [SECURITY.md](SECURITY.md).

## Design

- Design: [docs/design.md](docs/design.md)
- Implementation plan, serialized with tests and exit gates: [docs/implementation-plan.md](docs/implementation-plan.md)
- Conventions followed: [docs/conventions.md](docs/conventions.md)

In short: a runtime-independent core controller, a narrow `Backend` interface (Kata, KubeVirt,
Plain), and a `DataStoreProvisioner` interface (Etcd, KinePostgres). The main resource,
`VirtualizedControlPlane`, implements the Cluster API ControlPlane contract (v1beta2) directly.
Control planes bind to shared datastore pools (`VirtualizedControlPlaneDataStore`), designed so
a tenant can later move to a dedicated pool.

## Kinds

| Kind | Scope | Short name | Purpose |
|---|---|---|---|
| `VirtualizedControlPlane` | Namespaced | `vcp` | One hosted control plane. Category `cluster-api`. |
| `VirtualizedControlPlaneDataStore` | Cluster | none | A pool of datastore capacity; `maxTenants: 1` makes it dedicated. |

API group `arcology.skeptomai.com/v1alpha1`. Samples are in `config/samples/`.

## Development

Go and the Kubebuilder layout. Tools are installed under `bin/` by the Makefile.

```
make generate manifests   # regenerate deepcopy code and CRDs
make test                 # unit and API-validation tests against a real API server (envtest)
make build
```

See [AGENTS.md](AGENTS.md) for the project rules and the Kubebuilder guide that agents (and
people) should follow.

## License

Apache License 2.0. See [LICENSE](LICENSE).
