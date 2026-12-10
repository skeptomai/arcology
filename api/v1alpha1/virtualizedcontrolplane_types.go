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

// This file follows the Kubernetes API conventions and the Cluster API ControlPlane
// contract (v1beta2). Comments marked "CAPI contract" or "K8s convention" say which parts are
// inherited; the rest is ours. See docs/conventions.md.

// Backend names the runtime that hosts a control plane's workload.
// K8s convention: enum values are CamelCase strings.
// +kubebuilder:validation:Enum=Kata;KubeVirt;Plain
type Backend string

const (
	// BackendKata runs the control plane in a Kata microVM, selected by a RuntimeClass.
	BackendKata Backend = "Kata"
	// BackendKubeVirt runs the control plane in a KubeVirt virtual machine.
	BackendKubeVirt Backend = "KubeVirt"
	// BackendPlain runs the control plane as ordinary pods. It is a development and
	// continuous-integration baseline, not a deployment target.
	BackendPlain Backend = "Plain"
)

// DeletePolicy says what happens to a control plane's data when the control plane is deleted.
// +kubebuilder:validation:Enum=Retain;Delete
type DeletePolicy string

const (
	// DeletePolicyRetain keeps the tenant's data after the control plane is deleted. Default.
	DeletePolicyRetain DeletePolicy = "Retain"
	// DeletePolicyDelete removes the tenant's data with the control plane.
	DeletePolicyDelete DeletePolicy = "Delete"
)

// ServiceType is how the control plane endpoint is exposed.
// +kubebuilder:validation:Enum=LoadBalancer;ClusterIP;SharedSNI
type ServiceType string

const (
	// ServiceTypeLoadBalancer gives the control plane its own LoadBalancer address. Default.
	ServiceTypeLoadBalancer ServiceType = "LoadBalancer"
	// ServiceTypeClusterIP exposes the endpoint inside the management cluster only.
	ServiceTypeClusterIP ServiceType = "ClusterIP"
	// ServiceTypeSharedSNI shares one address between control planes: a TLS-passthrough route on a
	// shared SNI router, selected by the first of spec.network.dnsNames (decision D2).
	ServiceTypeSharedSNI ServiceType = "SharedSNI"
)

// NodeConnectivity is how the control plane reaches the kubelets and pods on workers.
// K8s convention: an enum instead of a boolean, because the options are expected to grow.
// +kubebuilder:validation:Enum=Direct;Konnectivity
type NodeConnectivity string

const (
	// NodeConnectivityDirect relies on a routable path to nodes. Default.
	NodeConnectivityDirect NodeConnectivity = "Direct"
	// NodeConnectivityKonnectivity runs a Konnectivity tunnel beside the API server.
	NodeConnectivityKonnectivity NodeConnectivity = "Konnectivity"
)

// PKIMode selects who issues the control plane's certificates.
// +kubebuilder:validation:Enum=BuiltIn;CertManager
type PKIMode string

const (
	// PKIModeBuiltIn has the controller own the certificate authorities. Default.
	PKIModeBuiltIn PKIMode = "BuiltIn"
	// PKIModeCertManager delegates issuance to cert-manager through spec.pki.issuerRef.
	PKIModeCertManager PKIMode = "CertManager"
)

// AddonMode turns a tenant-side addon on or off.
// +kubebuilder:validation:Enum=Enabled;Disabled
type AddonMode string

const (
	// AddonModeEnabled installs the addon. Default.
	AddonModeEnabled AddonMode = "Enabled"
	// AddonModeDisabled removes the addon (the operator provides its own).
	AddonModeDisabled AddonMode = "Disabled"
)

// UpgradeFailurePolicy is what the controller does when a rollout stops making progress.
// +kubebuilder:validation:Enum=Pause
type UpgradeFailurePolicy string

// APIEndpoint is a host and port that serves the control plane API.
// CAPI contract: both fields are optional in v1beta2.
type APIEndpoint struct {
	// host is the address or DNS name of the API server.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Host string `json:"host,omitempty"`

	// port is the TCP port of the API server.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port,omitempty"`
}

// PlainSpec holds settings that apply only to the Plain backend.
type PlainSpec struct {
	// nodeSelector restricts the control plane pods to nodes with these labels. Operators use it to keep
	// control planes off nodes that belong to something else.
	// +optional
	// +kubebuilder:validation:MaxProperties=16
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
}

