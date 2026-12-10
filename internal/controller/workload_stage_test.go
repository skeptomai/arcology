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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/backend/plain"
	"github.com/skeptomai/arcology/internal/conditions"
	"github.com/skeptomai/arcology/internal/datastore"
	"github.com/skeptomai/arcology/internal/endpoint"
	"github.com/skeptomai/arcology/internal/observability"
)

// L2 for milestone M6: the Plain backend and stages 6 and 7, against a real API server.
var _ = Describe("Plain backend and workload stages (M6)", Label("envtest"), func() {
	var (
		bg     = context.Background()
		fake   *datastore.Fake
		probes []error // queue of probe results; empty means success
		r      *VirtualizedControlPlaneReconciler
		pb     *plain.Backend
	)
	BeforeEach(func() {
		makeReadyPool()
		fake = &datastore.Fake{}
		probes = nil
		pb = &plain.Backend{Client: k8sClient, Scheme: k8sClient.Scheme()}
		r = &VirtualizedControlPlaneReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(),
			Recorder: &observability.Recorder{Inner: events.NewFakeRecorder(200)}, Clock: clocktesting.NewFakePassiveClock(time.Now()),
			Drivers:  map[arcologyv1alpha1.DataStoreType]datastore.Provisioner{arcologyv1alpha1.DataStoreTypeEtcd: fake},
			Backends: map[arcologyv1alpha1.Backend]backend.Backend{arcologyv1alpha1.BackendPlain: pb},
			Prober: func(_ context.Context, _ string, _ int32, _, _, _ []byte) error {
				if len(probes) == 0 {
					return nil
				}
				e := probes[0]
				probes = probes[1:]
				return e
			}}
	})
	newVCP := func(name string, replicas int32) types.NamespacedName {
		v := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{Version: testVersion, Replicas: &replicas,
				Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendPlain},
				DataStoreRef:   arcologyv1alpha1.DataStoreRef{Name: testReadyPool},
				Network: arcologyv1alpha1.NetworkSpec{PodCIDR: testPodCIDR, ServiceCIDR: testServiceCIDR,
					ServiceType: arcologyv1alpha1.ServiceTypeClusterIP}}}
		Expect(k8sClient.Create(bg, v)).To(Succeed())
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
	reconcile := func(nn types.NamespacedName) {
		_, err := r.Reconcile(bg, ctrl.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())
	}
	vcpOf := func(nn types.NamespacedName) *arcologyv1alpha1.VirtualizedControlPlane {
		o := &arcologyv1alpha1.VirtualizedControlPlane{}
		Expect(k8sClient.Get(bg, nn, o)).To(Succeed())
		return o
	}
	depOf := func(nn types.NamespacedName) (*appsv1.Deployment, error) {
		d := &appsv1.Deployment{}
		return d, k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: nn.Name + "-controlplane"}, d)
	}
	makeReady := func(nn types.NamespacedName, n int32) {
		d, err := depOf(nn)
		Expect(err).NotTo(HaveOccurred())
		d.Status.Replicas, d.Status.ReadyReplicas, d.Status.UpdatedReplicas, d.Status.AvailableReplicas = n, n, n, n
		Expect(k8sClient.Status().Update(bg, d)).To(Succeed())
	}
	cond := func(nn types.NamespacedName, t string) *metav1.Condition {
		return conditions.Get(vcpOf(nn).Status.Conditions, t)
	}

	It("creates the workload: one Deployment holding all three components, mounted Secrets, a budget, owner references", func() {
		nn := newVCP("m6-shape", 2)
		reconcile(nn)
		v := vcpOf(nn)
		d, err := depOf(nn)
		Expect(err).NotTo(HaveOccurred())
		Expect(metav1.IsControlledBy(d, v)).To(BeTrue())
		Expect(*d.Spec.Replicas).To(Equal(int32(2)))
		names := make([]string, 0, len(d.Spec.Template.Spec.Containers))
		for _, c := range d.Spec.Template.Spec.Containers {
			names = append(names, c.Name)
			Expect(c.Resources.Requests).NotTo(BeEmpty(), c.Name)
		}
		Expect(names).To(Equal([]string{apiserverName, "kube-controller-manager", "kube-scheduler"}))
		Expect(d.Spec.Template.Labels).To(HaveKeyWithValue(endpoint.SelectorLabel, nn.Name))
		Expect(*d.Spec.Template.Spec.AutomountServiceAccountToken).To(BeFalse())
		Expect(d.Spec.Template.Spec.TopologySpreadConstraints).To(HaveLen(1))

		// The apiserver's view of the CA Secret is limited to tls.crt.
		var caLimited *corev1.Volume
		for i, vol := range d.Spec.Template.Spec.Volumes {
			if vol.Name == "m-ca-limited" {
				caLimited = &d.Spec.Template.Spec.Volumes[i]
			}
		}
		Expect(caLimited).NotTo(BeNil())
		Expect(caLimited.Secret.Items).To(HaveLen(1))
		Expect(caLimited.Secret.Items[0].Key).To(Equal("tls.crt"))

		pdb := &policyv1.PodDisruptionBudget{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: nn.Name + "-controlplane"}, pdb)).To(Succeed())
		Expect(metav1.IsControlledBy(pdb, v)).To(BeTrue())
		Expect(v.Status.Selector).To(Equal(endpoint.SelectorLabel + "=" + nn.Name))
	})

	It("recreates a deleted workload and rewrites nothing when nothing changed", func() {
		nn := newVCP("m6-recreate", 1)
		reconcile(nn)
		d1, _ := depOf(nn)
		reconcile(nn)
		d2, _ := depOf(nn)
		Expect(d2.ResourceVersion).To(Equal(d1.ResourceVersion), "an idempotent reconcile rewrites nothing")
		Expect(k8sClient.Delete(bg, d2)).To(Succeed())
		reconcile(nn)
		_, err := depOf(nn)
		Expect(err).NotTo(HaveOccurred())
	})

	It("reports WorkloadAvailable from the backend and Available only from the probe", func() {
		nn := newVCP("m6-avail", 1)
		reconcile(nn)
		Expect(cond(nn, arcologyv1alpha1.WorkloadAvailableCondition).Status).To(Equal(metav1.ConditionFalse))
		Expect(cond(nn, arcologyv1alpha1.AvailableCondition).Status).To(Equal(metav1.ConditionFalse))
		Expect(vcpOf(nn).Status.Initialization.ControlPlaneInitialized).To(BeNil())

		makeReady(nn, 1)
		probes = []error{errors.New("connection refused")}
		reconcile(nn)
		Expect(cond(nn, arcologyv1alpha1.WorkloadAvailableCondition).Status).To(Equal(metav1.ConditionTrue))
		av := cond(nn, arcologyv1alpha1.AvailableCondition)
		Expect(av.Status).To(Equal(metav1.ConditionFalse), "running is not available: the probe decides")
		Expect(av.Reason).To(Equal("ReadyzFailed"))
		Expect(vcpOf(nn).Status.Initialization.ControlPlaneInitialized).To(BeNil())

		reconcile(nn) // the probe now succeeds
		Expect(cond(nn, arcologyv1alpha1.AvailableCondition).Status).To(Equal(metav1.ConditionTrue))
		init := vcpOf(nn).Status.Initialization.ControlPlaneInitialized
		Expect(init).NotTo(BeNil())
		Expect(*init).To(BeTrue())

		probes = []error{errors.New("timeout")}
		reconcile(nn)
		Expect(cond(nn, arcologyv1alpha1.AvailableCondition).Status).To(Equal(metav1.ConditionFalse))
		Expect(*vcpOf(nn).Status.Initialization.ControlPlaneInitialized).To(BeTrue(), "controlPlaneInitialized never goes back")
	})

	It("places the pods by the operator's node selector", func() {
		nn := newVCP("m10-place", 1)
		v := vcpOf(nn)
		v.Spec.Virtualization.Plain = &arcologyv1alpha1.PlainSpec{NodeSelector: map[string]string{"node-class": "performance"}}
		Expect(k8sClient.Update(bg, v)).To(Succeed())
		reconcile(nn)
		d, err := depOf(nn)
		Expect(err).NotTo(HaveOccurred())
		Expect(d.Spec.Template.Spec.NodeSelector).To(Equal(map[string]string{"node-class": "performance"}))
	})

	It("rolls: a version change updates the Deployment, and Roll reports when it has finished", func() {
		nn := newVCP("m6-roll", 1)
		reconcile(nn)
		makeReady(nn, 1)
		d, _ := depOf(nn)
		Expect(d.Spec.Template.Spec.Containers[0].Image).To(HaveSuffix(":" + testVersion))
		d.Status.UpdatedReplicas, d.Status.Replicas, d.Status.ReadyReplicas = 0, 2, 1 // mid-roll
		Expect(k8sClient.Status().Update(bg, d)).To(Succeed())
		p, err := pb.Roll(bg, vcpOf(nn), backend.RollPlan{TargetVersion: verNext})
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Done).To(BeFalse())
		makeReady(nn, 1)
		p, err = pb.Roll(bg, vcpOf(nn), backend.RollPlan{})
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Done).To(BeTrue())
	})

	It("delivers material without a restart and exposes its capabilities", func() {
		restart, err := pb.Deliver(bg, nil, []backend.MaterialRef{{Name: "ca"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(restart).To(BeFalse())
		Expect(pb.Capabilities().LiveMaterialUpdate).To(BeTrue())
		Expect(pb.Capabilities().InPlaceUpgrade).To(BeFalse())
	})

	It("cleans up on deletion: workload gone, datastore binding released, finalizer removed", func() {
		nn := newVCP("m6-delete", 1)
		reconcile(nn)
		Expect(fake.Bound(testNamespace + "/m6-delete")).To(BeTrue())
		Expect(k8sClient.Delete(bg, vcpOf(nn))).To(Succeed())
		reconcile(nn)
		Expect(k8serrors.IsNotFound(k8sClient.Get(bg, nn, &arcologyv1alpha1.VirtualizedControlPlane{}))).To(BeTrue())
		_, err := depOf(nn)
		Expect(k8serrors.IsNotFound(err)).To(BeTrue(), "the backend removed the Deployment")
		Expect(fake.Bound(testNamespace + "/m6-delete")).To(BeFalse())
	})

	It("waits, with a reason, for a backend that is not configured", func() {
		r.Backends = nil
		nn := newVCP("m6-nobackend", 1)
		reconcile(nn)
		c := cond(nn, arcologyv1alpha1.WorkloadAvailableCondition)
		Expect(c.Reason).To(Equal("NoBackend"))
	})
})
