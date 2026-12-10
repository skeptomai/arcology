/*
Copyright 2026 The Arcology Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package backend defines the Backend interface from the design and a fake for tests. The real
// backends arrive in M6 (Plain), M11 (Kata) and M12 (KubeVirt). The supporting types here are the
// smallest that make the interface usable; M5 and M6 extend them.
package backend

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

// ControlPlaneSpec is the runtime-neutral description of what to run: rendered once by the core
// and identical for every backend (design, "The boundary").
type ControlPlaneSpec struct {
	Version    string
	Replicas   int32
	Components []ComponentSpec // kube-apiserver, kube-controller-manager, kube-scheduler
	Material   []MaterialRef   // Secrets that must exist in the workload
	Endpoint   Endpoint
}

// Endpoint is where the API is published.
type Endpoint struct {
	Host string
	Port int32
}

// ComponentSpec maps almost one-to-one onto a container.
type ComponentSpec struct {
	Name  string
	Image string
	// Command overrides the image entrypoint. The Kubernetes images are built around go-runner, which
	// would take our flags as its own, so the binary is named explicitly (as kubeadm does).
	Command   []string
	Args      []string
	Env       []EnvVar
	Ports     []Port
	Probes    Probes
	Mounts    []MountRef
	Resources corev1.ResourceRequirements
}

// EnvVar is an environment variable.
type EnvVar struct{ Name, Value string }

// Port is a named container port.
type Port struct {
	Name string
	Port int32
}

// Probe is an HTTPS health probe.
type Probe struct {
	Path                string
	Port                int32
	InitialDelaySeconds int32
	PeriodSeconds       int32
	FailureThreshold    int32
}

// Probes are a component's startup, liveness and readiness probes (any may be nil).
type Probes struct{ Startup, Liveness, Readiness *Probe }

// MountRef says which Material appears at which path, optionally limited to some keys (so the
// API server can see the CA certificate without the CA key).
type MountRef struct {
	Material string
	Path     string
	Keys     []string
}

// WorkloadStatus and WorkloadHealth report the backend's own view of the workload.
type WorkloadStatus struct{ ReadyReplicas, UpdatedReplicas int32 }
type WorkloadHealth struct {
	Running  bool
	Replicas int32
	// Versions are the Kubernetes versions running now, oldest first (two during a rolling upgrade).
	Versions []string
	// VersionReplicas is how many ready replicas run each version in Versions.
	VersionReplicas map[string]int32
	// RolloutFailed is true when a rollout has stopped making progress (the new pods never become ready);
	// the old version keeps serving. RolloutMessage says why.
	RolloutFailed  bool
	RolloutMessage string
}

// MaterialRef names material by a logical name and the Secret that holds it.
type MaterialRef struct {
	Name, SecretName string
	// RestartOnChange marks material the components read only at start (client certificates and
	// kubeconfigs). When it changes the workload is rolled, one replica at a time, so rotation needs no downtime.
	RestartOnChange bool
}

// RollPlan and RollProgress drive upgrades.
type RollPlan struct{ TargetVersion string }
type RollProgress struct {
	Done bool
	Step int
}

// Capabilities lets the core choose live update versus restart.
type Capabilities struct {
	LiveMaterialUpdate bool
	InPlaceUpgrade     bool
	LiveMigration      bool
}

// Backend is the design's Backend interface.
type Backend interface {
	Name() string
	Validate(vcp *arcologyv1alpha1.VirtualizedControlPlane) field.ErrorList
	Reconcile(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, desired ControlPlaneSpec) (WorkloadStatus, error)
	Observe(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) (WorkloadHealth, error)
	Roll(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, plan RollPlan) (RollProgress, error)
	Deliver(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, changed []MaterialRef) (bool, error)
	Cleanup(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) error
	Capabilities() Capabilities
}

// Watcher is implemented by a backend whose workloads are objects the controller does not already watch (the KubeVirt
// backend's VirtualMachines). The controller watches them only if their kind is installed in the cluster, so a manager
// can run on a cluster without the matching CRDs.
type Watcher interface {
	WatchedObjects() []client.Object
}