// KataSpec holds settings that apply only to the Kata backend.
type KataSpec struct {
	// runtimeClassName is the RuntimeClass that selects the Kata runtime.
	// +optional
	// +kubebuilder:default=kata
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	RuntimeClassName string `json:"runtimeClassName,omitempty"`

	// nodeSelector restricts the control plane to nodes where Kata is installed.
	// +optional
	// +kubebuilder:validation:MaxProperties=16
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
}

// MaterialDelivery is how Secrets (certificates, kubeconfigs) reach a KubeVirt guest.
// +kubebuilder:validation:Enum=VirtioFS;CloudInit
type MaterialDelivery string

// KubeVirtSpec holds settings that apply only to the KubeVirt backend.
type KubeVirtSpec struct {
	// image is the guest image reference containing the control plane binaries. With no tag or digest it is a repository and
	// the Kubernetes version is its tag (one image per version, so an upgrade changes the image); with a tag or digest it is used as given.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Image string `json:"image"`

	// storageClassName is the storage class for the guest disk.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	StorageClassName *string `json:"storageClassName,omitempty"`

	// materialDelivery says how rotated Secrets reach the running guest. VirtioFS propagates
	// updates to a running guest; CloudInit delivers once at boot and never updates.
	// +optional
	// +kubebuilder:default=VirtioFS
	MaterialDelivery MaterialDelivery `json:"materialDelivery,omitempty"`

	// nodeSelector restricts the virtual machines to nodes with these labels (nodes where KubeVirt runs guests).
	// +optional
	// +kubebuilder:validation:MaxProperties=16
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// evictionStrategy says what a node drain does to a virtual machine. None (the default): the VM's pod is evicted like any pod
	// (the PodDisruptionBudget keeps another replica serving) and the VM starts again on another node, about one boot later. LiveMigrate
	// and LiveMigrateIfPossible ask KubeVirt to move the running VM first; that needs storage and a network the VM can be migrated
	// with (not a container disk with virtiofs shares, as used in the lab), otherwise the drain blocks until it times out.
	// +optional
	// +kubebuilder:default=None
	// +kubebuilder:validation:Enum=None;LiveMigrate;LiveMigrateIfPossible
	EvictionStrategy string `json:"evictionStrategy,omitempty"`
}

// VirtualizationSpec chooses the runtime that hosts the control plane.
// K8s convention (unions): the backend-specific blocks are optional, and a block may only be
// set when it matches the chosen backend. Per-backend required settings are checked by the
// backend itself.
// +kubebuilder:validation:XValidation:rule="!has(self.plain) || self.backend == 'Plain'",message="plain may only be set when backend is Plain"
// +kubebuilder:validation:XValidation:rule="!has(self.kata) || self.backend == 'Kata'",message="kata may only be set when backend is Kata"
// +kubebuilder:validation:XValidation:rule="!has(self.kubeVirt) || self.backend == 'KubeVirt'",message="kubeVirt may only be set when backend is KubeVirt"
// +kubebuilder:validation:XValidation:rule="self.backend != 'KubeVirt' || has(self.kubeVirt)",message="kubeVirt is required when backend is KubeVirt"
type VirtualizationSpec struct {
	// backend is the runtime that hosts the control plane. It cannot be changed after creation:
	// a Kata pod and a KubeVirt VM are different objects.
	// +required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="backend is immutable"
	Backend Backend `json:"backend"`

	// plain holds Plain-only settings.
	// +optional
	Plain *PlainSpec `json:"plain,omitempty"`

	// kata holds Kata-only settings.
	// +optional
	Kata *KataSpec `json:"kata,omitempty"`

	// kubeVirt holds KubeVirt-only settings.
	// +optional
	KubeVirt *KubeVirtSpec `json:"kubeVirt,omitempty"`
}

// BackupSpec configures datastore backups for one control plane.
type BackupSpec struct {
	// schedule is a cron expression.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Schedule string `json:"schedule"`

	// keep is how many backups to retain.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	Keep *int32 `json:"keep,omitempty"`
}

// DataStoreRef binds a control plane to a datastore pool.
// K8s convention (references): the field in the parent is named dataStoreRef.
type DataStoreRef struct {
	// name is the VirtualizedControlPlaneDataStore to bind to. It cannot be changed in this
	// version; moving a tenant between pools is a planned feature.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="name is immutable"
	Name string `json:"name"`

	// deletePolicy says whether the tenant's data is kept when the control plane is deleted.
	// +optional
	// +kubebuilder:default=Retain
	DeletePolicy DeletePolicy `json:"deletePolicy,omitempty"`

	// backup configures scheduled backups of this tenant's data.
	// +optional
	Backup *BackupSpec `json:"backup,omitempty"`
}

