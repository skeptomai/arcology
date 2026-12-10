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

package v1alpha1

// Condition types for VirtualizedControlPlane.
//
// K8s convention: types are PascalCase names for an observed state. Every state condition has
// positive polarity (True means healthy), so "all True" always means "healthy". The only
// exceptions are Reconciling and Stalled, which have negative polarity ("abnormal-true": present
// only while true) because the kstatus library, and so Flux, Argo CD and kubectl, define them
// that way. The controller sets every condition on its first reconcile, as Unknown if need be.
const (
	// ReadyCondition: Available is true and the control plane has fully converged (all replicas
	// up to date, addons installed, certificates valid). kstatus.
	ReadyCondition = "Ready"

	// AvailableCondition: the published endpoint returns 200 from /readyz. CAPI contract: the
	// Cluster API core mirrors this to the Cluster's ControlPlaneAvailable condition.
	AvailableCondition = "Available"

	// PausedCondition: reconciliation is paused by the owning Cluster or by the
	// cluster.x-k8s.io/paused annotation. CAPI contract.
	PausedCondition = "Paused"

	// DataStoreBoundCondition: the control plane has a working, per-tenant datastore binding.
	DataStoreBoundCondition = "DataStoreBound"

	// CertificatesValidCondition: all certificates and kubeconfigs exist and none is near expiry.
	CertificatesValidCondition = "CertificatesValid"

	// WorkloadAvailableCondition: the backend reports the desired replicas running.
	WorkloadAvailableCondition = "WorkloadAvailable"

	// AddonsInstalledCondition: tenant-side addons are installed and healthy.
	AddonsInstalledCondition = "AddonsInstalled"

	// ReconcilingCondition: a change, including a version upgrade, is being applied.
	// Negative polarity (kstatus): present only while true.
	ReconcilingCondition = "Reconciling"

	// StalledCondition: the controller cannot make progress without outside help.
	// Negative polarity (kstatus): present only while true.
	StalledCondition = "Stalled"
)

// Condition types for VirtualizedControlPlaneDataStore. Same polarity rules as above.
const (
	// DataStoreReadyCondition: the pool is healthy and accepting new tenants.
	DataStoreReadyCondition = "Ready"

	// DataStoreFullCondition: the pool has reached maxTenants or its size limit.
	// Negative polarity: present only while true.
	DataStoreFullCondition = "Full"
)
