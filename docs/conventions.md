# Conventions

Arcology deliberately follows existing Kubernetes and Cluster API conventions instead of
inventing its own, and says so in the code. Comments marked `CAPI contract` or `K8s convention`
in `api/v1alpha1/` show which parts of the API are inherited; everything else is ours.

The full table (31 conventions, each marked Followed, Not applicable, Deferred or a noted
choice) and the reasoning live in the design, section "Conventions we follow":
[design.md](design.md).

Sources: the [Cluster API ControlPlane contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/control-plane)
(v1beta2), the [Kubernetes API conventions](https://github.com/kubernetes/community/blob/master/contributors/devel/sig-architecture/api-conventions.md),
the [Kubebuilder good practices](https://book.kubebuilder.io/reference/good-practices), and
[kstatus](https://pkg.go.dev/sigs.k8s.io/cli-utils/pkg/kstatus).

The conventions that are checked by tests (`internal/controller/api_validation_test.go`, run
against a real API server) are: CamelCase enum values, field bounds, the union rules between
`virtualization.backend` and its settings, immutability of the backend, the datastore reference
and the datastore type, defaults, and cluster scoping of the datastore kind.

Cluster API contract details confirmed in M9 (sources: the v1.14.4 source tree, and the A13 suite in the nested
environment): `status.versions` is a list of `{version, replicas}` (replicas at least 1); the control plane is
paused when `Cluster.spec.paused` is true or the `cluster.x-k8s.io/paused` annotation is set (an OR); the scale
subresource paths are `.spec.replicas`, `.status.replicas` and `.status.selector`; and the Cluster's
`ControlPlaneAvailable` condition is a copy (status, reason, message) of the control plane's `Available`
condition, with a fallback on `controlPlaneInitialized` when that condition is missing. No entries remain unconfirmed.

Conditions have positive polarity (True means healthy) except `Reconciling` and `Stalled`,
which follow kstatus. See `api/v1alpha1/conditions.go`.
