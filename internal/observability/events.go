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

// Package observability holds event reasons, metrics and the logging rules shared by every
// reconciler, so conditions, events, metrics and logs stay consistent.
package observability

import (
	"regexp"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
)

// Event reasons. K8s convention: specific CamelCase, one per distinct occurrence, never generic.
const (
	ReasonConditionsInitialized       = "ConditionsInitialized"
	ReasonFinalizerAdded              = "FinalizerAdded"
	ReasonFinalizerRemoved            = "FinalizerRemoved"
	ReasonReconcilePaused             = "ReconcilePaused"
	ReasonReconcileResumed            = "ReconcileResumed"
	ReasonPoolInitialized             = "PoolInitialized"
	ReasonControlPlaneAvailable       = "ControlPlaneAvailable"
	ReasonWorkloadFailed              = "WorkloadReconcileFailed"
	ReasonBackupTaken                 = "TenantBackupTaken"
	ReasonBackupFailed                = "TenantBackupFailed"
	ReasonRestoreStarted              = "TenantRestoreStarted"
	ReasonRestoreCompleted            = "TenantRestoreCompleted"
	ReasonRestoreFailed               = "TenantRestoreFailed"
	ReasonAddonsFailed                = "AddonInstallFailed"
	ReasonEndpointPublished           = "EndpointPublished"
	ReasonDataStoreBound              = "DataStoreBound"
	ReasonDataStoreReleased           = "DataStoreReleased"
	ReasonDataStoreReleaseSkipped     = "DataStoreReleaseSkipped"
	ReasonDataStoreBindFailed         = "DataStoreBindFailed"
	ReasonPoolMaintained              = "PoolMaintained"
	ReasonPoolMaintenanceFailed       = "PoolMaintenanceFailed"
	ReasonPoolHealthCheckFailed       = "PoolHealthCheckFailed"
	ReasonCertificatesIssued          = "CertificatesIssued"
	ReasonCertificateAuthorityInvalid = "CertificateAuthorityInvalid"
	ReasonCertificateIssueFailed      = "CertificateIssueFailed"
)

var camelCase = regexp.MustCompile(`^[A-Z][A-Za-z0-9]+$`)

// ValidReason reports whether a reason is CamelCase and not one of the vague ones.
func ValidReason(reason string) bool {
	switch reason {
	case "Error", "Failed", "Success", "Warning", "Info":
		return false
	}
	return camelCase.MatchString(reason)
}

// Recorder wraps an events.EventRecorder (the events.k8s.io API) and drops events whose reason is not valid, so a
// misnamed reason is visible in tests (see Dropped) instead of shipping.
type Recorder struct {
	Inner   events.EventRecorder
	Dropped []string
}

// Normal records a Normal event.
func (r *Recorder) Normal(obj runtime.Object, reason, message string) {
	r.emit(obj, corev1.EventTypeNormal, reason, message)
}

// Warning records a Warning event.
func (r *Recorder) Warning(obj runtime.Object, reason, message string) {
	r.emit(obj, corev1.EventTypeWarning, reason, message)
}

func (r *Recorder) emit(obj runtime.Object, typ, reason, message string) {
	if !ValidReason(reason) {
		r.Dropped = append(r.Dropped, reason)
		return
	}
	if r.Inner != nil {
		r.Inner.Eventf(obj, nil, typ, reason, "Reconcile", "%s", message)
	}
}
