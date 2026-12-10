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

package controller

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/conditions"
	"github.com/skeptomai/arcology/internal/datastore"
	"github.com/skeptomai/arcology/internal/observability"
)

// Defaults for the pool controller's timers and thresholds.
const (
	DefaultPoolHealthInterval      = 30 * time.Second
	DefaultPoolMaintenanceInterval = time.Hour
	// SizeWarnFraction is the share of the size limit at which a pool is marked Full, as an early
	// alert: the quota is pool-wide, and a pool that hits it refuses writes from every tenant.
	SizeWarnFraction = 0.8
)

// VirtualizedControlPlaneDataStoreReconciler reconciles a VirtualizedControlPlaneDataStore pool: it
// asks the driver for health, counts bound tenants, sets Ready and Full, exports size and tenant
// metrics, and runs central maintenance (compaction and defragmentation) on an interval.
type VirtualizedControlPlaneDataStoreReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// Recorder emits events; nil disables them (tests).
	Recorder *observability.Recorder
	// Clock is injectable so tests control time; nil means the real clock.
	Clock clock.PassiveClock
	// Drivers maps a pool type to its provisioner.
	Drivers map[arcologyv1alpha1.DataStoreType]datastore.Provisioner
	// APIReader reads without the cache for tenant counting; nil falls back to the cached client.
	APIReader client.Reader
	// HealthInterval and MaintenanceInterval default to the constants above when zero.
	HealthInterval      time.Duration
	MaintenanceInterval time.Duration
	// Options are the work-queue and concurrency settings (see internal/manager).
	Options controller.Options
}

// +kubebuilder:rbac:groups=arcology.skeptomai.com,resources=virtualizedcontrolplanedatastores,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=arcology.skeptomai.com,resources=virtualizedcontrolplanedatastores/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=arcology.skeptomai.com,resources=virtualizedcontrolplanedatastores/finalizers,verbs=update

func (r *VirtualizedControlPlaneDataStoreReconciler) event(obj runtime.Object, warn bool, reason, msg string) {
	if r.Recorder == nil {
		return
	}
	if warn {
		r.Recorder.Warning(obj, reason, msg)
		return
	}
	r.Recorder.Normal(obj, reason, msg)
}

