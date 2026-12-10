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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/datastore"
	"github.com/skeptomai/arcology/internal/endpoint"
	"github.com/skeptomai/arcology/internal/lifecycle"
	"github.com/skeptomai/arcology/internal/observability"
	"github.com/skeptomai/arcology/internal/pki"
)

const lbAddr = "198.51.100.249"

var _ = Describe("Endpoint stage (M5)", Label("envtest"), func() {
	var (
		bg = context.Background()
		r  *VirtualizedControlPlaneReconciler
	)
	BeforeEach(func() {
		makeReadyPool()
		r = &VirtualizedControlPlaneReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(),
			Recorder: &observability.Recorder{Inner: events.NewFakeRecorder(100)}, Clock: clocktesting.NewFakePassiveClock(time.Now()),
			Drivers: map[arcologyv1alpha1.DataStoreType]datastore.Provisioner{arcologyv1alpha1.DataStoreTypeEtcd: &datastore.Fake{}}}
	})
	newVCP := func(name string, mut func(*arcologyv1alpha1.VirtualizedControlPlane)) types.NamespacedName {
		v := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{Version: testVersion,
				Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendPlain},
				DataStoreRef:   arcologyv1alpha1.DataStoreRef{Name: testReadyPool},
				Network:        arcologyv1alpha1.NetworkSpec{PodCIDR: testPodCIDR, ServiceCIDR: testServiceCIDR}}}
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
	reconcile := func(nn types.NamespacedName) ctrl.Result {
		res, err := r.Reconcile(bg, ctrl.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())
		return res
	}
	vcpOf := func(nn types.NamespacedName) *arcologyv1alpha1.VirtualizedControlPlane {
		o := &arcologyv1alpha1.VirtualizedControlPlane{}
		Expect(k8sClient.Get(bg, nn, o)).To(Succeed())
		return o
	}
	svcOf := func(v *arcologyv1alpha1.VirtualizedControlPlane) *corev1.Service {
		s := &corev1.Service{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: v.Namespace, Name: endpoint.ServiceName(v)}, s)).To(Succeed())
		return s
	}
	route := func(name string) (*unstructured.Unstructured, error) {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(endpoint.TraefikRouteTCP)
		return u, k8sClient.Get(bg, client.ObjectKey{Namespace: testNamespace, Name: name}, u)
	}

	It("waits for a LoadBalancer address, then publishes it with the controller's own field manager", func() {
		nn := newVCP("m5-lb", func(v *arcologyv1alpha1.VirtualizedControlPlane) { v.Spec.Network.Address = lbAddr })
		res := reconcile(nn)
		v := vcpOf(nn)
		svc := svcOf(v)
		Expect(svc.Spec.Type).To(Equal(corev1.ServiceTypeLoadBalancer))
		Expect(svc.Annotations).To(HaveKeyWithValue(endpoint.MetalLBAddressAnnotation, lbAddr))
		Expect(svc.Spec.Selector).To(HaveKeyWithValue(endpoint.SelectorLabel, nn.Name))
		Expect(v.Spec.ControlPlaneEndpoint.Host).To(BeEmpty(), "no address yet, so nothing is published")
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))

		svc.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: lbAddr}}
		Expect(k8sClient.Status().Update(bg, svc)).To(Succeed())
		reconcile(nn)
		v = vcpOf(nn)
		Expect(v.Spec.ControlPlaneEndpoint).To(Equal(arcologyv1alpha1.APIEndpoint{Host: lbAddr, Port: 6443}))
		owners := map[string]bool{}
		for _, mf := range v.ManagedFields {
			owners[mf.Manager] = true
		}
		Expect(owners).To(HaveKey(lifecycle.EndpointFieldManager))

		// The serving certificate and the admin kubeconfig carry the address.
		sec := &corev1.Secret{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: pki.SecretName(nn.Name, pki.SuffixAPIServer)}, sec)).To(Succeed())
		kc, err := pki.ParseKeyCert(sec.Data[pki.CertKey], sec.Data[pki.PrivateKey])
		Expect(err).NotTo(HaveOccurred())
		Expect(kc.Cert.VerifyHostname(lbAddr)).To(Succeed())
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: pki.SecretName(nn.Name, pki.SuffixKubeconfig)}, sec)).To(Succeed())
		Expect(pki.KubeconfigServer(sec.Data[pki.KubeconfigKey])).To(Equal("https://" + lbAddr + ":6443"))
	})

	It("is idempotent and writes the endpoint once", func() {
		nn := newVCP("m5-idem", func(v *arcologyv1alpha1.VirtualizedControlPlane) {
			v.Spec.Network.ServiceType = arcologyv1alpha1.ServiceTypeClusterIP
		})
		reconcile(nn)
		first, svc1 := vcpOf(nn), svcOf(vcpOf(nn))
		Expect(first.Spec.ControlPlaneEndpoint.Host).To(Equal("m5-idem-apiserver.default.svc"))
		reconcile(nn)
		reconcile(nn)
		after := vcpOf(nn)
		Expect(after.Generation).To(Equal(first.Generation), "the endpoint was not rewritten")
		Expect(svcOf(after).ResourceVersion).To(Equal(svc1.ResourceVersion))
	})

	It("publishes a shared route with TLS passthrough and the first DNS name as the endpoint", func() {
		nn := newVCP("m5-shared", func(v *arcologyv1alpha1.VirtualizedControlPlane) {
			v.Spec.Network.ServiceType = arcologyv1alpha1.ServiceTypeSharedSNI
			v.Spec.Network.DNSNames = []string{"m5-shared.cp.home.example"}
		})
		reconcile(nn)
		v := vcpOf(nn)
		Expect(v.Spec.ControlPlaneEndpoint).To(Equal(arcologyv1alpha1.APIEndpoint{Host: "m5-shared.cp.home.example", Port: 443}))
		Expect(svcOf(v).Spec.Type).To(Equal(corev1.ServiceTypeClusterIP), "the address is shared, so the Service is internal")
		u, err := route(nn.Name)
		Expect(err).NotTo(HaveOccurred())
		passthrough, _, _ := unstructured.NestedBool(u.Object, "spec", "tls", "passthrough")
		Expect(passthrough).To(BeTrue(), "the router must never terminate TLS")
		routes, _, _ := unstructured.NestedSlice(u.Object, "spec", "routes")
		Expect(routes).To(HaveLen(1))
		Expect(routes[0].(map[string]any)["match"]).To(Equal("HostSNI(`m5-shared.cp.home.example`)"))
		Expect(metav1.IsControlledBy(u, v)).To(BeTrue())
	})

	It("removes the shared route when the control plane stops being shared", func() {
		nn := newVCP("m5-switch", func(v *arcologyv1alpha1.VirtualizedControlPlane) {
			v.Spec.Network.ServiceType = arcologyv1alpha1.ServiceTypeSharedSNI
			v.Spec.Network.DNSNames = []string{"m5-switch.cp.home.example"}
		})
		reconcile(nn)
		_, err := route(nn.Name)
		Expect(err).NotTo(HaveOccurred())
		v := vcpOf(nn)
		v.Spec.Network.ServiceType = arcologyv1alpha1.ServiceTypeClusterIP
		Expect(k8sClient.Update(bg, v)).To(Succeed())
		reconcile(nn)
		_, err = route(nn.Name)
		Expect(k8serrors.IsNotFound(err)).To(BeTrue())
	})

	It("rejects SharedSNI without a DNS name at admission", func() {
		v := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Name: "m5-noname", Namespace: testNamespace},
			Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{Version: testVersion,
				Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendPlain},
				DataStoreRef:   arcologyv1alpha1.DataStoreRef{Name: testReadyPool},
				Network: arcologyv1alpha1.NetworkSpec{PodCIDR: testPodCIDR, ServiceCIDR: testServiceCIDR,
					ServiceType: arcologyv1alpha1.ServiceTypeSharedSNI}}}
		Expect(k8sClient.Create(bg, v)).NotTo(Succeed())
	})
})
