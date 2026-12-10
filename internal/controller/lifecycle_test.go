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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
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
	"github.com/skeptomai/arcology/internal/lifecycle"
	"github.com/skeptomai/arcology/internal/observability"
	"github.com/skeptomai/arcology/internal/pki"
)

// L2 for milestone M8: lifecycle operations against a real API server.
var _ = Describe("Lifecycle (M8)", Label("envtest"), func() {
	var (
		bg   = context.Background()
		fake *datastore.Fake
		fe   *events.FakeRecorder
		r    *VirtualizedControlPlaneReconciler
		clk  *clocktesting.FakePassiveClock
	)
	BeforeEach(func() {
		makeReadyPool()
		fake = &datastore.Fake{}
		fe = events.NewFakeRecorder(500)
		clk = clocktesting.NewFakePassiveClock(time.Now())
		r = &VirtualizedControlPlaneReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: &observability.Recorder{Inner: fe}, Clock: clk,
			Drivers:  map[arcologyv1alpha1.DataStoreType]datastore.Provisioner{arcologyv1alpha1.DataStoreTypeEtcd: fake},
			Backends: map[arcologyv1alpha1.Backend]backend.Backend{arcologyv1alpha1.BackendPlain: &plain.Backend{Client: k8sClient, Scheme: k8sClient.Scheme()}},
			Tenant: func(context.Context, string, int32, []byte, []byte, []byte) (client.Client, error) {
				return k8sClient, nil
			},
			Prober: func(context.Context, string, int32, []byte, []byte, []byte) error { return nil }}
	})
	newVCP := func(name, version string, replicas int32) types.NamespacedName {
		v := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{Version: version, Replicas: &replicas,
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
	depOf := func(nn types.NamespacedName) *appsv1.Deployment {
		d := &appsv1.Deployment{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: nn.Name + "-controlplane"}, d)).To(Succeed())
		return d
	}
	setDeploymentStatus := func(nn types.NamespacedName, ready, updated, total int32, conds ...appsv1.DeploymentCondition) {
		d := depOf(nn)
		d.Status.ReadyReplicas, d.Status.UpdatedReplicas, d.Status.Replicas, d.Status.AvailableReplicas = ready, updated, total, ready
		d.Status.Conditions = conds
		Expect(k8sClient.Status().Update(bg, d)).To(Succeed())
	}
	addPod := func(nn types.NamespacedName, suffix, ver string) *corev1.Pod {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-pod-" + suffix, Namespace: nn.Namespace,
			Labels: map[string]string{endpoint.SelectorLabel: nn.Name}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: apiserverName, Image: "registry.k8s.io/kube-apiserver:" + ver}}}}
		Expect(k8sClient.Create(bg, pod)).To(Succeed())
		pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		Expect(k8sClient.Status().Update(bg, pod)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(bg, pod) })
		return pod
	}
	cond := func(nn types.NamespacedName, t string) *metav1.Condition {
		return conditions.Get(vcpOf(nn).Status.Conditions, t)
	}
	image := func(nn types.NamespacedName) string { return depOf(nn).Spec.Template.Spec.Containers[0].Image }
	drain := func() []string {
		var out []string
		for {
			select {
			case e := <-fe.Events:
				out = append(out, strings.Fields(e)[1])
			default:
				return out
			}
		}
	}
	running := func(nn types.NamespacedName, ver string) { // a healthy one-replica control plane running ver
		reconcile(nn)
		setDeploymentStatus(nn, 1, 1, 1)
		addPod(nn, "old", ver)
		reconcile(nn)
	}

	It("scales without recreating the workload: 1 to 3 to 2", func() {
		nn := newVCP("m8-scale", testVersion, 1)
		running(nn, testVersion)
		for _, n := range []int32{3, 2} {
			v := vcpOf(nn)
			v.Spec.Replicas = &n
			Expect(k8sClient.Update(bg, v)).To(Succeed())
			uid := depOf(nn).UID
			reconcile(nn)
			Expect(*depOf(nn).Spec.Replicas).To(Equal(n))
			Expect(depOf(nn).UID).To(Equal(uid), "scaling changes replicas, it does not replace the Deployment")
		}
		d := depOf(nn)
		Expect(d.Spec.Strategy.RollingUpdate.MaxUnavailable.IntValue()).To(Equal(0), "capacity is never removed before a replacement is ready")
		Expect(d.Spec.Strategy.RollingUpdate.MaxSurge.IntValue()).To(Equal(1))
	})

	It("upgrades one minor at a time, allows patch changes, and refuses skips and downgrades", func() {
		nn := newVCP("m8-skew", testVersion, 1)
		running(nn, testVersion)
		set := func(ver string) {
			v := vcpOf(nn)
			v.Spec.Version = ver
			Expect(k8sClient.Update(bg, v)).To(Succeed())
			reconcile(nn)
		}
		set("v1.37.0") // skips v1.36
		Expect(cond(nn, "Stalled").Reason).To(Equal("UpgradeSkipsVersions"))
		Expect(image(nn)).To(HaveSuffix(":v1.35.5"), "the workload keeps the version it has")
		Expect(cond(nn, "Available").Status).To(Equal(metav1.ConditionTrue), "refusing an upgrade does not make the control plane unavailable")

		set("v1.34.0") // a lower minor
		Expect(cond(nn, "Stalled").Reason).To(Equal("DowngradeNotSupported"))
		Expect(image(nn)).To(HaveSuffix(":v1.35.5"))

		set("v1.35.7") // a patch change
		Expect(cond(nn, "Stalled")).To(BeNil())
		Expect(image(nn)).To(HaveSuffix(":v1.35.7"))

		set(verNext) // the next minor
		Expect(cond(nn, "Stalled")).To(BeNil())
		Expect(image(nn)).To(HaveSuffix(":v1.36.0"))
	})

	It("reports a rolling upgrade as Reconciling with both versions, then converged", func() {
		nn := newVCP("m8-roll", testVersion, 1)
		running(nn, testVersion)
		v := vcpOf(nn)
		v.Spec.Version = verNext
		Expect(k8sClient.Update(bg, v)).To(Succeed())
		addPod(nn, "new", verNext)
		setDeploymentStatus(nn, 1, 0, 2) // old ready, new not yet counted
		reconcile(nn)
		got := vcpOf(nn)
		Expect(got.Status.Versions).To(Equal([]arcologyv1alpha1.StatusVersion{{Version: testVersion, Replicas: 1}, {Version: verNext, Replicas: 1}}), "oldest first")
		rc := conditions.Get(got.Status.Conditions, "Reconciling")
		Expect(rc).NotTo(BeNil())
		Expect(rc.Reason).To(Equal("Upgrading"))
		Expect(conditions.Get(got.Status.Conditions, "Ready").Status).To(Equal(metav1.ConditionFalse))
		Expect(conditions.Get(got.Status.Conditions, "Available").Status).To(Equal(metav1.ConditionTrue), "the old replica keeps serving")
	})

	It("counts only ready replicas as running versions", func() {
		nn := newVCP("m8-readyonly", testVersion, 1)
		running(nn, testVersion)
		stuck := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-pod-stuck", Namespace: nn.Namespace,
			Labels: map[string]string{endpoint.SelectorLabel: nn.Name}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: apiserverName, Image: "registry.k8s.io/kube-apiserver:v1.35.99"}}}}
		Expect(k8sClient.Create(bg, stuck)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(bg, stuck) })
		reconcile(nn)
		Expect(vcpOf(nn).Status.Versions).To(Equal([]arcologyv1alpha1.StatusVersion{{Version: testVersion, Replicas: 1}}), "a pod stuck on a bad image is not a running version")
	})

	It("pauses a failed rollout (Stalled), keeps the old version serving, and recovers when fixed", func() {
		nn := newVCP("m8-badimage", testVersion, 1)
		running(nn, testVersion)
		v := vcpOf(nn)
		v.Spec.Version = "v1.35.99"
		Expect(k8sClient.Update(bg, v)).To(Succeed())
		setDeploymentStatus(nn, 1, 0, 2, appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse,
			Reason: "ProgressDeadlineExceeded", Message: "ReplicaSet has timed out progressing"})
		reconcile(nn)
		Expect(cond(nn, "Stalled").Reason).To(Equal("UpgradeStalled"))
		Expect(cond(nn, "Available").Status).To(Equal(metav1.ConditionTrue), "the old version keeps serving")
		Expect(cond(nn, "Ready").Status).To(Equal(metav1.ConditionFalse))

		// Fixed: go back to a working version in the same minor; the rollout progresses and Stalled clears.
		v = vcpOf(nn)
		v.Spec.Version = testVersion
		Expect(k8sClient.Update(bg, v)).To(Succeed())
		setDeploymentStatus(nn, 1, 1, 1, appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"})
		reconcile(nn)
		Expect(cond(nn, "Stalled")).To(BeNil())
	})

	It("rolls the pods when rotated material changes, and not otherwise", func() {
		nn := newVCP("m8-rotate", testVersion, 1)
		running(nn, testVersion)
		hash := func() string { return depOf(nn).Spec.Template.Annotations[plain.MaterialHashAnnotation] }
		h1 := hash()
		Expect(h1).NotTo(BeEmpty())
		reconcile(nn)
		Expect(hash()).To(Equal(h1), "no change, no roll")
		// Rotation replaces a leaf certificate: the controller-manager kubeconfig Secret changes.
		sec := &corev1.Secret{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: pki.SecretName(nn.Name, pki.SuffixControllerManager+"-kubeconfig")}, sec)).To(Succeed())
		sec.Data[pki.KubeconfigKey] = append(sec.Data[pki.KubeconfigKey], []byte("\n# rotated\n")...)
		Expect(k8sClient.Update(bg, sec)).To(Succeed())
		reconcile(nn)
		Expect(hash()).NotTo(Equal(h1), "changed rotated material rolls the workload, one replica at a time")
		// A CA change does not (the CA is not rotated automatically and the components reload it).
	})

	It("uses a local server for the controller-manager and scheduler kubeconfigs", func() {
		nn := newVCP("m8-local", testVersion, 1)
		reconcile(nn)
		for _, sfx := range []string{pki.SuffixControllerManager + "-kubeconfig", pki.SuffixScheduler + "-kubeconfig"} {
			s := &corev1.Secret{}
			Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: pki.SecretName(nn.Name, sfx)}, s)).To(Succeed())
			Expect(pki.KubeconfigServer(s.Data[pki.KubeconfigKey])).To(Equal("https://127.0.0.1:6443"),
				"they talk to the apiserver in their own pod, so a rolling upgrade never mixes a new controller-manager with an old apiserver")
		}
		s := &corev1.Secret{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: pki.SecretName(nn.Name, pki.SuffixKubeconfig)}, s)).To(Succeed())
		Expect(pki.KubeconfigServer(s.Data[pki.KubeconfigKey])).To(ContainSubstring("m8-local-apiserver"), "the admin kubeconfig uses the published endpoint")
	})

	It("ignores spec edits while paused and applies them after resume", func() {
		nn := newVCP("m8-pause", testVersion, 1)
		running(nn, testVersion)
		v := vcpOf(nn)
		v.Annotations = map[string]string{lifecycle.PausedAnnotation: trueStr}
		v.Spec.Version = "v1.35.7"
		Expect(k8sClient.Update(bg, v)).To(Succeed())
		reconcile(nn)
		Expect(image(nn)).To(HaveSuffix(":v1.35.5"), "paused: the edit does nothing")
		Expect(cond(nn, "Paused").Status).To(Equal(metav1.ConditionTrue))
		v = vcpOf(nn)
		v.Annotations = nil
		Expect(k8sClient.Update(bg, v)).To(Succeed())
		reconcile(nn)
		Expect(image(nn)).To(HaveSuffix(":v1.35.7"), "resumed: the edit applies")
		Expect(cond(nn, "Paused").Status).To(Equal(metav1.ConditionFalse))
	})

	It("deletes while still coming up, and deletes when its pool is already gone", func() {
		nn := newVCP("m8-del-early", testVersion, 1)
		reconcile(nn) // workload exists but never became ready
		Expect(k8sClient.Delete(bg, vcpOf(nn))).To(Succeed())
		reconcile(nn)
		Expect(k8serrors.IsNotFound(k8sClient.Get(bg, nn, &arcologyv1alpha1.VirtualizedControlPlane{}))).To(BeTrue())

		// A control plane bound to a pool that no longer exists can still be deleted (with an event saying
		// the credentials could not be revoked), instead of hanging forever.
		nn2 := newVCP("m8-del-nopool", testVersion, 1)
		reconcile(nn2)
		v := vcpOf(nn2)
		Expect(v.Status.DataStoreBoundName).To(Equal(testReadyPool))
		v.Status.DataStoreBoundName = "a-pool-that-is-gone"
		Expect(k8sClient.Status().Update(bg, v)).To(Succeed())
		drain()
		Expect(k8sClient.Delete(bg, vcpOf(nn2))).To(Succeed())
		reconcile(nn2)
		Expect(k8serrors.IsNotFound(k8sClient.Get(bg, nn2, &arcologyv1alpha1.VirtualizedControlPlane{}))).To(BeTrue())
		Expect(drain()).To(ContainElement(observability.ReasonDataStoreReleaseSkipped))
	})
})
