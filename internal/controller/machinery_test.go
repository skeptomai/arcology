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
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/conditions"
	"github.com/skeptomai/arcology/internal/lifecycle"
	"github.com/skeptomai/arcology/internal/observability"
)

var _ = Describe("Shared controller machinery (M2)", Label("envtest"), func() {
	var (
		bg         = context.Background()
		fakeNow    = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
		clk        *clocktesting.FakePassiveClock
		fakeEvents *events.FakeRecorder
		recorder   *observability.Recorder
		r          *VirtualizedControlPlaneReconciler
	)

	newVCP := func(name string, annotations map[string]string) types.NamespacedName {
		vcp := &arcologyv1alpha1.VirtualizedControlPlane{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, Annotations: annotations},
			Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{
				Version:        testVersion,
				Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendPlain},
				DataStoreRef:   arcologyv1alpha1.DataStoreRef{Name: testPool},
				Network:        arcologyv1alpha1.NetworkSpec{PodCIDR: testPodCIDR, ServiceCIDR: testServiceCIDR},
			},
		}
		Expect(k8sClient.Create(bg, vcp)).To(Succeed())
		nn := types.NamespacedName{Name: name, Namespace: testNamespace}
		DeferCleanup(func() {
			obj := &arcologyv1alpha1.VirtualizedControlPlane{}
			if err := k8sClient.Get(bg, nn, obj); err == nil {
				obj.Finalizers = nil
				_ = k8sClient.Update(bg, obj)
				_ = k8sClient.Delete(bg, obj)
			}
		})
		return nn
	}
	reconcile := func(nn types.NamespacedName) {
		_, err := r.Reconcile(bg, ctrl.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())
	}
	get := func(nn types.NamespacedName) *arcologyv1alpha1.VirtualizedControlPlane {
		obj := &arcologyv1alpha1.VirtualizedControlPlane{}
		Expect(k8sClient.Get(bg, nn, obj)).To(Succeed())
		return obj
	}
	drain := func() []string {
		var out []string
		for {
			select {
			case e := <-fakeEvents.Events:
				f := strings.Fields(e)
				out = append(out, f[1]) // "<type> <reason> <message>"
			default:
				return out
			}
		}
	}

	BeforeEach(func() {
		clk = clocktesting.NewFakePassiveClock(fakeNow)
		fakeEvents = events.NewFakeRecorder(50)
		recorder = &observability.Recorder{Inner: fakeEvents}
		r = &VirtualizedControlPlaneReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder, Clock: clk}
	})
	AfterEach(func() { Expect(recorder.Dropped).To(BeEmpty(), "an event used an invalid reason") })

	It("sets every condition on the first reconcile, with the finalizer and expected events", func() {
		nn := newVCP("m2-first", nil)
		reconcile(nn)

		got := get(nn)
		Expect(lifecycle.HasFinalizer(got)).To(BeTrue())
		Expect(got.Status.ObservedGeneration).To(Equal(got.Generation))
		for _, ty := range append([]string{arcologyv1alpha1.ReadyCondition}, conditions.ReadyInputs...) {
			c := conditions.Get(got.Status.Conditions, ty)
			Expect(c).NotTo(BeNil(), ty)
			if ty == arcologyv1alpha1.CertificatesValidCondition {
				Expect(c.Status).To(Equal(metav1.ConditionTrue), "the PKI stage (M3) evaluates this one")
				continue
			}
			if ty == arcologyv1alpha1.DataStoreBoundCondition {
				Expect(c.Status).To(Equal(metav1.ConditionFalse), "the datastore stage (M4) evaluates this one: no such pool")
				Expect(c.Reason).To(Equal("PoolNotFound"))
				continue
			}
			if ty == arcologyv1alpha1.WorkloadAvailableCondition || ty == arcologyv1alpha1.AvailableCondition || ty == arcologyv1alpha1.AddonsInstalledCondition {
				Expect(c.Status).To(Equal(metav1.ConditionFalse), "the workload stage (M6) has no backend configured here")
				continue
			}
			if ty == arcologyv1alpha1.ReadyCondition {
				Expect(c.Status).To(Equal(metav1.ConditionFalse), "Ready is False while DataStoreBound is False")
				continue
			}
			Expect(c.Status).To(Equal(metav1.ConditionUnknown), ty)
			Expect(c.ObservedGeneration).To(Equal(got.Generation), ty)
			Expect(c.LastTransitionTime.Time).To(BeTemporally("~", fakeNow, time.Second), ty)
		}
		paused := conditions.Get(got.Status.Conditions, arcologyv1alpha1.PausedCondition)
		Expect(paused.Status).To(Equal(metav1.ConditionFalse))
		Expect(conditions.IsTrue(got.Status.Conditions, arcologyv1alpha1.ReconcilingCondition)).To(BeTrue(), "on its way to converged")
		Expect(conditions.Get(got.Status.Conditions, arcologyv1alpha1.StalledCondition)).To(BeNil())
		Expect(drain()).To(ContainElements(observability.ReasonFinalizerAdded, observability.ReasonConditionsInitialized,
			observability.ReasonCertificatesIssued))
	})

	It("is idempotent: a second reconcile changes nothing and emits nothing", func() {
		nn := newVCP("m2-idempotent", nil)
		reconcile(nn)
		drain()
		before := get(nn)
		clk.SetTime(fakeNow.Add(time.Hour))
		reconcile(nn)
		after := get(nn)
		Expect(after.ResourceVersion).To(Equal(before.ResourceVersion))
		Expect(after.Finalizers).To(HaveLen(1))
		Expect(drain()).To(BeEmpty())
	})

	It("pauses on the annotation, does no work while paused, and resumes when it is removed", func() {
		nn := newVCP("m2-paused", map[string]string{lifecycle.PausedAnnotation: trueStr})
		reconcile(nn)
		got := get(nn)
		Expect(lifecycle.HasFinalizer(got)).To(BeFalse(), "no changes while paused")
		Expect(conditions.Get(got.Status.Conditions, arcologyv1alpha1.ReadyCondition)).To(BeNil(), "no work while paused")
		paused := conditions.Get(got.Status.Conditions, arcologyv1alpha1.PausedCondition)
		Expect(paused.Status).To(Equal(metav1.ConditionTrue))
		Expect(paused.Reason).To(Equal(string(lifecycle.PausedByAnnotated)))
		Expect(drain()).To(ContainElements(observability.ReasonReconcilePaused))

		got.Annotations = nil
		Expect(k8sClient.Update(bg, got)).To(Succeed())
		reconcile(nn)
		got = get(nn)
		Expect(conditions.IsTrue(got.Status.Conditions, arcologyv1alpha1.PausedCondition)).To(BeFalse())
		Expect(lifecycle.HasFinalizer(got)).To(BeTrue())
		Expect(drain()).To(ContainElements(observability.ReasonReconcileResumed, observability.ReasonFinalizerAdded,
			observability.ReasonConditionsInitialized, observability.ReasonCertificatesIssued))
	})

	It("removes the finalizer on deletion so the object goes away", func() {
		nn := newVCP("m2-delete", nil)
		reconcile(nn)
		Expect(k8sClient.Delete(bg, get(nn))).To(Succeed())
		reconcile(nn)
		err := k8sClient.Get(bg, nn, &arcologyv1alpha1.VirtualizedControlPlane{})
		Expect(k8serrors.IsNotFound(err)).To(BeTrue())
		Expect(drain()).To(ContainElement(observability.ReasonFinalizerRemoved))
	})

	It("lets two field managers write different fields without conflict", func() {
		nn := newVCP("m2-fieldmgr", nil)
		vcp := get(nn)

		// Our manager writes only controlPlaneEndpoint.
		Expect(lifecycle.ApplyEndpoint(bg, k8sClient, vcp,
			arcologyv1alpha1.APIEndpoint{Host: "198.51.100.241", Port: 6443})).To(Succeed())

		// A GitOps manager applies replicas, without force, and does not conflict.
		gitops := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": arcologyv1alpha1.GroupVersion.String(), "kind": "VirtualizedControlPlane",
			"metadata": map[string]any{"name": nn.Name, "namespace": nn.Namespace},
			"spec":     map[string]any{"replicas": int64(1)},
		}}
		Expect(k8sClient.Apply(bg, client.ApplyConfigurationFromUnstructured(gitops), client.FieldOwner("flux-client-side"))).To(Succeed())

		got := get(nn)
		Expect(got.Spec.ControlPlaneEndpoint.Host).To(Equal("198.51.100.241"))
		Expect(got.Spec.Replicas).NotTo(BeNil())
		owners := map[string]bool{}
		for _, mf := range got.ManagedFields {
			owners[mf.Manager] = true
		}
		Expect(owners).To(HaveKey(lifecycle.EndpointFieldManager))
		Expect(owners).To(HaveKey("flux-client-side"))

		// The other manager cannot take the endpoint field without force: it is ours.
		steal := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": arcologyv1alpha1.GroupVersion.String(), "kind": "VirtualizedControlPlane",
			"metadata": map[string]any{"name": nn.Name, "namespace": nn.Namespace},
			"spec":     map[string]any{"controlPlaneEndpoint": map[string]any{"host": "other", "port": int64(1)}},
		}}
		err := k8sClient.Apply(bg, client.ApplyConfigurationFromUnstructured(steal), client.FieldOwner("flux-client-side"))
		Expect(k8serrors.IsConflict(err)).To(BeTrue(), "expected an apply conflict, got %v", err)
	})

	It("registers its metrics under the expected names on the controller-runtime registry", func() {
		observability.Register()
		observability.PoolTenants.WithLabelValues("m2-pool").Set(2)
		mfs, err := metrics.Registry.Gather()
		Expect(err).NotTo(HaveOccurred())
		names := map[string]bool{}
		for _, mf := range mfs {
			names[mf.GetName()] = true
		}
		Expect(names).To(HaveKey("arcology_datastore_pool_tenants"))
		anyCR := false
		for n := range names {
			anyCR = anyCR || strings.HasPrefix(n, "controller_runtime_") || strings.HasPrefix(n, "workqueue_") || strings.HasPrefix(n, "rest_client_")
		}
		Expect(anyCR).To(BeTrue(), "the controller-runtime registry carries its standard metrics next to ours")
	})

	It("initializes a datastore pool's Ready condition and leaves Full absent", func() {
		pool := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{ObjectMeta: metav1.ObjectMeta{Name: "m2-pool"}}
		pool.Spec = arcologyv1alpha1.VirtualizedControlPlaneDataStoreSpec{
			Type: arcologyv1alpha1.DataStoreTypeEtcd, MaxTenants: 5,
		}
		Expect(k8sClient.Create(bg, pool)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(bg, pool) })
		pr := &VirtualizedControlPlaneDataStoreReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder, Clock: clk}
		nn := types.NamespacedName{Name: pool.Name}
		_, err := pr.Reconcile(bg, ctrl.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())

		got := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{}
		Expect(k8sClient.Get(bg, nn, got)).To(Succeed())
		ready := conditions.Get(got.Status.Conditions, arcologyv1alpha1.DataStoreReadyCondition)
		Expect(ready).NotTo(BeNil())
		Expect(ready.Status).To(Equal(metav1.ConditionFalse), "no driver is configured for the type")
		Expect(ready.Reason).To(Equal("NoDriver"))
		Expect(conditions.Get(got.Status.Conditions, arcologyv1alpha1.DataStoreFullCondition)).To(BeNil())
		Expect(drain()).To(ContainElements(observability.ReasonPoolInitialized))
	})
})
