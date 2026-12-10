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

package backend

import (
	"context"
	"sync"

	"k8s.io/apimachinery/pkg/util/validation/field"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

// Fake is an in-memory Backend for tests. Set Err to make calls fail; read Calls for the order.
type Fake struct {
	mu    sync.Mutex
	Err   error
	Caps  Capabilities
	Ready int32
	calls []string
}

var _ Backend = (*Fake)(nil)

func (f *Fake) record(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

// Calls returns the recorded call names.
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *Fake) Name() string { return "Fake" }

func (f *Fake) Validate(*arcologyv1alpha1.VirtualizedControlPlane) field.ErrorList {
	f.record("Validate")
	return nil
}

func (f *Fake) Reconcile(_ context.Context, _ *arcologyv1alpha1.VirtualizedControlPlane, d ControlPlaneSpec) (WorkloadStatus, error) {
	f.record("Reconcile")
	return WorkloadStatus{ReadyReplicas: f.Ready, UpdatedReplicas: d.Replicas}, f.Err
}

func (f *Fake) Observe(context.Context, *arcologyv1alpha1.VirtualizedControlPlane) (WorkloadHealth, error) {
	f.record("Observe")
	return WorkloadHealth{Running: f.Ready > 0, Replicas: f.Ready}, f.Err
}

func (f *Fake) Roll(context.Context, *arcologyv1alpha1.VirtualizedControlPlane, RollPlan) (RollProgress, error) {
	f.record("Roll")
	return RollProgress{Done: true}, f.Err
}

func (f *Fake) Deliver(context.Context, *arcologyv1alpha1.VirtualizedControlPlane, []MaterialRef) (bool, error) {
	f.record("Deliver")
	return !f.Caps.LiveMaterialUpdate, f.Err
}

func (f *Fake) Cleanup(context.Context, *arcologyv1alpha1.VirtualizedControlPlane) error {
	f.record("Cleanup")
	return f.Err
}

func (f *Fake) Capabilities() Capabilities { return f.Caps }