// NetworkSpec describes how the control plane is exposed and what networks it serves.
// +kubebuilder:validation:XValidation:rule="self.serviceType != 'SharedSNI' || (has(self.dnsNames) && size(self.dnsNames) > 0)",message="dnsNames must name the endpoint when serviceType is SharedSNI"
type NetworkSpec struct {
	// serviceType is how the API endpoint is exposed.
	// +optional
	// +kubebuilder:default=LoadBalancer
	ServiceType ServiceType `json:"serviceType,omitempty"`

	// address pins the endpoint address, if one is wanted.
	// +optional
	// +kubebuilder:validation:MaxLength=45
	// +kubebuilder:validation:XValidation:rule="isIP(self)",message="address must be a valid IP address"
	Address string `json:"address,omitempty"`

	// dnsNames become subject alternative names on the API server certificate.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=253
	DNSNames []string `json:"dnsNames,omitempty"`

	// podCIDR is the pod network of the tenant cluster.
	// +required
	// +kubebuilder:validation:MaxLength=49
	// +kubebuilder:validation:XValidation:rule="isCIDR(self)",message="podCIDR must be a valid CIDR"
	PodCIDR string `json:"podCIDR"`

	// serviceCIDR is the service network of the tenant cluster.
	// +required
	// +kubebuilder:validation:MaxLength=49
	// +kubebuilder:validation:XValidation:rule="isCIDR(self)",message="serviceCIDR must be a valid CIDR"
	ServiceCIDR string `json:"serviceCIDR"`

	// nodeConnectivity is how the control plane reaches workers. Direct is the default.
	// +optional
	// +kubebuilder:default=Direct
	NodeConnectivity NodeConnectivity `json:"nodeConnectivity,omitempty"`
}

// ObjectRef refers to an object by group, kind and name, for example a cert-manager issuer.
// K8s convention: a reference to a same-scope object, with no namespace.
type ObjectRef struct {
	// name of the referent.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// kind of the referent.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Kind string `json:"kind"`

	// group of the referent.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Group string `json:"group,omitempty"`
}

// PKISpec configures certificate issuance.
// K8s convention (units): durations are integer seconds with the unit in the field name.
type PKISpec struct {
	// mode selects who issues the certificates.
	// +optional
	// +kubebuilder:default=BuiltIn
	Mode PKIMode `json:"mode,omitempty"`

	// issuerRef names the cert-manager issuer when mode is CertManager.
	// +optional
	IssuerRef *ObjectRef `json:"issuerRef,omitempty"`

	// certificateValiditySeconds is how long issued certificates are valid.
	// +optional
	// +kubebuilder:validation:Minimum=3600
	// +kubebuilder:validation:Maximum=315360000
	CertificateValiditySeconds *int32 `json:"certificateValiditySeconds,omitempty"`

	// rotateBeforeSeconds is how long before expiry certificates are replaced.
	// +optional
	// +kubebuilder:validation:Minimum=60
	// +kubebuilder:validation:Maximum=315360000
	RotateBeforeSeconds *int32 `json:"rotateBeforeSeconds,omitempty"`
}

// IdentitySpec wires the control plane to a SPIFFE trust domain. Where the agent runs follows
// from the backend (a sidecar for Kata, a service in the guest for KubeVirt).
type IdentitySpec struct {
	// trustDomain is the SPIFFE trust domain the control plane belongs to.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	TrustDomain string `json:"trustDomain"`
}

// ComponentTuning adjusts one control plane component.
type ComponentTuning struct {
	// resources override the component's requests and limits.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// extraArgs are appended to the component's command line.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=512
	ExtraArgs []string `json:"extraArgs,omitempty"`
}

// ComponentsSpec tunes the control plane components.
type ComponentsSpec struct {
	// apiServer tunes kube-apiserver.
	// +optional
	APIServer ComponentTuning `json:"apiServer,omitzero"`

	// controllerManager tunes kube-controller-manager.
	// +optional
	ControllerManager ComponentTuning `json:"controllerManager,omitzero"`

	// scheduler tunes kube-scheduler.
	// +optional
	Scheduler ComponentTuning `json:"scheduler,omitzero"`
}

// AddonsSpec selects the tenant-side addons the controller installs.
type AddonsSpec struct {
	// coreDNS installs CoreDNS in the tenant cluster.
	// +optional
	// +kubebuilder:default=Enabled
	CoreDNS AddonMode `json:"coreDNS,omitempty"`
}

