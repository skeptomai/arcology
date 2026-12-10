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
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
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
	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/conditions"
	"github.com/skeptomai/arcology/internal/datastore"
	"github.com/skeptomai/arcology/internal/endpoint"
	"github.com/skeptomai/arcology/internal/lifecycle"
	"github.com/skeptomai/arcology/internal/observability"
	"github.com/skeptomai/arcology/internal/pki"
	"github.com/skeptomai/arcology/internal/probe"
	"github.com/skeptomai/arcology/internal/render"
	"github.com/skeptomai/arcology/internal/tenant"
)

// VirtualizedControlPlaneReconciler reconciles a VirtualizedControlPlane object.
//
// In milestone M2 it does no real work: it applies the shared machinery (pause, finalizer,
// conditions, events) so that every later stage plugs into the same frame. Stages arrive in
// M3 onward.
type VirtualizedControlPlaneReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// Recorder emits events; nil disables them (tests).
	Recorder *observability.Recorder
	// Clock is injectable so tests control transition times; nil means the real clock.
	Clock clock.PassiveClock
	// Exporter receives newly created root material (CAs, service-account key); nil is a no-op until M13.
	Exporter pki.RootMaterialExporter
	// Drivers maps a pool type to its provisioner. A pool whose type has no driver cannot be bound.
	Drivers map[arcologyv1alpha1.DataStoreType]datastore.Provisioner
	// APIReader reads without the cache. Capacity counting uses it so a binding made a moment ago is
	// never missed; nil falls back to the cached client.
	APIReader client.Reader
	// Backends maps a backend name to its implementation. A control plane whose backend is missing waits.
	Backends map[arcologyv1alpha1.Backend]backend.Backend
	// Registry overrides the image registry of the control plane components (a pull-through mirror).
	Registry string
	// Tenant connects to the tenant API for the addons stage; nil means the real connector.
	Tenant tenant.Connector
	// Prober checks /readyz through the endpoint; nil means the real probe.
	Prober probe.Func
	// Endpoint holds the shared router settings for the SharedSNI mode.
	Endpoint endpoint.Config
	// Options are the work-queue and concurrency settings (see internal/manager).
	Options controller.Options

	// bindMu serializes the capacity check and bind, so two control planes cannot both take the
	// last slot of a pool. Only one controller instance runs at a time (leader election).
	bindMu sync.Mutex
}

// +kubebuilder:rbac:groups=arcology.skeptomai.com,resources=virtualizedcontrolplanedatastores,verbs=get;list;watch
// +kubebuilder:rbac:groups=arcology.skeptomai.com,resources=virtualizedcontrolplanes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=arcology.skeptomai.com,resources=virtualizedcontrolplanes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=arcology.skeptomai.com,resources=virtualizedcontrolplanes/finalizers,verbs=update
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kubevirt.io,resources=virtualmachines,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kubevirt.io,resources=virtualmachineinstances,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=policy,resources=poddisruptionbudgets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=traefik.io,resources=ingressroutetcps,verbs=get;list;watch;create;update;patch;delete

func (r *VirtualizedControlPlaneReconciler) now() metav1.Time {
	if r.Clock == nil {
		return metav1.Now()
	}
	return metav1.NewTime(r.Clock.Now())
}

