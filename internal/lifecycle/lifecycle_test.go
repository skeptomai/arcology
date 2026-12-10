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

package lifecycle

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

func cluster(paused any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
	if paused != nil {
		u.Object["spec"].(map[string]any)["paused"] = paused
	}
	return u
}

// TestPauseMatrix covers annotation (absent, present with any value) against the owning Cluster
// (none, not paused, paused, field absent).
func TestPauseMatrix(t *testing.T) {
	for _, tc := range []struct {
		name       string
		annotation *string
		owner      *unstructured.Unstructured
		want       PauseReason
	}{
		{"no annotation, no cluster", nil, nil, NotPaused},
		{"no annotation, cluster active", nil, cluster(false), NotPaused},
		{"no annotation, cluster field absent", nil, cluster(nil), NotPaused},
		{"no annotation, cluster paused", nil, cluster(true), PausedByCluster},
		{"annotation empty value, no cluster", new(""), nil, PausedByAnnotated},
		{"annotation true, cluster active", new("true"), cluster(false), PausedByAnnotated},
		{"annotation and cluster paused", new("true"), cluster(true), PausedByAnnotated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := &metav1.ObjectMeta{}
			if tc.annotation != nil {
				obj.Annotations = map[string]string{PausedAnnotation: *tc.annotation}
			}
			if got := IsPaused(obj, tc.owner); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestFinalizerHelpersAreIdempotent(t *testing.T) {
	vcp := &arcologyv1alpha1.VirtualizedControlPlane{}
	if !EnsureFinalizer(vcp) || EnsureFinalizer(vcp) {
		t.Fatal("EnsureFinalizer must change the object once, then report no change")
	}
	if len(vcp.Finalizers) != 1 || !HasFinalizer(vcp) {
		t.Fatalf("expected exactly one finalizer, got %v", vcp.Finalizers)
	}
	if !RemoveFinalizer(vcp) || RemoveFinalizer(vcp) {
		t.Fatal("RemoveFinalizer must change the object once, then report no change")
	}
	if HasFinalizer(vcp) {
		t.Fatal("finalizer still present")
	}
}