// UpgradeSpec controls how version changes roll out.
type UpgradeSpec struct {
	// maxUnavailable is how many replicas may be down during a rollout.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=8
	MaxUnavailable *int32 `json:"maxUnavailable,omitempty"`

	// onFailure is what happens when a rollout stops making progress. Pause is the only value
	// for now; Rollback is planned.
	// +optional
	// +kubebuilder:default=Pause
	OnFailure UpgradeFailurePolicy `json:"onFailure,omitempty"`
}

// VirtualizedControlPlaneSpec defines the desired state of VirtualizedControlPlane.
type VirtualizedControlPlaneSpec struct {
	// version is the Kubernetes version of the control plane, for example v1.35.5.
	// CAPI contract: spec.version, a required string of 1 to 256 characters.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Version string `json:"version"`

	// replicas is the number of API server replicas.
	// CAPI contract: spec.replicas, also the scale subresource's spec path.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=9
	Replicas *int32 `json:"replicas,omitempty"`

	// controlPlaneEndpoint is where the API is served.
	// CAPI contract: spec.controlPlaneEndpoint. Because this controller generates the endpoint,
	// the controller writes it. This is the one place the controller writes to spec, so GitOps
	// manifests must leave it out and the controller must use its own field manager.
	// +optional
	ControlPlaneEndpoint APIEndpoint `json:"controlPlaneEndpoint,omitzero"`

	// virtualization chooses the runtime that hosts the control plane.
	// +required
	Virtualization VirtualizationSpec `json:"virtualization"`

	// dataStoreRef binds the control plane to a datastore pool.
	// +required
	DataStoreRef DataStoreRef `json:"dataStoreRef"`

	// network describes how the control plane is exposed.
	// +required
	Network NetworkSpec `json:"network"`

	// pki configures certificate issuance.
	// The empty default makes the object exist so that its children's defaults apply.
	// +optional
	// +kubebuilder:default={}
	PKI PKISpec `json:"pki,omitzero"`

	// identity wires the control plane to a SPIFFE trust domain.
	// +optional
	Identity *IdentitySpec `json:"identity,omitempty"`

	// components tunes the control plane components.
	// +optional
	Components ComponentsSpec `json:"components,omitzero"`

	// addons selects the tenant-side addons.
	// The empty default makes the object exist so that its children's defaults apply.
	// +optional
	// +kubebuilder:default={}
	Addons AddonsSpec `json:"addons,omitzero"`

	// upgrade controls how version changes roll out.
	// The empty default makes the object exist so that its children's defaults apply.
	// +optional
	// +kubebuilder:default={}
	Upgrade UpgradeSpec `json:"upgrade,omitzero"`

	// There is deliberately no spec.paused. Pausing follows the Cluster API contract: the owning
	// Cluster's spec.paused, or the cluster.x-k8s.io/paused annotation on this object.
}

// ControlPlaneInitializationStatus reports whether the control plane has ever answered.
type ControlPlaneInitializationStatus struct {
	// controlPlaneInitialized is true once the API server has answered through its endpoint.
	// CAPI contract: mandatory.
	// +optional
	ControlPlaneInitialized *bool `json:"controlPlaneInitialized,omitempty"`
}

// VirtualizedControlPlaneStatus defines the observed state of VirtualizedControlPlane.
type VirtualizedControlPlaneStatus struct {
	// initialization reports first-time readiness.
	// CAPI contract: status.initialization.controlPlaneInitialized.
	// +optional
	Initialization ControlPlaneInitializationStatus `json:"initialization,omitzero"`

	// selector is a label selector for the workload, as a string, for the scale subresource.
	// CAPI contract: scale subresource selector path.
	// +optional
	// +kubebuilder:validation:MaxLength=4096
	Selector string `json:"selector,omitempty"`

	// replicas is the number of replicas that exist.
	// CAPI contract: status.replicas, the scale subresource's status path.
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// readyReplicas is the number of replicas that are ready.
	// CAPI contract: status.readyReplicas.
	// +optional
	ReadyReplicas *int32 `json:"readyReplicas,omitempty"`

	// availableReplicas is the number of replicas that are available.
	// CAPI contract: status.availableReplicas.
	// +optional
	AvailableReplicas *int32 `json:"availableReplicas,omitempty"`

	// upToDateReplicas is the number of replicas running the desired version.
	// CAPI contract: status.upToDateReplicas.
	// +optional
	UpToDateReplicas *int32 `json:"upToDateReplicas,omitempty"`

	// versions lists the versions currently running, oldest first.
	// CAPI contract: status.versions, a list of {version, replicas} (status.version is deprecated,
	// so it is not used). Confirmed against cluster.x-k8s.io/v1beta2 StatusVersion.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=8
	Versions []StatusVersion `json:"versions,omitempty"`

	// observedGeneration is the spec generation the controller last acted on.
	// K8s convention and kstatus.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions report the state of the control plane. See conditions.go for the types.
	// K8s convention: metav1.Condition with per-condition observedGeneration.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// dataStoreBoundName is the datastore pool actually bound, which can differ from the
	// requested one while a move is in progress.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	DataStoreBoundName string `json:"dataStoreBoundName,omitempty"`

	// certificatesExpire is the earliest expiry among the control plane's certificates.
	// +optional
	CertificatesExpire *metav1.Time `json:"certificatesExpire,omitempty"`

	// backup reports the last on-demand backup (annotation arcology.skeptomai.com/backup-now).
	// +optional
	Backup *BackupStatus `json:"backup,omitempty"`

	// restore reports the restore requested with the annotation arcology.skeptomai.com/restore-from.
	// +optional
	Restore *RestoreStatus `json:"restore,omitempty"`
}