// Reconcile applies the shared frame: owner Cluster, pause, finalizer, initial conditions.
func (r *VirtualizedControlPlaneReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	vcp := &arcologyv1alpha1.VirtualizedControlPlane{}
	if err := r.Get(ctx, req.NamespacedName, vcp); err != nil {
		if client.IgnoreNotFound(err) == nil {
			observability.ForgetControlPlane(req.Namespace, req.Name)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	now := r.now().Time

	// Deletion. The datastore binding is released here (honouring the delete policy); the rest of
	// the cleanup (backend, ordering, pause) arrives in M8.
	if !vcp.DeletionTimestamp.IsZero() {
		if err := r.cleanupWorkload(ctx, vcp); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.releaseDataStore(ctx, vcp); err != nil {
			return ctrl.Result{}, err
		}
		if lifecycle.RemoveFinalizer(vcp) {
			if err := r.Update(ctx, vcp); err != nil {
				return ctrl.Result{}, client.IgnoreNotFound(err)
			}
			r.event(vcp, observability.ReasonFinalizerRemoved, "Removed the finalizer")
			log.Info("Removed finalizer from VirtualizedControlPlane", "virtualizedControlPlane", req.NamespacedName)
		}
		observability.ForgetControlPlane(req.Namespace, req.Name)
		return ctrl.Result{}, nil
	}

	owner, err := lifecycle.OwnerCluster(ctx, r.Client, vcp)
	if err != nil {
		return ctrl.Result{}, err
	}
	paused := lifecycle.IsPaused(vcp, owner)

	orig := vcp.DeepCopy()
	var requeue time.Duration
	var pkiErr error
	var pstate pass
	wasPaused := conditions.IsTrue(vcp.Status.Conditions, arcologyv1alpha1.PausedCondition)
	if paused != lifecycle.NotPaused {
		conditions.Set(&vcp.Status.Conditions, arcologyv1alpha1.PausedCondition, metav1.ConditionTrue,
			string(paused), "Reconciliation is paused", vcp.Generation, now)
	} else {
		conditions.Set(&vcp.Status.Conditions, arcologyv1alpha1.PausedCondition, metav1.ConditionFalse,
			"NotPaused", "Reconciliation is active", vcp.Generation, now)
	}
	if paused == lifecycle.NotPaused && lifecycle.EnsureFinalizer(vcp) {
		// Persist the finalizer first; the status write below uses the refreshed object.
		fin := vcp.DeepCopy()
		if err := r.Update(ctx, fin); err != nil {
			return ctrl.Result{}, err
		}
		vcp.ResourceVersion = fin.ResourceVersion
		r.event(vcp, observability.ReasonFinalizerAdded, "Added the finalizer")
	}
	if paused == lifecycle.NotPaused {
		if conditions.InitUnknown(&vcp.Status.Conditions, vcp.Generation, now) {
			r.event(vcp, observability.ReasonConditionsInitialized, "Initialized status conditions")
		}
		// Stages with no data dependency on each other run in the same pass: the PKI does not
		// need the datastore, so it is not held back by a pool that is not ready yet. Render and
		// the workload (M5 and later) wait for the datastore.
		binding, dsRequeue, dsErr := r.reconcileDataStore(ctx, vcp, now)
		// The endpoint comes before the PKI so the serving certificate carries the address on its
		// first issue (the PKI also reissues when the endpoint appears later).
		epRequeue, epErr := r.reconcileEndpoint(ctx, vcp)
		requeue = minPositive(minPositive(dsRequeue, epRequeue), r.reconcilePKI(ctx, vcp, now, &pstate, &pkiErr))
		// Backup and restore need the binding; a restore stops the workload for this pass.
		bk := r.reconcileBackup(ctx, vcp, binding, now)
		pstate.stopWorkload = bk.stopWorkload
		if bk.stallReason != "" {
			pstate.stall(bk.stallReason, bk.stallMsg)
		}
		requeue = minPositive(requeue, bk.requeue)
		// Stages 6 and 7 need everything above: a binding, an address and valid certificates.
		wlRequeue, wlErr := r.reconcileWorkload(ctx, vcp, binding, now, &pstate)
		requeue = minPositive(requeue, wlRequeue)
		if bk.inFlight != "" {
			pstate.inFlight = bk.inFlight
		}
		if wlErr != nil {
			pkiErr = errors.Join(wlErr, pkiErr)
		}
		if epErr != nil {
			pkiErr = errors.Join(epErr, pkiErr)
		}
		if dsErr != nil {
			pkiErr = errors.Join(dsErr, pkiErr)
		}
		requeue = minPositive(requeue, r.reconcileAddons(ctx, vcp, lifecycle.ClusterName(vcp), now))
		r.settle(vcp, &pstate, now)
		vcp.Status.ObservedGeneration = vcp.Generation
	}

	switch {
	case paused != lifecycle.NotPaused && !wasPaused:
		r.event(vcp, observability.ReasonReconcilePaused, "Paused reconciliation: "+string(paused))
		log.Info("Paused reconciliation of VirtualizedControlPlane", "virtualizedControlPlane", req.NamespacedName, "reason", string(paused))
	case paused == lifecycle.NotPaused && wasPaused:
		r.event(vcp, observability.ReasonReconcileResumed, "Resumed reconciliation")
		log.Info("Resumed reconciliation of VirtualizedControlPlane", "virtualizedControlPlane", req.NamespacedName)
	}

	r.transitionEvents(vcp, orig.Status.Conditions)
	if !equalStatus(orig.Status, vcp.Status) {
		if err := r.Status().Update(ctx, vcp); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeue}, pkiErr
}

func equalStatus(a, b arcologyv1alpha1.VirtualizedControlPlaneStatus) bool {
	return i32PtrEq(a.AvailableReplicas, b.AvailableReplicas) && i32PtrEq(a.UpToDateReplicas, b.UpToDateReplicas) && slices.Equal(a.Versions, b.Versions) &&
		a.ObservedGeneration == b.ObservedGeneration && a.DataStoreBoundName == b.DataStoreBoundName && a.Selector == b.Selector && boolPtrEq(a.Initialization.ControlPlaneInitialized, b.Initialization.ControlPlaneInitialized) && i32PtrEq(a.Replicas, b.Replicas) && i32PtrEq(a.ReadyReplicas, b.ReadyReplicas) &&
		conditionsEqual(a.Conditions, b.Conditions) &&
		a.CertificatesExpire.Equal(b.CertificatesExpire) &&
		apiequality.Semantic.DeepEqual(a.Backup, b.Backup) && apiequality.Semantic.DeepEqual(a.Restore, b.Restore)
}

func conditionsEqual(a, b []metav1.Condition) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (r *VirtualizedControlPlaneReconciler) event(obj runtime.Object, reason, msg string) {
	if r.Recorder != nil {
		r.Recorder.Normal(obj, reason, msg)
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *VirtualizedControlPlaneReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Recorder == nil {
		r.Recorder = &observability.Recorder{Inner: mgr.GetEventRecorder("virtualizedcontrolplane")}
	}
	b := ctrl.NewControllerManagedBy(mgr).
		For(&arcologyv1alpha1.VirtualizedControlPlane{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.Service{}).
		Owns(&appsv1.Deployment{}).
		Watches(&arcologyv1alpha1.VirtualizedControlPlaneDataStore{}, handler.EnqueueRequestsFromMapFunc(r.controlPlanesOfPool)).
		WithOptions(r.Options).
		Named("virtualizedcontrolplane")
	// Backends with workloads of their own kinds (KubeVirt VirtualMachines) are watched when the kind exists in the cluster.
	for _, be := range r.Backends {
		w, ok := be.(backend.Watcher)
		if !ok {
			continue
		}
		for _, obj := range w.WatchedObjects() {
			gvk := obj.GetObjectKind().GroupVersionKind()
			if _, err := mgr.GetRESTMapper().RESTMapping(gvk.GroupKind(), gvk.Version); err != nil {
				ctrl.Log.Info("Not watching a backend workload kind: it is not installed", "kind", gvk.String())
				continue
			}
			b = b.Owns(obj)
		}
	}
	return b.Complete(r)
}

// pass collects what the stages of one reconcile pass report that cannot be recorded stage by stage:
// the reasons the control plane is stalled (needs an operator), so Stalled is set once, from all of them,
// and cleared when none remain.
type pass struct {
	stalls []stall
	// inFlight says why the workload has not converged (a rollout, a scale change), or is empty.
	inFlight string
	// upgrading is true while two versions run at once or the replicas are being replaced.
	upgrading bool
	// stopWorkload forces replicas to zero for this pass (a restore is replacing the tenant's data).
	stopWorkload bool
}

type stall struct{ reason, message string }

func (p *pass) stall(reason, msg string) { p.stalls = append(p.stalls, stall{reason, msg}) }

// reconcilePKI runs the PKI stage (stage 3 of the pipeline) and sets CertificatesValid, Stalled and
// status.certificatesExpire. It returns when to look again (before the earliest rotation). A
// transient error is returned through *errOut after the conditions are recorded, so the work
// queue backs off; a problem that needs an operator sets Stalled instead and is not retried hot.
func (r *VirtualizedControlPlaneReconciler) reconcilePKI(ctx context.Context,
	vcp *arcologyv1alpha1.VirtualizedControlPlane, now time.Time, p *pass, errOut *error) time.Duration {
	set := func(status metav1.ConditionStatus, reason, msg string) {
		conditions.Set(&vcp.Status.Conditions, arcologyv1alpha1.CertificatesValidCondition, status, reason, msg, vcp.Generation, now)
	}
	stall := p.stall
	if vcp.Spec.PKI.Mode == arcologyv1alpha1.PKIModeCertManager {
		set(metav1.ConditionFalse, "CertManagerModeNotImplemented", "spec.pki.mode CertManager is not implemented yet; use BuiltIn")
		stall("CertManagerModeNotImplemented", "spec.pki.mode CertManager is not implemented yet; use BuiltIn")
		return 0
	}
	stage := &pki.Stage{Client: r.Client, Scheme: r.Scheme, Exporter: r.Exporter}
	out, err := stage.Reconcile(ctx, vcp, lifecycle.ClusterName(vcp), now)
	switch {
	case errors.Is(err, pki.ErrCAExpired) || errors.Is(err, pki.ErrCAInvalid):
		set(metav1.ConditionFalse, "CertificateAuthorityInvalid", err.Error())
		stall("CertificateAuthorityInvalid", err.Error())
		if r.Recorder != nil {
			r.Recorder.Warning(vcp, observability.ReasonCertificateAuthorityInvalid, err.Error())
		}
		return 0
	case err != nil:
		set(metav1.ConditionFalse, "CertificateIssueFailed", err.Error())
		if r.Recorder != nil {
			r.Recorder.Warning(vcp, observability.ReasonCertificateIssueFailed, err.Error())
		}
		*errOut = err
		return 0
	}
	set(metav1.ConditionTrue, "CertificatesIssued", "All certificates and kubeconfigs exist and none is near expiry")
	expires := metav1.NewTime(out.Earliest)
	vcp.Status.CertificatesExpire = &expires
	observability.CertificateExpiry.WithLabelValues(vcp.Namespace, vcp.Name).Set(float64(out.Earliest.Unix()))
	if len(out.Reissued) > 0 {
		r.event(vcp, observability.ReasonCertificatesIssued, "Issued or replaced: "+strings.Join(out.Reissued, ", "))
	}
	if out.RotateAt.IsZero() {
		return 0
	}
	return max(out.RotateAt.Sub(now), time.Second)
}

func minPositive(a, b time.Duration) time.Duration {
	switch {
	case a <= 0:
		return max(b, 0)
	case b <= 0:
		return a
	}
	return min(a, b)
}

// controlPlanesOfPool maps a pool event to the control planes that reference or are bound to it, so
// a pool becoming ready (or full) wakes the control planes waiting on it.
func (r *VirtualizedControlPlaneReconciler) controlPlanesOfPool(ctx context.Context, obj client.Object) []reconcile.Request {
	list := &arcologyv1alpha1.VirtualizedControlPlaneList{}
	if err := r.List(ctx, list); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for i := range list.Items {
		v := &list.Items[i]
		if v.Spec.DataStoreRef.Name == obj.GetName() || v.Status.DataStoreBoundName == obj.GetName() {
			reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(v)})
		}
	}
	return reqs
}

func (r *VirtualizedControlPlaneReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// boundCount counts control planes bound to a pool, not counting self.
func (r *VirtualizedControlPlaneReconciler) boundCount(ctx context.Context, pool string, self client.ObjectKey) (int32, error) {
	list := &arcologyv1alpha1.VirtualizedControlPlaneList{}
	if err := r.reader().List(ctx, list); err != nil {
		return 0, err
	}
	var n int32
	for i := range list.Items {
		v := &list.Items[i]
		if v.Status.DataStoreBoundName == pool && client.ObjectKeyFromObject(v) != self && v.DeletionTimestamp.IsZero() {
			n++
		}
	}
	return n, nil
}

// reconcileDataStore is stage 2 of the pipeline: wait for the named pool to be Ready and not Full,
// enforce its capacity, bind through the provisioner, record status.dataStoreBoundName and set
// DataStoreBound. A control plane that is already bound stays bound when the pool turns Full.
// Waiting is not an error: the pool watch wakes the control plane when the pool changes.
func (r *VirtualizedControlPlaneReconciler) reconcileDataStore(ctx context.Context,
	vcp *arcologyv1alpha1.VirtualizedControlPlane, now time.Time) (datastore.Binding, time.Duration, error) {
	set := func(status metav1.ConditionStatus, reason, msg string) {
		conditions.Set(&vcp.Status.Conditions, arcologyv1alpha1.DataStoreBoundCondition, status, reason, msg, vcp.Generation, now)
	}
	const retry = 15 * time.Second
	poolName := vcp.Spec.DataStoreRef.Name
	pool := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{}
	if err := r.Get(ctx, client.ObjectKey{Name: poolName}, pool); err != nil {
		if client.IgnoreNotFound(err) == nil {
			set(metav1.ConditionFalse, "PoolNotFound", "Datastore pool "+poolName+" does not exist")
			return datastore.Binding{}, retry, nil
		}
		return datastore.Binding{}, 0, err
	}
	driver := r.Drivers[pool.Spec.Type]
	if driver == nil {
		set(metav1.ConditionFalse, "NoDriver", "No driver is configured for pool type "+string(pool.Spec.Type))
		return datastore.Binding{}, retry, nil
	}
	bound := vcp.Status.DataStoreBoundName == pool.Name
	if !bound {
		switch {
		case !conditions.IsTrue(pool.Status.Conditions, arcologyv1alpha1.DataStoreReadyCondition):
			set(metav1.ConditionFalse, "PoolNotReady", "Waiting for pool "+poolName+" to be Ready")
			return datastore.Binding{}, retry, nil
		case conditions.IsTrue(pool.Status.Conditions, arcologyv1alpha1.DataStoreFullCondition):
			set(metav1.ConditionFalse, "PoolFull", "Pool "+poolName+" is Full")
			return datastore.Binding{}, retry, nil
		}
	}

	r.bindMu.Lock()
	defer r.bindMu.Unlock()
	if !bound {
		n, err := r.boundCount(ctx, pool.Name, client.ObjectKeyFromObject(vcp))
		if err != nil {
			return datastore.Binding{}, 0, err
		}
		if n >= pool.Spec.MaxTenants {
			set(metav1.ConditionFalse, "PoolFull", fmt.Sprintf("Pool %s has reached maxTenants (%d)", poolName, pool.Spec.MaxTenants))
			return datastore.Binding{}, retry, nil
		}
	}
	binding, err := driver.Bind(ctx, pool, vcp)
	if err != nil {
		set(metav1.ConditionFalse, "BindFailed", err.Error())
		if r.Recorder != nil {
			r.Recorder.Warning(vcp, observability.ReasonDataStoreBindFailed, err.Error())
		}
		// Static stability: an already bound control plane keeps its binding for rendering and probing.
		// DataStoreBound still says what is wrong, but Available follows the real endpoint.
		if d, ok := driver.(datastore.Describer); ok && bound {
			return d.Describe(pool, vcp), 0, err
		}
		return datastore.Binding{}, 0, err
	}
	if !bound {
		// Persist the binding while the lock is held, so the next capacity count sees it.
		vcp.Status.DataStoreBoundName = pool.Name
		if err := r.Status().Update(ctx, vcp); err != nil {
			vcp.Status.DataStoreBoundName = ""
			return datastore.Binding{}, 0, err
		}
		r.event(vcp, observability.ReasonDataStoreBound, "Bound datastore pool "+pool.Name)
	}
	set(metav1.ConditionTrue, "Bound", "Bound to pool "+pool.Name+" with prefix "+binding.Prefix)
	if binding.RotateAt.IsZero() {
		return binding, 0, nil
	}
	return binding, max(binding.RotateAt.Sub(now), time.Second), nil
}

// releaseDataStore revokes the control plane's binding, honouring the delete policy. If the pool or
// its driver is gone the release cannot happen; that is reported as an event and deletion proceeds,
// because blocking forever would leave the object undeletable.
func (r *VirtualizedControlPlaneReconciler) releaseDataStore(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) error {
	name := vcp.Status.DataStoreBoundName
	if name == "" {
		return nil
	}
	pool := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{}
	if err := r.Get(ctx, client.ObjectKey{Name: name}, pool); err != nil {
		if client.IgnoreNotFound(err) == nil {
			r.event(vcp, observability.ReasonDataStoreReleaseSkipped, "Pool "+name+" no longer exists; credentials could not be revoked")
			return nil
		}
		return err
	}
	driver := r.Drivers[pool.Spec.Type]
	if driver == nil {
		r.event(vcp, observability.ReasonDataStoreReleaseSkipped, "No driver for pool type "+string(pool.Spec.Type))
		return nil
	}
	policy := string(vcp.Spec.DataStoreRef.DeletePolicy)
	if policy == "" {
		policy = string(arcologyv1alpha1.DeletePolicyRetain)
	}
	if err := driver.Release(ctx, pool, vcp, policy); err != nil {
		return fmt.Errorf("release datastore: %w", err)
	}
	r.event(vcp, observability.ReasonDataStoreReleased, "Released datastore pool "+name+" (policy "+policy+")")
	return nil
}

// reconcileEndpoint is stage 5: create the Service (and shared route), and once the address is known
// write spec.controlPlaneEndpoint with the controller's own field manager. The in-memory object is
// updated too, so the PKI stage in the same pass sees the address.
func (r *VirtualizedControlPlaneReconciler) reconcileEndpoint(ctx context.Context,
	vcp *arcologyv1alpha1.VirtualizedControlPlane) (time.Duration, error) {
	stage := &endpoint.Stage{Client: r.Client, Scheme: r.Scheme, Config: r.Endpoint}
	res, err := stage.Reconcile(ctx, vcp)
	if err != nil {
		return 0, err
	}
	if !res.Ready {
		logf.FromContext(ctx).Info("Waiting for endpoint of VirtualizedControlPlane", "virtualizedControlPlane", client.ObjectKeyFromObject(vcp), "reason", res.Reason)
		return 10 * time.Second, nil
	}
	want := arcologyv1alpha1.APIEndpoint{Host: res.Host, Port: res.PortNumber}
	if vcp.Spec.ControlPlaneEndpoint == want {
		return 0, nil
	}
	if err := lifecycle.ApplyEndpoint(ctx, r.Client, vcp, want); err != nil {
		return 0, err
	}
	// The apply bumped the resource version and generation; take them so later writes in this
	// pass do not conflict and conditions carry the new generation.
	fresh := &arcologyv1alpha1.VirtualizedControlPlane{}
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(vcp), fresh); err != nil {
		return 0, err
	}
	vcp.ResourceVersion, vcp.Generation = fresh.ResourceVersion, fresh.Generation
	vcp.Spec.ControlPlaneEndpoint = want
	r.event(vcp, observability.ReasonEndpointPublished, fmt.Sprintf("Published endpoint %s:%d (%s)", want.Host, want.Port, res.Reason))
	return 0, nil
}

// backendFor returns the implementation for the control plane's backend, or nil.
func (r *VirtualizedControlPlaneReconciler) backendFor(vcp *arcologyv1alpha1.VirtualizedControlPlane) backend.Backend {
	return r.Backends[vcp.Spec.Virtualization.Backend]
}

// cleanupWorkload asks the backend to delete what it created, on deletion.
func (r *VirtualizedControlPlaneReconciler) cleanupWorkload(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) error {
	b := r.backendFor(vcp)
	if b == nil {
		return nil // nothing was ever created for a backend we do not have
	}
	if err := b.Cleanup(ctx, vcp); err != nil {
		return fmt.Errorf("clean up workload: %w", err)
	}
	return nil
}

// reconcileWorkload is stages 6 and 7: render, hand the spec to the backend, report
// WorkloadAvailable from the backend's own view, then probe /readyz through the endpoint. Only the
// probe sets Available, and the first success sets controlPlaneInitialized (one way).
func (r *VirtualizedControlPlaneReconciler) reconcileWorkload(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	binding datastore.Binding, now time.Time, p *pass) (time.Duration, error) {
	const retry = 10 * time.Second
	set := func(t string, status metav1.ConditionStatus, reason, msg string) {
		conditions.Set(&vcp.Status.Conditions, t, status, reason, msg, vcp.Generation, now)
	}
	wait := func(reason, msg string) (time.Duration, error) {
		set(arcologyv1alpha1.WorkloadAvailableCondition, metav1.ConditionFalse, reason, msg)
		set(arcologyv1alpha1.AvailableCondition, metav1.ConditionFalse, reason, msg)
		return retry, nil
	}
	b := r.backendFor(vcp)
	if b == nil {
		return wait("NoBackend", "No implementation is configured for backend "+string(vcp.Spec.Virtualization.Backend))
	}
	switch {
	case binding.SecretName == "":
		return wait("WaitingForDataStore", "The datastore is not bound yet")
	case vcp.Spec.ControlPlaneEndpoint.Host == "":
		return wait("WaitingForEndpoint", "The endpoint is not published yet")
	case !conditions.IsTrue(vcp.Status.Conditions, arcologyv1alpha1.CertificatesValidCondition):
		return wait("WaitingForCertificates", "Certificates are not valid yet")
	}
	if errs := b.Validate(vcp); len(errs) > 0 {
		set(arcologyv1alpha1.WorkloadAvailableCondition, metav1.ConditionFalse, "InvalidSpec", errs.ToAggregate().Error())
		p.stall("InvalidSpec", errs.ToAggregate().Error())
		return 0, nil
	}
	cluster := lifecycle.ClusterName(vcp)
	desired, err := render.Render(vcp, render.Inputs{ClusterName: cluster, Binding: binding, Registry: r.Registry})
	if err != nil {
		set(arcologyv1alpha1.WorkloadAvailableCondition, metav1.ConditionFalse, "RenderFailed", err.Error())
		p.stall("RenderFailed", err.Error())
		return 0, nil
	}
	if p.stopWorkload {
		desired.Replicas = 0 // a restore is replacing the tenant's data: nothing may run against it
	}
	var wst backend.WorkloadStatus
	if reason, msg := upgradeRefused(vcp); reason != "" {
		// Version-skew rule: one minor at a time, never down. The workload keeps the version it has.
		p.stall(reason, msg)
	} else if wst, err = b.Reconcile(ctx, vcp, desired); err != nil {
		set(arcologyv1alpha1.WorkloadAvailableCondition, metav1.ConditionFalse, "WorkloadReconcileFailed", err.Error())
		if r.Recorder != nil {
			r.Recorder.Warning(vcp, observability.ReasonWorkloadFailed, err.Error())
		}
		return 0, err
	}
	health, err := b.Observe(ctx, vcp)
	if err != nil {
		return 0, err
	}
	replicas := desired.Replicas
	upToDate, available := wst.UpdatedReplicas, health.Replicas
	if wst == (backend.WorkloadStatus{}) {
		upToDate = int32(len(health.Versions)) // not applied this pass (refused): fall back to what runs
	}
	vcp.Status.Replicas, vcp.Status.ReadyReplicas = &replicas, &health.Replicas
	vcp.Status.AvailableReplicas, vcp.Status.UpToDateReplicas = &available, &upToDate
	vcp.Status.Versions = nil
	for _, v := range health.Versions {
		vcp.Status.Versions = append(vcp.Status.Versions, arcologyv1alpha1.StatusVersion{Version: v, Replicas: max(health.VersionReplicas[v], 1)})
	}
	if len(health.Versions) > 1 || (replicas > 0 && (upToDate < replicas || available < replicas)) {
		p.upgrading = len(health.Versions) > 1 || upToDate < replicas
		p.inFlight = fmt.Sprintf("%d of %d replicas ready, %d up to date, versions %s", available, replicas, upToDate, strings.Join(health.Versions, ", "))
	}
	if health.RolloutFailed {
		// onFailure: Pause. The old replicas keep serving (maxUnavailable 0), and an operator must fix the version or image.
		p.stall("UpgradeStalled", "the rollout stopped making progress: "+health.RolloutMessage)
	}
	vcp.Status.Selector = endpoint.SelectorLabel + "=" + vcp.Name
	if !health.Running {
		set(arcologyv1alpha1.WorkloadAvailableCondition, metav1.ConditionFalse, "WorkloadNotReady",
			fmt.Sprintf("%d of %d replicas ready", health.Replicas, desired.Replicas))
		set(arcologyv1alpha1.AvailableCondition, metav1.ConditionFalse, "WorkloadNotReady", "The workload is not running")
		return retry, nil
	}
	set(arcologyv1alpha1.WorkloadAvailableCondition, metav1.ConditionTrue, "WorkloadReady", fmt.Sprintf("%d of %d replicas ready", health.Replicas, desired.Replicas))
	return r.probeEndpoint(ctx, vcp, cluster, now)
}

// reconcileAddons is stage 8: once the API answers, install the addons and publish the join material
// inside the tenant. "Installed" means the objects exist and match; CoreDNS pods stay Pending until
// workers join (M10), which is normal for a control plane without nodes and so does not hold Ready back.
func (r *VirtualizedControlPlaneReconciler) reconcileAddons(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	cluster string, now time.Time) time.Duration {
	set := func(status metav1.ConditionStatus, reason, msg string) {
		conditions.Set(&vcp.Status.Conditions, arcologyv1alpha1.AddonsInstalledCondition, status, reason, msg, vcp.Generation, now)
	}
	if !conditions.IsTrue(vcp.Status.Conditions, arcologyv1alpha1.AvailableCondition) {
		set(metav1.ConditionFalse, "WaitingForControlPlane", "The tenant API is not available yet")
		return 10 * time.Second
	}
	connect := r.Tenant
	if connect == nil {
		connect = tenant.Dial
	}
	stage := &tenant.Stage{Mgmt: r.Client, Scheme: r.Scheme, Connect: connect, Registry: r.Registry, Now: func() time.Time { return now }}
	res, err := stage.Reconcile(ctx, vcp, cluster)
	if err != nil {
		set(metav1.ConditionFalse, "AddonInstallFailed", err.Error())
		if r.Recorder != nil {
			r.Recorder.Warning(vcp, observability.ReasonAddonsFailed, err.Error())
		}
		return 15 * time.Second
	}
	set(metav1.ConditionTrue, "AddonsInstalled", "Installed: "+strings.Join(res.Applied, ", ")+
		"; the join token expires "+res.TokenExpires.UTC().Format(time.RFC3339))
	return 5 * time.Minute
}

// probeEndpoint is stage 7: /readyz through the published endpoint with the admin certificate.
func (r *VirtualizedControlPlaneReconciler) probeEndpoint(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	cluster string, now time.Time) (time.Duration, error) {
	set := func(status metav1.ConditionStatus, reason, msg string) {
		conditions.Set(&vcp.Status.Conditions, arcologyv1alpha1.AvailableCondition, status, reason, msg, vcp.Generation, now)
	}
	read := func(suffix string) (*corev1.Secret, error) {
		s := &corev1.Secret{}
		err := r.Get(ctx, client.ObjectKey{Namespace: vcp.Namespace, Name: pki.SecretName(cluster, suffix)}, s)
		return s, err
	}
	ca, err := read(pki.SuffixCA)
	if err != nil {
		return 0, err
	}
	admin, err := read(pki.SuffixAdmin)
	if err != nil {
		return 0, err
	}
	prober := r.Prober
	if prober == nil {
		prober = probe.Readyz
	}
	ep := vcp.Spec.ControlPlaneEndpoint
	if perr := prober(ctx, ep.Host, ep.Port, ca.Data[pki.CertKey], admin.Data[pki.CertKey], admin.Data[pki.PrivateKey]); perr != nil {
		set(metav1.ConditionFalse, "ReadyzFailed", perr.Error())
		return 5 * time.Second, nil
	}
	wasAvailable := conditions.IsTrue(vcp.Status.Conditions, arcologyv1alpha1.AvailableCondition)
	set(metav1.ConditionTrue, "ReadyzOK", "/readyz answered 200 through the endpoint")
	if vcp.Status.Initialization.ControlPlaneInitialized == nil || !*vcp.Status.Initialization.ControlPlaneInitialized {
		t := true
		vcp.Status.Initialization.ControlPlaneInitialized = &t // one way: never reset
		observability.TimeToAvailable.WithLabelValues(vcp.Namespace, vcp.Name).Set(now.Sub(vcp.CreationTimestamp.Time).Seconds())
	}
	if !wasAvailable {
		r.event(vcp, observability.ReasonControlPlaneAvailable, "The control plane answered /readyz through its endpoint")
	}
	return 30 * time.Second, nil
}

func boolPtrEq(a, b *bool) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func i32PtrEq(a, b *int32) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// settle derives Stalled, Reconciling and Ready from the stage results (kstatus). Stalled is present
// only while some stage reported a problem that needs an operator. Reconciling is present while the
// control plane is on its way to converged (some input is not True) and nothing is stalled. Ready is
// True only when every input is True and neither is present.
func (r *VirtualizedControlPlaneReconciler) settle(vcp *arcologyv1alpha1.VirtualizedControlPlane, p *pass, now time.Time) {
	conds := &vcp.Status.Conditions
	gen := vcp.Generation
	if len(p.stalls) > 0 {
		msgs := make([]string, 0, len(p.stalls))
		for _, s := range p.stalls {
			msgs = append(msgs, s.reason+": "+s.message)
		}
		conditions.SetActive(conds, arcologyv1alpha1.StalledCondition, true, p.stalls[0].reason, strings.Join(msgs, "; "), gen, now)
		observability.Stalled.WithLabelValues(vcp.Namespace, vcp.Name).Set(1)
	} else {
		conditions.SetActive(conds, arcologyv1alpha1.StalledCondition, false, "", "", gen, now)
		observability.Stalled.WithLabelValues(vcp.Namespace, vcp.Name).Set(0)
	}
	var waiting []string
	for _, t := range conditions.ReadyInputs {
		if c := conditions.Get(*conds, t); c == nil || c.Status != metav1.ConditionTrue {
			reason := "Pending"
			if c != nil {
				reason = c.Reason
			}
			waiting = append(waiting, t+" ("+reason+")")
		}
	}
	reconciling := (len(waiting) > 0 || p.inFlight != "") && len(p.stalls) == 0
	reason, msg := conditions.ReasonChangeInFlight, "Waiting for: "+strings.Join(waiting, ", ")
	if len(waiting) == 0 {
		msg = p.inFlight
	}
	if p.upgrading {
		reason, msg = "Upgrading", "Rolling the control plane: "+p.inFlight
	}
	conditions.SetActive(conds, arcologyv1alpha1.ReconcilingCondition, reconciling, reason, msg, gen, now)
	conditions.SetReady(conds, gen, now)
}

// transitionEvents emits one event for every condition whose status changed in this pass, using the
// condition's own specific reason, a Warning when the new state is unhealthy.
func (r *VirtualizedControlPlaneReconciler) transitionEvents(vcp *arcologyv1alpha1.VirtualizedControlPlane, before []metav1.Condition) {
	if r.Recorder == nil {
		return
	}
	for _, c := range vcp.Status.Conditions {
		old := conditions.Get(before, c.Type)
		if (old != nil && old.Status == c.Status) || c.Reason == conditions.ReasonPending || c.Reason == "NotPaused" {
			continue
		}
		negative := c.Type == arcologyv1alpha1.StalledCondition || c.Type == arcologyv1alpha1.ReconcilingCondition || c.Type == arcologyv1alpha1.PausedCondition
		healthy := (c.Status == metav1.ConditionTrue) != negative
		msg := c.Type + ": " + c.Message
		if healthy {
			r.Recorder.Normal(vcp, c.Reason, msg)
		} else {
			r.Recorder.Warning(vcp, c.Reason, msg)
		}
	}
}

// upgradeRefused applies the version-skew rules to a version change: upgrade one minor at a time and never
// go back a minor. It compares the requested version with the oldest version running now (status.versions);
// patch changes in either direction are allowed. It returns a stall reason and message, or "".
func upgradeRefused(vcp *arcologyv1alpha1.VirtualizedControlPlane) (reason, msg string) {
	if len(vcp.Status.Versions) == 0 {
		return "", ""
	}
	cur, err1 := render.Minor(vcp.Status.Versions[0].Version)
	want, err2 := render.Minor(vcp.Spec.Version)
	if err1 != nil || err2 != nil {
		return "", ""
	}
	switch {
	case want < cur:
		return "DowngradeNotSupported", fmt.Sprintf("%s runs now; going back to %s (a lower minor version) is not supported", vcp.Status.Versions[0].Version, vcp.Spec.Version)
	case want > cur+1:
		return "UpgradeSkipsVersions", fmt.Sprintf("%s runs now; upgrade one minor version at a time, not straight to %s", vcp.Status.Versions[0].Version, vcp.Spec.Version)
	}
	return "", ""
}
