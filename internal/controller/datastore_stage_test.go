package controller

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/conditions"
	"github.com/skeptomai/arcology/internal/datastore"
	"github.com/skeptomai/arcology/internal/observability"
)

// L2 for milestone M4: the pool controller and the datastore stage, with the fake provisioner.
var _ = Describe("Datastore pools and binding (M4)", Label("envtest"), func() {
	var (
		bg   = context.Background()
		t0   = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
		clk  *clocktesting.FakePassiveClock
		fake *datastore.Fake
		rec  *observability.Recorder
		vr   *VirtualizedControlPlaneReconciler
		pr   *VirtualizedControlPlaneDataStoreReconciler
	)
	BeforeEach(func() {
		clk = clocktesting.NewFakePassiveClock(t0)
		fake = &datastore.Fake{PoolHealth: datastore.PoolHealth{Healthy: true}}
		rec = &observability.Recorder{Inner: events.NewFakeRecorder(500)}
		drivers := map[arcologyv1alpha1.DataStoreType]datastore.Provisioner{arcologyv1alpha1.DataStoreTypeEtcd: fake}
		vr = &VirtualizedControlPlaneReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: rec, Clock: clk,
			Drivers: drivers, APIReader: k8sClient}
		pr = &VirtualizedControlPlaneDataStoreReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: rec, Clock: clk,
			Drivers: drivers, APIReader: k8sClient}
	})
	AfterEach(func() { Expect(rec.Dropped).To(BeEmpty()) })

	newPool := func(name string, max int32, mut func(*arcologyv1alpha1.VirtualizedControlPlaneDataStore)) *arcologyv1alpha1.VirtualizedControlPlaneDataStore {
		pool := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: arcologyv1alpha1.VirtualizedControlPlaneDataStoreSpec{Type: arcologyv1alpha1.DataStoreTypeEtcd, MaxTenants: max}}
		if mut != nil {
			mut(pool)
		}
		Expect(k8sClient.Create(bg, pool)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(bg, pool) })
		return pool
	}
	newVCP := func(name, pool string, policy arcologyv1alpha1.DeletePolicy) types.NamespacedName {
		vcp := &arcologyv1alpha1.VirtualizedControlPlane{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{
				Version:        testVersion,
				Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendPlain},
				DataStoreRef:   arcologyv1alpha1.DataStoreRef{Name: pool, DeletePolicy: policy},
				Network:        arcologyv1alpha1.NetworkSpec{PodCIDR: testPodCIDR, ServiceCIDR: testServiceCIDR},
			},
		}
		Expect(k8sClient.Create(bg, vcp)).To(Succeed())
		nn := types.NamespacedName{Name: name, Namespace: testNamespace}
		DeferCleanup(func() {
			o := &arcologyv1alpha1.VirtualizedControlPlane{}
			if k8sClient.Get(bg, nn, o) == nil {
				o.Finalizers = nil
				_ = k8sClient.Update(bg, o)
				_ = k8sClient.Delete(bg, o)
			}
		})
		return nn
	}
	reconcileVCP := func(nn types.NamespacedName) {
		_, err := vr.Reconcile(bg, ctrl.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())
	}
	reconcilePool := func(name string) ctrl.Result {
		res, err := pr.Reconcile(bg, ctrl.Request{NamespacedName: types.NamespacedName{Name: name}})
		Expect(err).NotTo(HaveOccurred())
		return res
	}
	vcpOf := func(nn types.NamespacedName) *arcologyv1alpha1.VirtualizedControlPlane {
		o := &arcologyv1alpha1.VirtualizedControlPlane{}
		Expect(k8sClient.Get(bg, nn, o)).To(Succeed())
		return o
	}
	poolOf := func(name string) *arcologyv1alpha1.VirtualizedControlPlaneDataStore {
		o := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{}
		Expect(k8sClient.Get(bg, types.NamespacedName{Name: name}, o)).To(Succeed())
		return o
	}
	boundReason := func(nn types.NamespacedName) (metav1.ConditionStatus, string) {
		c := conditions.Get(vcpOf(nn).Status.Conditions, arcologyv1alpha1.DataStoreBoundCondition)
		Expect(c).NotTo(BeNil())
		return c.Status, c.Reason
	}
	deleteVCP := func(nn types.NamespacedName) {
		Expect(k8sClient.Delete(bg, vcpOf(nn))).To(Succeed())
		reconcileVCP(nn) // release and remove the finalizer
		Expect(k8serrors.IsNotFound(k8sClient.Get(bg, nn, &arcologyv1alpha1.VirtualizedControlPlane{}))).To(BeTrue())
	}

	It("makes a control plane wait for a missing, then a not-ready pool, and binds once it is ready", func() {
		nn := newVCP("m4-order", "m4-order-pool", "")
		reconcileVCP(nn)
		st, why := boundReason(nn)
		Expect(st).To(Equal(metav1.ConditionFalse))
		Expect(why).To(Equal("PoolNotFound"))
		Expect(fake.Calls()).NotTo(ContainElement("Bind"))

		pool := newPool("m4-order-pool", 5, nil)
		reconcileVCP(nn)
		_, why = boundReason(nn)
		Expect(why).To(Equal("PoolNotReady"), "a pool that has not reported health is not ready")
		Expect(fake.Calls()).NotTo(ContainElement("Bind"))

		reconcilePool(pool.Name) // the pool controller reports health
		Expect(conditions.IsTrue(poolOf(pool.Name).Status.Conditions, arcologyv1alpha1.DataStoreReadyCondition)).To(BeTrue())
		reconcileVCP(nn)
		st, why = boundReason(nn)
		Expect(st).To(Equal(metav1.ConditionTrue))
		Expect(why).To(Equal("Bound"))
		Expect(vcpOf(nn).Status.DataStoreBoundName).To(Equal(pool.Name))
		Expect(fake.Bound(testNamespace + "/m4-order")).To(BeTrue())
	})

	It("enforces maxTenants and keeps the tenant count right across create and delete", func() {
		pool := newPool("m4-cap", 2, nil)
		a, b, c := newVCP("m4-cap-a", pool.Name, ""), newVCP("m4-cap-b", pool.Name, ""), newVCP("m4-cap-c", pool.Name, "")
		reconcilePool(pool.Name)
		reconcileVCP(a)
		reconcileVCP(b)
		reconcilePool(pool.Name)
		Expect(poolOf(pool.Name).Status.Tenants).To(Equal(int32(2)))
		Expect(conditions.IsTrue(poolOf(pool.Name).Status.Conditions, arcologyv1alpha1.DataStoreFullCondition)).To(BeTrue())

		reconcileVCP(c)
		_, why := boundReason(c)
		Expect(why).To(Equal("PoolFull"), "the pool is Full, so the third control plane waits")
		Expect(vcpOf(c).Status.DataStoreBoundName).To(BeEmpty())

		deleteVCP(a)
		reconcilePool(pool.Name)
		Expect(poolOf(pool.Name).Status.Tenants).To(Equal(int32(1)))
		Expect(conditions.Get(poolOf(pool.Name).Status.Conditions, arcologyv1alpha1.DataStoreFullCondition)).To(BeNil(), "Full clears when a slot frees")
		Expect(fake.Bound(testNamespace+"/m4-cap-a")).To(BeFalse(), "release revoked the deleted control plane's binding")

		reconcileVCP(c)
		st, _ := boundReason(c)
		Expect(st).To(Equal(metav1.ConditionTrue), "the waiting control plane binds when a slot frees")
		reconcilePool(pool.Name)
		Expect(poolOf(pool.Name).Status.Tenants).To(Equal(int32(2)))
	})

	It("never lets two concurrent binds exceed maxTenants", func() {
		pool := newPool("m4-race", 1, nil)
		reconcilePool(pool.Name)
		nns := []types.NamespacedName{newVCP("m4-race-a", pool.Name, ""), newVCP("m4-race-b", pool.Name, ""), newVCP("m4-race-c", pool.Name, "")}
		for _, nn := range nns {
			reconcileVCP(nn) // finalizers and conditions first, so the race below is only about binding
		}
		var wg sync.WaitGroup
		for _, nn := range nns {
			wg.Add(1)
			go func() {
				defer GinkgoRecover()
				defer wg.Done()
				_, _ = vr.Reconcile(bg, ctrl.Request{NamespacedName: nn})
			}()
		}
		wg.Wait()
		bound := 0
		for _, nn := range nns {
			if vcpOf(nn).Status.DataStoreBoundName == pool.Name {
				bound++
			}
		}
		Expect(bound).To(Equal(1))
	})

	It("keeps an already bound control plane bound when the pool turns Full, and holds new ones back", func() {
		pool := newPool("m4-full", 5, nil)
		reconcilePool(pool.Name)
		a := newVCP("m4-full-a", pool.Name, "")
		reconcileVCP(a)
		Expect(vcpOf(a).Status.DataStoreBoundName).To(Equal(pool.Name))

		setPoolReady(pool, true, true)
		reconcileVCP(a)
		Expect(vcpOf(a).Status.DataStoreBoundName).To(Equal(pool.Name))
		st, _ := boundReason(a)
		Expect(st).To(Equal(metav1.ConditionTrue))
		b := newVCP("m4-full-b", pool.Name, "")
		reconcileVCP(b)
		_, why := boundReason(b)
		Expect(why).To(Equal("PoolFull"))
	})

	It("passes the delete policy to the provisioner on release", func() {
		pool := newPool("m4-policy", 5, nil)
		reconcilePool(pool.Name)
		for policy, want := range map[arcologyv1alpha1.DeletePolicy]string{"": "Retain", arcologyv1alpha1.DeletePolicyDelete: "Delete"} {
			nn := newVCP("m4-policy-"+strings.ToLower(want), pool.Name, policy)
			reconcileVCP(nn)
			deleteVCP(nn)
			Expect(fake.LastReleasePolicy()).To(Equal(want))
		}
	})

	It("reports a failed bind and recovers when the driver recovers", func() {
		pool := newPool("m4-fail", 5, nil)
		reconcilePool(pool.Name)
		nn := newVCP("m4-fail-a", pool.Name, "")
		fake.Err = errors.New("etcd unreachable")
		_, err := vr.Reconcile(bg, ctrl.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		_, why := boundReason(nn)
		Expect(why).To(Equal("BindFailed"))
		Expect(vcpOf(nn).Status.DataStoreBoundName).To(BeEmpty())

		fake.Err = nil
		reconcileVCP(nn)
		st, _ := boundReason(nn)
		Expect(st).To(Equal(metav1.ConditionTrue))
	})

	It("marks a pool unhealthy, reports health failures, and recovers", func() {
		pool := newPool("m4-health", 5, nil)
		reconcilePool(pool.Name)
		Expect(conditions.IsTrue(poolOf(pool.Name).Status.Conditions, arcologyv1alpha1.DataStoreReadyCondition)).To(BeTrue())

		fake.PoolHealth = datastore.PoolHealth{Healthy: false, Message: "unreachable members: https://a:2379"}
		reconcilePool(pool.Name)
		c := conditions.Get(poolOf(pool.Name).Status.Conditions, arcologyv1alpha1.DataStoreReadyCondition)
		Expect(c.Status).To(Equal(metav1.ConditionFalse))
		Expect(c.Reason).To(Equal("PoolUnhealthy"))

		fake.Err = errors.New("dial failed")
		reconcilePool(pool.Name)
		c = conditions.Get(poolOf(pool.Name).Status.Conditions, arcologyv1alpha1.DataStoreReadyCondition)
		Expect(c.Reason).To(Equal("HealthCheckFailed"))

		fake.Err = nil
		fake.PoolHealth = datastore.PoolHealth{Healthy: true}
		reconcilePool(pool.Name)
		Expect(conditions.IsTrue(poolOf(pool.Name).Status.Conditions, arcologyv1alpha1.DataStoreReadyCondition)).To(BeTrue())
	})

	It("raises Full early as the pool approaches its size limit, and exports size metrics", func() {
		limit := int64(100 << 20)
		pool := newPool("m4-size", 5, func(p *arcologyv1alpha1.VirtualizedControlPlaneDataStore) { p.Spec.SizeLimitBytes = &limit })
		fake.PoolHealth = datastore.PoolHealth{Healthy: true, SizeBytes: 50 << 20}
		reconcilePool(pool.Name)
		Expect(conditions.Get(poolOf(pool.Name).Status.Conditions, arcologyv1alpha1.DataStoreFullCondition)).To(BeNil())

		fake.PoolHealth = datastore.PoolHealth{Healthy: true, SizeBytes: 81 << 20}
		reconcilePool(pool.Name)
		full := conditions.Get(poolOf(pool.Name).Status.Conditions, arcologyv1alpha1.DataStoreFullCondition)
		Expect(full).NotTo(BeNil(), "81% of the quota is past the early-alert threshold")
		Expect(full.Reason).To(Equal("SizeLimitNear"))
		Expect(*poolOf(pool.Name).Status.DatabaseSizeBytes).To(Equal(int64(81 << 20)))
	})

	It("runs central maintenance on its interval, not on every reconcile", func() {
		pool := newPool("m4-maint", 5, nil)
		pr.MaintenanceInterval = time.Hour
		reconcilePool(pool.Name)
		Expect(fake.MaintenanceRuns()).To(Equal(1))
		reconcilePool(pool.Name)
		Expect(fake.MaintenanceRuns()).To(Equal(1), "not due yet")
		clk.SetTime(t0.Add(61 * time.Minute))
		reconcilePool(pool.Name)
		Expect(fake.MaintenanceRuns()).To(Equal(2))
		Expect(poolOf(pool.Name).Status.LastMaintenanceTime).NotTo(BeNil())
	})
})
