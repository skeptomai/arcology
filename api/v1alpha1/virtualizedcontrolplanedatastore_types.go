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

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// DataStoreType is the kind of datastore a pool provides.
// K8s convention: enum values are CamelCase strings with no dashes.
// +kubebuilder:validation:Enum=Etcd;KinePostgres
type DataStoreType string

const (
	// DataStoreTypeEtcd is a shared etcd pool. Tenants are separated by a client
	// certificate CN mapped to an etcd user and a role limited to a key prefix.
	DataStoreTypeEtcd DataStoreType = "Etcd"
	// DataStoreTypeKinePostgres is a Postgres server fronted by kine, one database per tenant.
	DataStoreTypeKinePostgres DataStoreType = "KinePostgres"
)

// VirtualizedControlPlaneDataStoreSpec defines the desired state of a datastore pool.
type VirtualizedControlPlaneDataStoreSpec struct {
	// type is the kind of datastore the pool provides.
	// +required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="type is immutable"
	Type DataStoreType `json:"type"`

	// endpoints are the addresses clients connect to.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=512
	Endpoints []string `json:"endpoints,omitempty"`

	// credentialsSecretRef names the Secret holding administrator credentials for the pool. A
	// namespace is required because this kind is cluster-scoped and the Secret is not.
	// K8s convention (references): {field}Ref naming.
	// +optional
	CredentialsSecretRef *corev1.SecretReference `json:"credentialsSecretRef,omitempty"`

	// maxTenants is how many control planes may bind to this pool. A value of 1 makes the
	// pool dedicated to a single control plane.
	// +required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	MaxTenants int32 `json:"maxTenants"`

	// sizeLimitBytes is the storage quota the pool is configured with (for etcd,
	// --quota-backend-bytes). The datastore cannot report its own quota, so it is declared here.
	// The controller compares the pool's size with it, raises Full early and exports both as
	// metrics; the quota is pool-wide, so one tenant filling its range blocks every tenant.
	// +optional
	// +kubebuilder:validation:Minimum=1048576
	SizeLimitBytes *int64 `json:"sizeLimitBytes,omitempty"`
}

// VirtualizedControlPlaneDataStoreStatus defines the observed state of a datastore pool.
type VirtualizedControlPlaneDataStoreStatus struct {
	// tenants is how many control planes are bound to the pool.
	// +optional
	// +kubebuilder:validation:Minimum=0
	Tenants int32 `json:"tenants,omitempty"`

	// databaseSizeBytes is the pool's current database size, where the type reports one.
	// +optional
	// +kubebuilder:validation:Minimum=0
	DatabaseSizeBytes *int64 `json:"databaseSizeBytes,omitempty"`

	// lastMaintenanceTime is when the pool was last compacted and defragmented by the controller.
	// +optional
	LastMaintenanceTime *metav1.Time `json:"lastMaintenanceTime,omitempty"`

	// observedGeneration is the spec generation the controller last acted on.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions report the state of the pool. See conditions.go for the types.
	// K8s convention: metav1.Condition with per-condition observedGeneration.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Tenants",type=integer,JSONPath=`.status.tenants`
// +kubebuilder:printcolumn:name="Max",type=integer,JSONPath=`.spec.maxTenants`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// VirtualizedControlPlaneDataStore is a pool of datastore capacity that control planes bind to.
// It is cluster-scoped and operator-owned. A dedicated datastore is a pool with maxTenants of 1.
type VirtualizedControlPlaneDataStore struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of VirtualizedControlPlaneDataStore
	// +required
	Spec VirtualizedControlPlaneDataStoreSpec `json:"spec"`

	// status defines the observed state of VirtualizedControlPlaneDataStore
	// +optional
	Status VirtualizedControlPlaneDataStoreStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// VirtualizedControlPlaneDataStoreList contains a list of VirtualizedControlPlaneDataStore
type VirtualizedControlPlaneDataStoreList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []VirtualizedControlPlaneDataStore `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &VirtualizedControlPlaneDataStore{}, &VirtualizedControlPlaneDataStoreList{})
		return nil
	})
}
