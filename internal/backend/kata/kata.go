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

// Package kata is the Kata backend: the Plain backend's Deployment, run in a Kata microVM chosen by
// a RuntimeClass. It is a thin layer (design, "The boundary"): the workload, rollout, material and
// cleanup logic are shared with Plain, and this package only shapes the pod. That keeps every
// difference between backends down to the runtime itself.
package kata

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/backend/plain"
)

// DefaultRuntimeClass is the RuntimeClass used when the spec names none.
const DefaultRuntimeClass = "kata"

// MemoryLimitFactor turns a component's memory request into the limit that sizes its share of the
// guest. Kata sizes the microVM from pod limits; with none the guest gets the runtime default
// (about 2 GiB), so limits are always set. The factor is an estimate until the footprint
// measurements (M11, density) replace it with measured values.
const MemoryLimitFactor = 4

// Backend is the Kata backend.
type Backend struct{ *plain.Backend }

var _ backend.Backend = (*Backend)(nil)

// New returns a Kata backend that stores workloads through c.
func New(c client.Client, scheme *runtime.Scheme) *Backend {
	return &Backend{Backend: &plain.Backend{Client: c, Scheme: scheme, Kind: arcologyv1alpha1.BackendKata, Shape: shape}}
}

// Validate implements backend.Backend.
func (b *Backend) Validate(vcp *arcologyv1alpha1.VirtualizedControlPlane) field.ErrorList {
	errs := b.Backend.Validate(vcp)
	if k := vcp.Spec.Virtualization.Kata; k != nil && k.RuntimeClassName == "" {
		errs = append(errs, field.Required(field.NewPath("spec", "virtualization", "kata", "runtimeClassName"), "must not be empty"))
	}
	return errs
}

// Capabilities implements backend.Backend. A Secret volume reaches a running Kata guest through the
// kubelet and the shared filesystem, so material updates need no restart (experiment 36 measured
// about a minute); an upgrade replaces pods; a Kata pod cannot live-migrate.
func (b *Backend) Capabilities() backend.Capabilities {
	return backend.Capabilities{LiveMaterialUpdate: true, InPlaceUpgrade: false, LiveMigration: false}
}

// RuntimeClassName is the RuntimeClass for vcp.
func RuntimeClassName(vcp *arcologyv1alpha1.VirtualizedControlPlane) string {
	if k := vcp.Spec.Virtualization.Kata; k != nil && k.RuntimeClassName != "" {
		return k.RuntimeClassName
	}
	return DefaultRuntimeClass
}

// shape selects the Kata runtime, applies the Kata node selector and sizes the guest.
func shape(vcp *arcologyv1alpha1.VirtualizedControlPlane, spec *corev1.PodSpec) {
	rc := RuntimeClassName(vcp)
	spec.RuntimeClassName = &rc
	if k := vcp.Spec.Virtualization.Kata; k != nil && len(k.NodeSelector) > 0 {
		spec.NodeSelector = k.NodeSelector
	}
	for i := range spec.Containers {
		withMemoryLimit(&spec.Containers[i])
	}
}

// withMemoryLimit gives the container a memory limit if it has none, so the guest is sized from the
// pod's resources and not from the runtime default. An operator's own limit is kept.
func withMemoryLimit(c *corev1.Container) {
	if _, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
		return
	}
	req, ok := c.Resources.Requests[corev1.ResourceMemory]
	if !ok {
		return
	}
	if c.Resources.Limits == nil {
		c.Resources.Limits = corev1.ResourceList{}
	}
	c.Resources.Limits[corev1.ResourceMemory] = *resource.NewQuantity(req.Value()*MemoryLimitFactor, req.Format)
}
