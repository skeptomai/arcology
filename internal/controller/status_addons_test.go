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
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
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
	"github.com/skeptomai/arcology/internal/tenant"
)

const kubeSystemNS = "kube-system"

// L2 for milestone M7: truth tables over the condition logic, status fields, transition events, and
// the addons and join material stage. The "tenant" here is the envtest API server itself.
var _ = Describe("Status truth and addons (M7)", Label("envtest"), func() {
	var (
		bg     = context.Background()
		fake   *datastore.Fake
		probes []error
		rec    *observability.Recorder
		fe     *events.FakeRecorder
		r      *VirtualizedControlPlaneReconciler
		now    time.Time
		clk    *clocktesting.FakePassiveClock
	)
	BeforeEach(func() {
		makeReadyPool()
		fake, probes, now = &datastore.Fake{}, nil, time.Now()
		clk = clocktesting.NewFakePassiveClock(now)
		fe = events.NewFakeRecorder(500)
		rec = &observability.Recorder{Inner: fe}
		r = &VirtualizedControlPlaneReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: rec, Clock: clk,
			Drivers:  map[arcologyv1alpha1.DataStoreType]datastore.Provisioner{arcologyv1alpha1.DataStoreTypeEtcd: fake},
			Backends: map[arcologyv1alpha1.Backend]backend.Backend{arcologyv1alpha1.BackendPlain: &plain.Backend{Client: k8sClient, Scheme: k8sClient.Scheme()}},
			Tenant: func(context.Context, string, int32, []byte, []byte, []byte) (client.Client, error) {
				return k8sClient, nil
			},
			Prober: func(context.Context, string, int32, []byte, []byte, []byte) error {
				if len(probes) == 0 {
					return nil
				}
				e := probes[0]
				probes = probes[1:]
				return e
			}}
	})
	AfterEach(func() { Expect(rec.Dropped).To(BeEmpty()) })

	newVCP := func(name string, mut func(*arcologyv1alpha1.VirtualizedControlPlane)) types.NamespacedName {
		v := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{Version: testVersion,
				Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendPlain},
				DataStoreRef:   arcologyv1alpha1.DataStoreRef{Name: testReadyPool},
				Network: arcologyv1alpha1.NetworkSpec{PodCIDR: testPodCIDR, ServiceCIDR: testServiceCIDR,
					ServiceType: arcologyv1alpha1.ServiceTypeClusterIP}}}
		if mut != nil {
			mut(v)
		}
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
	cond := func(nn types.NamespacedName, t string) *metav1.Condition {
		return conditions.Get(vcpOf(nn).Status.Conditions, t)
	}
	makeReady := func(nn types.NamespacedName, n int32) {
		d := &appsv1.Deployment{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: nn.Name + "-controlplane"}, d)).To(Succeed())
		d.Status.Replicas, d.Status.ReadyReplicas, d.Status.UpdatedReplicas, d.Status.AvailableReplicas = n, n, n, n
		Expect(k8sClient.Status().Update(bg, d)).To(Succeed())
	}
	addPod := func(nn types.NamespacedName, suffix, ver string) {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-pod-" + suffix, Namespace: nn.Namespace,
			Labels: map[string]string{endpoint.SelectorLabel: nn.Name}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: apiserverName, Image: "registry.k8s.io/kube-apiserver:" + ver}}}}
		Expect(k8sClient.Create(bg, pod)).To(Succeed())
		pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		Expect(k8sClient.Status().Update(bg, pod)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(bg, pod) })
	}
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
	status := func(nn types.NamespacedName, t string) metav1.ConditionStatus { return cond(nn, t).Status }

	It("walks the truth table: bring-up, healthy, probe failure, workload loss, datastore loss, and back", func() {
		nn := newVCP("m7-truth", nil)
		reconcile(nn)
		// Bring-up: workload not ready.
		Expect(status(nn, "Available")).To(Equal(metav1.ConditionFalse))
		Expect(status(nn, "Ready")).To(Equal(metav1.ConditionFalse))
		Expect(status(nn, "Reconciling")).To(Equal(metav1.ConditionTrue), "on its way, nothing stalled")
		Expect(cond(nn, "Stalled")).To(BeNil())
		Expect(status(nn, "DataStoreBound")).To(Equal(metav1.ConditionTrue))
		Expect(status(nn, "CertificatesValid")).To(Equal(metav1.ConditionTrue))

		// Healthy.
		makeReady(nn, 1)
		reconcile(nn)
		for _, t := range append([]string{"Ready"}, conditions.ReadyInputs...) {
			Expect(status(nn, t)).To(Equal(metav1.ConditionTrue), t)
		}
		Expect(cond(nn, "Reconciling")).To(BeNil(), "converged")
		Expect(cond(nn, "Stalled")).To(BeNil())
		Expect(*vcpOf(nn).Status.Initialization.ControlPlaneInitialized).To(BeTrue())

		// Probe failure: Available and Ready go False at once with a specific reason; the rest stays True.
		probes = []error{errors.New("connection refused")}
		reconcile(nn)
		Expect(status(nn, "Available")).To(Equal(metav1.ConditionFalse))
		Expect(cond(nn, "Available").Reason).To(Equal("ReadyzFailed"))
		Expect(status(nn, "Ready")).To(Equal(metav1.ConditionFalse))
		Expect(status(nn, "WorkloadAvailable")).To(Equal(metav1.ConditionTrue))
		Expect(*vcpOf(nn).Status.Initialization.ControlPlaneInitialized).To(BeTrue(), "never goes back")

		// Recovery.
		reconcile(nn)
		Expect(status(nn, "Ready")).To(Equal(metav1.ConditionTrue))

		// Workload loss.
		makeReady(nn, 0)
		reconcile(nn)
		Expect(status(nn, "WorkloadAvailable")).To(Equal(metav1.ConditionFalse))
		Expect(status(nn, "Available")).To(Equal(metav1.ConditionFalse))
		Expect(status(nn, "Ready")).To(Equal(metav1.ConditionFalse))
		makeReady(nn, 1)
		reconcile(nn)
		Expect(status(nn, "Ready")).To(Equal(metav1.ConditionTrue))

		// Datastore loss: the driver fails; an already bound control plane reports it and Ready is False.
		fake.Err = errors.New("etcd unreachable")
		_, err := r.Reconcile(bg, ctrl.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(status(nn, "DataStoreBound")).To(Equal(metav1.ConditionFalse))
		Expect(cond(nn, "DataStoreBound").Reason).To(Equal("BindFailed"))
		Expect(status(nn, "Ready")).To(Equal(metav1.ConditionFalse))
		// Static stability: the control plane is still serving, so Available and WorkloadAvailable stay True.
		Expect(status(nn, "Available")).To(Equal(metav1.ConditionTrue))
		Expect(status(nn, "WorkloadAvailable")).To(Equal(metav1.ConditionTrue))
		fake.Err = nil
		reconcile(nn)
		Expect(status(nn, "Ready")).To(Equal(metav1.ConditionTrue))
	})

	It("stalls only when an operator is needed, and clears it when fixed", func() {
		nn := newVCP("m7-stall", func(v *arcologyv1alpha1.VirtualizedControlPlane) {
			v.Spec.PKI.Mode = arcologyv1alpha1.PKIModeCertManager
			v.Spec.PKI.IssuerRef = &arcologyv1alpha1.ObjectRef{Name: "i", Kind: "ClusterIssuer", Group: "cert-manager.io"}
		})
		reconcile(nn)
		Expect(status(nn, "Stalled")).To(Equal(metav1.ConditionTrue))
		Expect(cond(nn, "Stalled").Reason).To(Equal("CertManagerModeNotImplemented"))
		Expect(cond(nn, "Reconciling")).To(BeNil(), "stalled is not 'in flight'")
		Expect(status(nn, "Ready")).To(Equal(metav1.ConditionFalse))
		Expect(cond(nn, "Ready").Reason).To(Equal(conditions.ReasonStalled))

		v := vcpOf(nn)
		v.Spec.PKI.Mode, v.Spec.PKI.IssuerRef = arcologyv1alpha1.PKIModeBuiltIn, nil
		Expect(k8sClient.Update(bg, v)).To(Succeed())
		reconcile(nn)
		Expect(cond(nn, "Stalled")).To(BeNil(), "the cause was fixed")
	})

	It("fills the status fields and tracks observedGeneration", func() {
		nn := newVCP("m7-fields", func(v *arcologyv1alpha1.VirtualizedControlPlane) { two := int32(2); v.Spec.Replicas = &two })
		reconcile(nn)
		makeReady(nn, 2)
		addPod(nn, "a", testVersion)
		reconcile(nn)
		v := vcpOf(nn)
		Expect(*v.Status.Replicas).To(Equal(int32(2)))
		Expect(*v.Status.ReadyReplicas).To(Equal(int32(2)))
		Expect(*v.Status.AvailableReplicas).To(Equal(int32(2)))
		Expect(*v.Status.UpToDateReplicas).To(Equal(int32(2)))
		Expect(v.Status.Versions).To(Equal([]arcologyv1alpha1.StatusVersion{{Version: testVersion, Replicas: 1}}))
		Expect(v.Status.Selector).NotTo(BeEmpty())
		Expect(v.Status.ObservedGeneration).To(Equal(v.Generation))
		for _, c := range v.Status.Conditions {
			Expect(c.ObservedGeneration).To(Equal(v.Generation), c.Type)
		}
		// A spec change moves the generation; the next pass catches up.
		v.Spec.Version = verNext
		Expect(k8sClient.Update(bg, v)).To(Succeed())
		reconcile(nn)
		v = vcpOf(nn)
		Expect(v.Status.ObservedGeneration).To(Equal(v.Generation))
	})

	It("emits one event per condition transition, with the condition's own reason", func() {
		nn := newVCP("m7-events", nil)
		reconcile(nn)
		first := drain()
		Expect(first).To(ContainElements("Bound", "CertificatesIssued"), "DataStoreBound and CertificatesValid became True")
		makeReady(nn, 1)
		reconcile(nn)
		Expect(drain()).To(ContainElements("WorkloadReady", "ReadyzOK", "AddonsInstalled", "AllConditionsMet", observability.ReasonControlPlaneAvailable))
		reconcile(nn)
		Expect(drain()).To(BeEmpty(), "a steady state emits nothing")
		probes = []error{errors.New("timeout")}
		reconcile(nn)
		Expect(drain()).To(ContainElement("ReadyzFailed"))
	})

	It("installs CoreDNS and the join material in the tenant, idempotently", func() {
		nn := newVCP("m7-addons", nil)
		reconcile(nn)
		makeReady(nn, 1)
		reconcile(nn)
		Expect(status(nn, "AddonsInstalled")).To(Equal(metav1.ConditionTrue))

		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: kubeSystemNS, Name: "coredns"}, dep)).To(Succeed())
		Expect(dep.Spec.Template.Spec.Containers[0].Image).To(HaveSuffix("coredns/coredns:v1.12.1"))
		svc := &corev1.Service{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: kubeSystemNS, Name: "kube-dns"}, svc)).To(Succeed())
		Expect(svc.Spec.ClusterIP).To(Equal("10.0.0.10"))

		// Join material: management Secret, tenant token Secret, cluster-info, bindings.
		js := &corev1.Secret{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: tenant.JoinTokenSecretName(nn.Name)}, js)).To(Succeed())
		id, secret := string(js.Data["token-id"]), string(js.Data["token-secret"])
		Expect(id).To(HaveLen(6))
		Expect(secret).To(HaveLen(16))
		Expect(string(js.Data["ca-cert-hash"])).To(HavePrefix("sha256:"))
		ts := &corev1.Secret{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: kubeSystemNS, Name: "bootstrap-token-" + id}, ts)).To(Succeed())
		Expect(ts.Type).To(Equal(corev1.SecretTypeBootstrapToken))
		Expect(string(ts.Data["usage-bootstrap-authentication"])).To(Equal(trueStr))
		Expect(string(ts.Data["auth-extra-groups"])).To(Equal("system:bootstrappers:kubeadm:default-node-token"))
		ci := &corev1.ConfigMap{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: "kube-public", Name: "cluster-info"}, ci)).To(Succeed())
		Expect(ci.Data["kubeconfig"]).To(ContainSubstring("certificate-authority-data"))

		// What `kubeadm join` reads before it starts the kubelet, with roles that let bootstrap tokens read it.
		kcfg := &corev1.ConfigMap{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: kubeSystemNS, Name: "kubeadm-config"}, kcfg)).To(Succeed())
		Expect(kcfg.Data["ClusterConfiguration"]).To(And(ContainSubstring("kubernetesVersion: "+testVersion), ContainSubstring("serviceSubnet: "+testServiceCIDR)))
		klet := &corev1.ConfigMap{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: kubeSystemNS, Name: "kubelet-config"}, klet)).To(Succeed())
		Expect(klet.Data["kubelet"]).To(And(ContainSubstring("clusterDNS:\n- 10.0.0.10"), ContainSubstring("cgroupDriver: systemd")))
		for _, name := range []string{"kubeadm:nodes-kubeadm-config", "kubeadm:kubelet-config"} {
			rb := &rbacv1.RoleBinding{}
			Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: kubeSystemNS, Name: name}, rb)).To(Succeed())
			Expect(rb.Subjects).To(ContainElement(HaveField("Name", "system:bootstrappers:kubeadm:default-node-token")))
		}

		gnb := &rbacv1.ClusterRoleBinding{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Name: "kubeadm:get-nodes"}, gnb)).To(Succeed())
		Expect(gnb.Subjects).To(ContainElement(HaveField("Name", "system:bootstrappers:kubeadm:default-node-token")))

		// Idempotent: the token is not replaced on the next pass.
		reconcile(nn)
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: tenant.JoinTokenSecretName(nn.Name)}, js)).To(Succeed())
		Expect(string(js.Data["token-id"])).To(Equal(id))

		// A deleted tenant token Secret is recreated from the management Secret.
		Expect(k8sClient.Delete(bg, ts)).To(Succeed())
		reconcile(nn)
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: kubeSystemNS, Name: "bootstrap-token-" + id}, ts)).To(Succeed())

		// Near expiry a new token replaces the old one.
		clk.SetTime(now.Add(24*time.Hour - 30*time.Minute))
		reconcile(nn)
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: tenant.JoinTokenSecretName(nn.Name)}, js)).To(Succeed())
		Expect(string(js.Data["token-id"])).NotTo(Equal(id))
	})

	It("removes CoreDNS when the addon is disabled", func() {
		nn := newVCP("m7-nodns", func(v *arcologyv1alpha1.VirtualizedControlPlane) {
			v.Spec.Addons.CoreDNS = arcologyv1alpha1.AddonModeDisabled
		})
		reconcile(nn)
		makeReady(nn, 1)
		reconcile(nn)
		Expect(status(nn, "AddonsInstalled")).To(Equal(metav1.ConditionTrue))
		err := k8sClient.Get(bg, client.ObjectKey{Namespace: kubeSystemNS, Name: "kube-dns"}, &corev1.Service{})
		Expect(err).To(HaveOccurred())
	})

	It("reports the tenant API being unreachable as AddonsInstalled False and Ready False", func() {
		nn := newVCP("m7-tenantdown", nil)
		reconcile(nn)
		makeReady(nn, 1)
		r.Tenant = func(context.Context, string, int32, []byte, []byte, []byte) (client.Client, error) {
			return nil, errors.New("connection refused")
		}
		reconcile(nn)
		Expect(status(nn, "AddonsInstalled")).To(Equal(metav1.ConditionFalse))
		Expect(cond(nn, "AddonsInstalled").Reason).To(Equal("AddonInstallFailed"))
		Expect(status(nn, "Ready")).To(Equal(metav1.ConditionFalse))
	})
})
