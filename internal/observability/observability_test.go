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

package observability

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/client-go/tools/events"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

func TestValidReason(t *testing.T) {
	for r, want := range map[string]bool{
		"ConditionsInitialized": true, "FinalizerAdded": true,
		"Error": false, "Failed": false, "Success": false, "": false, "lower": false, "Has Space": false, "snake_case": false,
	} {
		if got := ValidReason(r); got != want {
			t.Errorf("ValidReason(%q) = %v, want %v", r, got, want)
		}
	}
}

func TestEveryDefinedReasonIsValid(t *testing.T) {
	for _, r := range []string{ReasonConditionsInitialized, ReasonFinalizerAdded, ReasonFinalizerRemoved,
		ReasonReconcilePaused, ReasonReconcileResumed, ReasonPoolInitialized, ReasonCertificatesIssued,
		ReasonCertificateAuthorityInvalid, ReasonCertificateIssueFailed, ReasonDataStoreBound, ReasonDataStoreReleased,
		ReasonDataStoreReleaseSkipped, ReasonDataStoreBindFailed, ReasonPoolMaintained, ReasonPoolMaintenanceFailed,
		ReasonPoolHealthCheckFailed, ReasonEndpointPublished, ReasonControlPlaneAvailable, ReasonWorkloadFailed, ReasonAddonsFailed, ReasonBackupTaken, ReasonBackupFailed, ReasonRestoreStarted, ReasonRestoreCompleted, ReasonRestoreFailed} {
		if !ValidReason(r) {
			t.Errorf("defined reason %q is not valid", r)
		}
	}
}

func TestRecorderDropsInvalidReasons(t *testing.T) {
	fake := events.NewFakeRecorder(5)
	r := &Recorder{Inner: fake}
	obj := &arcologyv1alpha1.VirtualizedControlPlane{}
	r.Normal(obj, "Failed", "vague")
	r.Warning(obj, ReasonReconcilePaused, "specific")
	if len(r.Dropped) != 1 || r.Dropped[0] != "Failed" {
		t.Fatalf("dropped = %v", r.Dropped)
	}
	if len(fake.Events) != 1 {
		t.Fatalf("expected one event emitted, got %d", len(fake.Events))
	}
}

func TestMetricsHaveExpectedNames(t *testing.T) {
	want := map[string]bool{
		"arcology_control_plane_time_to_available_seconds":                     false,
		"arcology_control_plane_earliest_certificate_expiry_timestamp_seconds": false,
		"arcology_datastore_pool_tenants":                                      false,
		"arcology_control_plane_stalled":                                       false,
		"arcology_datastore_pool_max_tenants":                                  false,
		"arcology_datastore_pool_size_bytes":                                   false,
		"arcology_datastore_pool_maintenance_duration_seconds":                 false,
		"arcology_datastore_pool_size_limit_bytes":                             false,
	}
	reg := prometheus.NewPedanticRegistry()
	for _, c := range All() {
		if err := reg.Register(c); err != nil {
			t.Fatalf("register: %v", err)
		}
	}
	TimeToAvailable.WithLabelValues("ns", "a").Set(1)
	CertificateExpiry.WithLabelValues("ns", "a").Set(1)
	Stalled.WithLabelValues("ns", "a").Set(1)
	PoolTenants.WithLabelValues("p").Set(1)
	PoolMaxTenants.WithLabelValues("p").Set(1)
	PoolSizeBytes.WithLabelValues("p").Set(1)
	PoolSizeLimitBytes.WithLabelValues("p").Set(1)
	PoolMaintenanceSeconds.WithLabelValues("p", "compact").Observe(1)
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if _, ok := want[mf.GetName()]; !ok {
			t.Errorf("unexpected metric %s", mf.GetName())
		}
		want[mf.GetName()] = true
	}
	for n, seen := range want {
		if !seen {
			t.Errorf("metric %s missing", n)
		}
	}
	ForgetControlPlane("ns", "a")
	mfs, _ = reg.Gather()
	for _, mf := range mfs {
		if mf.GetName() == "arcology_control_plane_time_to_available_seconds" {
			t.Errorf("series not removed after ForgetControlPlane")
		}
	}
}