// BackupStatus is the outcome of the last on-demand backup request.
type BackupStatus struct {
	// lastRequest is the value of the backup-now annotation that this status answers.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	LastRequest string `json:"lastRequest,omitempty"`
	// lastBackupID is the id of the last successful backup, the value to put in the restore-from annotation.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	LastBackupID string `json:"lastBackupID,omitempty"`
	// lastBackupTime is when that backup finished.
	// +optional
	LastBackupTime *metav1.Time `json:"lastBackupTime,omitempty"`
	// message says why the last attempt failed, if it did.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Message string `json:"message,omitempty"`
}

// RestorePhase is where a restore is.
// +kubebuilder:validation:Enum=Stopping;Restoring;Completed;Failed
type RestorePhase string

const (
	RestorePhaseStopping  RestorePhase = "Stopping"
	RestorePhaseRestoring RestorePhase = "Restoring"
	RestorePhaseCompleted RestorePhase = "Completed"
	RestorePhaseFailed    RestorePhase = "Failed"
)

// RestoreStatus is the progress of a restore of this control plane's data from a backup. The workload is stopped
// while the data is replaced and started again afterwards; a Failed restore leaves it stopped and the control plane Stalled.
type RestoreStatus struct {
	// id is the backup being restored (the restore-from annotation's value).
	// +kubebuilder:validation:MaxLength=253
	ID string `json:"id"`
	// phase is Stopping, Restoring, Completed or Failed.
	Phase RestorePhase `json:"phase"`
	// startedTime is when the restore began.
	// +optional
	StartedTime *metav1.Time `json:"startedTime,omitempty"`
	// message carries the error of a Failed restore.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Message string `json:"message,omitempty"`
}

// StatusVersion is a Kubernetes version and the number of replicas running it.
// CAPI contract: the element type of status.versions (Cluster API's StatusVersion).
type StatusVersion struct {
	// version is the Kubernetes version.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Version string `json:"version"`

	// replicas is the number of replicas at this version.
	// +optional
	// +kubebuilder:validation:Minimum=1
	Replicas int32 `json:"replicas,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:subresource:scale:specpath=.spec.replicas,statuspath=.status.replicas,selectorpath=.status.selector
// +kubebuilder:resource:shortName=vcp,categories=cluster-api
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Available",type=string,JSONPath=`.status.conditions[?(@.type=="Available")].status`
// +kubebuilder:printcolumn:name="Version",type=string,JSONPath=`.spec.version`
// +kubebuilder:printcolumn:name="Backend",type=string,JSONPath=`.spec.virtualization.backend`
// +kubebuilder:printcolumn:name="Endpoint",type=string,JSONPath=`.spec.controlPlaneEndpoint.host`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// VirtualizedControlPlane is a Kubernetes control plane that runs as a virtualized workload on a
// management cluster. It implements the Cluster API ControlPlane contract (v1beta2).
type VirtualizedControlPlane struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of VirtualizedControlPlane
	// +required
	Spec VirtualizedControlPlaneSpec `json:"spec"`

	// status defines the observed state of VirtualizedControlPlane
	// +optional
	Status VirtualizedControlPlaneStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// VirtualizedControlPlaneList contains a list of VirtualizedControlPlane
type VirtualizedControlPlaneList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []VirtualizedControlPlane `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &VirtualizedControlPlane{}, &VirtualizedControlPlaneList{})
		return nil
	})
}
