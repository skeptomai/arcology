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
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

const (
	labelPool      = "pool"
	labelNamespace = "namespace"
	labelName      = "name"
)

// Metrics of our own, on top of the standard controller-runtime set (which the manager already
// serves). Names follow the Prometheus convention: arcology_<thing>_<unit>.
var (
	// TimeToAvailable is how long a control plane took from creation to Available, in seconds.
	TimeToAvailable = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "arcology_control_plane_time_to_available_seconds",
		Help: "Seconds from creation to the Available condition turning True, per control plane.",
	}, []string{labelNamespace, labelName})

	// CertificateExpiry is the earliest certificate expiry, a Unix timestamp, per control plane.
	CertificateExpiry = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "arcology_control_plane_earliest_certificate_expiry_timestamp_seconds",
		Help: "Unix time of the earliest certificate expiry, per control plane.",
	}, []string{labelNamespace, labelName})

	// Stalled is 1 while the control plane's Stalled condition is True (it needs an operator), else 0. The alert on a stall that
	// lasts too long reads this.
	Stalled = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "arcology_control_plane_stalled",
		Help: "1 while the control plane is Stalled (needs an operator), 0 otherwise, per control plane.",
	}, []string{labelNamespace, labelName})

	// PoolTenants is the number of control planes bound to a pool.
	PoolTenants = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "arcology_datastore_pool_tenants",
		Help: "Control planes bound to a datastore pool.",
	}, []string{labelPool})

	// PoolMaxTenants is the pool's maxTenants, so an alert can compare it with PoolTenants.
	PoolMaxTenants = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "arcology_datastore_pool_max_tenants",
		Help: "The pool's maxTenants setting.",
	}, []string{labelPool})

	// PoolSizeBytes is the pool's datastore size, and PoolSizeLimitBytes its limit.
	PoolSizeBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "arcology_datastore_pool_size_bytes",
		Help: "Datastore size of a pool in bytes.",
	}, []string{labelPool})
	PoolSizeLimitBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "arcology_datastore_pool_size_limit_bytes",
		Help: "Datastore size limit (quota) of a pool in bytes.",
	}, []string{labelPool})

	// PoolMaintenanceSeconds is the duration of each central maintenance step (compact, defragment).
	PoolMaintenanceSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "arcology_datastore_pool_maintenance_duration_seconds",
		Help:    "Duration of a datastore pool maintenance step, by pool and operation.",
		Buckets: prometheus.ExponentialBuckets(0.01, 4, 8),
	}, []string{labelPool, "operation"})
)

// All is every collector above, for registration and tests.
func All() []prometheus.Collector {
	return []prometheus.Collector{TimeToAvailable, CertificateExpiry, Stalled, PoolTenants, PoolMaxTenants, PoolSizeBytes, PoolSizeLimitBytes, PoolMaintenanceSeconds}
}

// Register adds the collectors to the controller-runtime registry, which the manager serves.
func Register() {
	metrics.Registry.MustRegister(All()...)
}

// ForgetControlPlane drops a deleted control plane's series so they do not linger.
func ForgetControlPlane(namespace, name string) {
	TimeToAvailable.DeleteLabelValues(namespace, name)
	CertificateExpiry.DeleteLabelValues(namespace, name)
	Stalled.DeleteLabelValues(namespace, name)
}