// Reconcile reports the pool's health and capacity and keeps it maintained.
func (r *VirtualizedControlPlaneDataStoreReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	pool := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{}
	if err := r.Get(ctx, req.NamespacedName, pool); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !pool.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	now := metav1.Now().Time
	if r.Clock != nil {
		now = r.Clock.Now()
	}
	healthEvery, maintEvery := r.HealthInterval, r.MaintenanceInterval
	if healthEvery == 0 {
		healthEvery = DefaultPoolHealthInterval
	}
	if maintEvery == 0 {
		maintEvery = DefaultPoolMaintenanceInterval
	}

	before := pool.DeepCopy()
	conds := &pool.Status.Conditions
	gen := pool.Generation
	if conditions.Get(*conds, arcologyv1alpha1.DataStoreReadyCondition) == nil {
		conditions.Set(conds, arcologyv1alpha1.DataStoreReadyCondition, metav1.ConditionUnknown, conditions.ReasonPending, "Not yet evaluated", gen, now)
		r.event(pool, false, observability.ReasonPoolInitialized, "Initialized pool conditions")
	}
	pool.Status.ObservedGeneration = gen

	tenants, err := r.countTenants(ctx, pool.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	pool.Status.Tenants = tenants
	observability.PoolTenants.WithLabelValues(pool.Name).Set(float64(tenants))
	observability.PoolMaxTenants.WithLabelValues(pool.Name).Set(float64(pool.Spec.MaxTenants))
	if pool.Spec.SizeLimitBytes != nil {
		observability.PoolSizeLimitBytes.WithLabelValues(pool.Name).Set(float64(*pool.Spec.SizeLimitBytes))
	}

	requeue := healthEvery
	driver := r.Drivers[pool.Spec.Type]
	switch driver {
	case nil:
		conditions.Set(conds, arcologyv1alpha1.DataStoreReadyCondition, metav1.ConditionFalse, "NoDriver",
			"No driver is configured for pool type "+string(pool.Spec.Type), gen, now)
	default:
		health, herr := driver.Health(ctx, pool)
		if herr != nil {
			conditions.Set(conds, arcologyv1alpha1.DataStoreReadyCondition, metav1.ConditionFalse, "HealthCheckFailed", herr.Error(), gen, now)
			r.event(pool, true, observability.ReasonPoolHealthCheckFailed, herr.Error())
			log.Info("Failed health check of VirtualizedControlPlaneDataStore", "virtualizedControlPlaneDataStore", pool.Name, "error", herr.Error())
			break
		}
		r.applyHealth(pool, health, now)
		if m, ok := driver.(datastore.Maintainer); ok {
			requeue = min(requeue, r.maintain(ctx, pool, m, now, maintEvery))
		}
	}

	if !equalPoolStatus(before.Status, pool.Status) {
		if err := r.Status().Update(ctx, pool); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

// applyHealth turns a driver health report and the tenant count into Ready, Full and metrics.
func (r *VirtualizedControlPlaneDataStoreReconciler) applyHealth(pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
	h datastore.PoolHealth, now time.Time) {
	conds, gen := &pool.Status.Conditions, pool.Generation
	if h.Healthy {
		conditions.Set(conds, arcologyv1alpha1.DataStoreReadyCondition, metav1.ConditionTrue, "PoolHealthy", "All members healthy", gen, now)
	} else {
		conditions.Set(conds, arcologyv1alpha1.DataStoreReadyCondition, metav1.ConditionFalse, "PoolUnhealthy", h.Message, gen, now)
	}
	size := h.SizeBytes
	pool.Status.DatabaseSizeBytes = &size
	observability.PoolSizeBytes.WithLabelValues(pool.Name).Set(float64(size))

	switch {
	case pool.Status.Tenants >= pool.Spec.MaxTenants:
		conditions.SetActive(conds, arcologyv1alpha1.DataStoreFullCondition, true, "MaxTenantsReached",
			fmt.Sprintf("%d of %d tenants", pool.Status.Tenants, pool.Spec.MaxTenants), gen, now)
	case pool.Spec.SizeLimitBytes != nil && float64(size) >= SizeWarnFraction*float64(*pool.Spec.SizeLimitBytes):
		conditions.SetActive(conds, arcologyv1alpha1.DataStoreFullCondition, true, "SizeLimitNear",
			fmt.Sprintf("database is %d of %d bytes; the quota is pool-wide, so a full pool blocks every tenant", size, *pool.Spec.SizeLimitBytes), gen, now)
	case len(h.Alarms) > 0:
		conditions.SetActive(conds, arcologyv1alpha1.DataStoreFullCondition, true, "StorageAlarm", h.Message, gen, now)
	default:
		conditions.SetActive(conds, arcologyv1alpha1.DataStoreFullCondition, false, "", "", gen, now)
	}
}

// maintain runs compaction and defragmentation when due and returns when it is next due.
func (r *VirtualizedControlPlaneDataStoreReconciler) maintain(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
	m datastore.Maintainer, now time.Time, every time.Duration) time.Duration {
	if last := pool.Status.LastMaintenanceTime; last != nil && now.Sub(last.Time) < every {
		return max(every-now.Sub(last.Time), time.Second)
	}
	rep, err := m.Maintain(ctx, pool)
	if err != nil {
		r.event(pool, true, observability.ReasonPoolMaintenanceFailed, err.Error())
		return every / 10
	}
	observability.PoolMaintenanceSeconds.WithLabelValues(pool.Name, "compact").Observe(rep.CompactDuration.Seconds())
	for _, d := range rep.DefragDurations {
		observability.PoolMaintenanceSeconds.WithLabelValues(pool.Name, "defragment").Observe(d.Seconds())
	}
	t := metav1.NewTime(now)
	pool.Status.LastMaintenanceTime = &t
	r.event(pool, false, observability.ReasonPoolMaintained, "Compacted and defragmented the pool")
	return every
}

func (r *VirtualizedControlPlaneDataStoreReconciler) countTenants(ctx context.Context, pool string) (int32, error) {
	var reader client.Reader = r.Client
	if r.APIReader != nil {
		reader = r.APIReader
	}
	list := &arcologyv1alpha1.VirtualizedControlPlaneList{}
	if err := reader.List(ctx, list); err != nil {
		return 0, err
	}
	var n int32
	for i := range list.Items {
		if list.Items[i].Status.DataStoreBoundName == pool && list.Items[i].DeletionTimestamp.IsZero() {
			n++
		}
	}
	return n, nil
}

func equalPoolStatus(a, b arcologyv1alpha1.VirtualizedControlPlaneDataStoreStatus) bool {
	sizeEq := (a.DatabaseSizeBytes == nil) == (b.DatabaseSizeBytes == nil) &&
		(a.DatabaseSizeBytes == nil || *a.DatabaseSizeBytes == *b.DatabaseSizeBytes)
	return a.ObservedGeneration == b.ObservedGeneration && a.Tenants == b.Tenants && sizeEq &&
		a.LastMaintenanceTime.Equal(b.LastMaintenanceTime) && conditionsEqual(a.Conditions, b.Conditions)
}

// poolsOfControlPlane maps a control plane event to its pool, so tenant counts update promptly.
func poolsOfControlPlane(_ context.Context, obj client.Object) []reconcile.Request {
	v, ok := obj.(*arcologyv1alpha1.VirtualizedControlPlane)
	if !ok {
		return nil
	}
	names := map[string]bool{v.Spec.DataStoreRef.Name: true}
	if v.Status.DataStoreBoundName != "" {
		names[v.Status.DataStoreBoundName] = true
	}
	var reqs []reconcile.Request
	for n := range names {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKey{Name: n}})
	}
	return reqs
}

// SetupWithManager sets up the controller with the Manager.
func (r *VirtualizedControlPlaneDataStoreReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Recorder == nil {
		r.Recorder = &observability.Recorder{Inner: mgr.GetEventRecorder("virtualizedcontrolplanedatastore")}
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&arcologyv1alpha1.VirtualizedControlPlaneDataStore{}).
		Watches(&arcologyv1alpha1.VirtualizedControlPlane{}, handler.EnqueueRequestsFromMapFunc(poolsOfControlPlane)).
		WithOptions(r.Options).
		Named("virtualizedcontrolplanedatastore").
		Complete(r)
}
