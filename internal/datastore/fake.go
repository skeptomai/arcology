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

package datastore

import (
	"context"
	"sync"
	"time"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

// Fake is an in-memory Provisioner for tests. Set Err to make every call fail, and read Calls to
// see what was called, in order.
type Fake struct {
	mu          sync.Mutex
	policy      string
	maintenance int
	Err         error
	PoolHealth  PoolHealth
	Caps        StoreCapabilities
	BackupID    string // id returned by Backup (default "fake")
	restored    []string
	bound       map[string]bool
	calls       []string
}

var (
	_ Provisioner = (*Fake)(nil)
	_ Maintainer  = (*Fake)(nil)
	_ Describer   = (*Fake)(nil)
)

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

// Bound reports whether a control plane (namespace/name) is currently bound.
func (f *Fake) Bound(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bound[key]
}

func (f *Fake) Type() string { return "Fake" }

func (f *Fake) Bind(_ context.Context, _ *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
	vcp *arcologyv1alpha1.VirtualizedControlPlane) (Binding, error) {
	f.record("Bind")
	if f.Err != nil {
		return Binding{}, f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bound == nil {
		f.bound = map[string]bool{}
	}
	f.bound[vcp.Namespace+"/"+vcp.Name] = true // idempotent: binding twice changes nothing
	return Binding{Endpoints: []string{"https://fake:2379"}, Prefix: "/" + vcp.Name, SecretName: vcp.Name + "-datastore"}, nil
}

func (f *Fake) Release(_ context.Context, _ *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
	vcp *arcologyv1alpha1.VirtualizedControlPlane, policy string) error {
	f.record("Release")
	f.mu.Lock()
	f.policy = policy
	f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.bound, vcp.Namespace+"/"+vcp.Name)
	return nil
}

func (f *Fake) Health(_ context.Context, _ *arcologyv1alpha1.VirtualizedControlPlaneDataStore) (PoolHealth, error) {
	f.record("Health")
	return f.PoolHealth, f.Err
}

func (f *Fake) Backup(_ context.Context, _ *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
	_ *arcologyv1alpha1.VirtualizedControlPlane) (BackupRef, error) {
	f.record("Backup")
	id := f.BackupID
	if id == "" {
		id = "fake"
	}
	return BackupRef{ID: id}, f.Err
}

func (f *Fake) Restore(_ context.Context, _ *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
	_ *arcologyv1alpha1.VirtualizedControlPlane, from BackupRef) error {
	f.record("Restore")
	f.mu.Lock()
	f.restored = append(f.restored, from.ID)
	f.mu.Unlock()
	return f.Err
}

func (f *Fake) Capabilities() StoreCapabilities { return f.Caps }

// Describe implements Describer.
func (f *Fake) Describe(_ *arcologyv1alpha1.VirtualizedControlPlaneDataStore, vcp *arcologyv1alpha1.VirtualizedControlPlane) Binding {
	return Binding{Endpoints: []string{"https://fake:2379"}, Prefix: "/" + vcp.Name, SecretName: vcp.Name + "-datastore"}
}

// Restored returns the backup ids passed to Restore, in order.
func (f *Fake) Restored() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.restored...)
}

// LastReleasePolicy is the policy passed to the most recent Release.
func (f *Fake) LastReleasePolicy() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.policy
}

// MaintenanceRuns is how many times Maintain was called.
func (f *Fake) MaintenanceRuns() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maintenance
}

// Maintain implements Maintainer.
func (f *Fake) Maintain(context.Context, *arcologyv1alpha1.VirtualizedControlPlaneDataStore) (MaintenanceReport, error) {
	f.mu.Lock()
	f.maintenance++
	f.mu.Unlock()
	return MaintenanceReport{DefragDurations: map[string]time.Duration{"fake": time.Millisecond}}, f.Err
}
