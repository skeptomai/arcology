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

// Package lifecycle holds finalizer, pause and server-side-apply helpers shared by reconcilers.
package lifecycle

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

const (
	// Finalizer guards deletion of a VirtualizedControlPlane until the backend and datastore
	// have been cleaned up.
	Finalizer = "arcology.skeptomai.com/finalizer"

	// PausedAnnotation is the Cluster API pause annotation. CAPI contract.
	PausedAnnotation = "cluster.x-k8s.io/paused"

	// EndpointFieldManager is the server-side-apply field manager for the one spec field the
	// controller writes (controlPlaneEndpoint). It is distinct from GitOps tools' managers, so
	// the two never fight over fields. The design (GitOps row) requires this.
	EndpointFieldManager = "arcology-controlplane-endpoint"

	// StatusFieldManager owns status writes.
	StatusFieldManager = "arcology-controller"
)

// EnsureFinalizer adds the finalizer if absent. It is idempotent and reports whether the object
// changed (the caller then persists it).
func EnsureFinalizer(obj client.Object) bool { return controllerutil.AddFinalizer(obj, Finalizer) }

// RemoveFinalizer removes the finalizer if present. It is idempotent and reports whether the
// object changed.
func RemoveFinalizer(obj client.Object) bool { return controllerutil.RemoveFinalizer(obj, Finalizer) }

// HasFinalizer reports whether the finalizer is present.
func HasFinalizer(obj client.Object) bool { return controllerutil.ContainsFinalizer(obj, Finalizer) }

// PauseReason says why reconciliation is paused, or is empty when it is not.
type PauseReason string

const (
	NotPaused         PauseReason = ""
	PausedByCluster   PauseReason = "ClusterPaused"
	PausedByAnnotated PauseReason = "AnnotationPaused"
)

// ClusterGVK is the Cluster API Cluster kind, read as unstructured so this module does not
// depend on the Cluster API Go types. CAPI contract: v1beta2.
var ClusterGVK = schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "Cluster"}

// IsPaused applies the Cluster API pause rule: paused if the owning Cluster has spec.paused true
// or the object carries the cluster.x-k8s.io/paused annotation (any value, as in Cluster API).
// owner is the Cluster, or nil when there is none (standalone use).
func IsPaused(obj metav1.Object, owner *unstructured.Unstructured) PauseReason {
	if _, ok := obj.GetAnnotations()[PausedAnnotation]; ok {
		return PausedByAnnotated
	}
	if owner != nil {
		if p, found, err := unstructured.NestedBool(owner.Object, "spec", "paused"); err == nil && found && p {
			return PausedByCluster
		}
	}
	return NotPaused
}

// ClusterName is the name used in Cluster API Secret names: the owning Cluster's name when an
// ownerReference names one, otherwise the object's own name.
func ClusterName(obj metav1.Object) string {
	for _, ref := range obj.GetOwnerReferences() {
		if gv, err := schema.ParseGroupVersion(ref.APIVersion); err == nil && gv.Group == ClusterGVK.Group && ref.Kind == ClusterGVK.Kind {
			return ref.Name
		}
	}
	return obj.GetName()
}

// OwnerCluster fetches the Cluster that owns obj through an ownerReference, or nil if none is
// referenced. A referenced Cluster that does not exist (or whose kind is not installed) is also
// nil, with found false, so a standalone control plane without Cluster API still works.
func OwnerCluster(ctx context.Context, c client.Reader, obj metav1.Object) (*unstructured.Unstructured, error) {
	for _, ref := range obj.GetOwnerReferences() {
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err != nil || gv.Group != ClusterGVK.Group || ref.Kind != ClusterGVK.Kind {
			continue
		}
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(ClusterGVK)
		if err := c.Get(ctx, client.ObjectKey{Namespace: obj.GetNamespace(), Name: ref.Name}, u); err != nil {
			if apierrors.IsNotFound(err) || isNoMatch(err) {
				return nil, nil
			}
			return nil, fmt.Errorf("get owner Cluster %q: %w", ref.Name, err)
		}
		return u, nil
	}
	return nil, nil
}

func isNoMatch(err error) bool { return meta.IsNoMatchError(err) || runtime.IsNotRegisteredError(err) }

// ApplyEndpoint writes spec.controlPlaneEndpoint with server-side apply under EndpointFieldManager,
// sending only that field. Force is set because this manager is the only legitimate owner.
func ApplyEndpoint(ctx context.Context, c client.Client, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	endpoint arcologyv1alpha1.APIEndpoint) error {
	// Unstructured on purpose: a typed object would serialize required fields at their zero
	// values and so claim ownership of fields this manager must not own.
	patch := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": arcologyv1alpha1.GroupVersion.String(),
		"kind":       "VirtualizedControlPlane",
		"metadata":   map[string]any{"name": vcp.Name, "namespace": vcp.Namespace},
		"spec": map[string]any{"controlPlaneEndpoint": map[string]any{
			"host": endpoint.Host, "port": int64(endpoint.Port),
		}},
	}}
	return c.Apply(ctx, client.ApplyConfigurationFromUnstructured(patch), client.FieldOwner(EndpointFieldManager), client.ForceOwnership)
}
