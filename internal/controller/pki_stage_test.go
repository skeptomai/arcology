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
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/conditions"
	"github.com/skeptomai/arcology/internal/datastore"
	"github.com/skeptomai/arcology/internal/lifecycle"
	"github.com/skeptomai/arcology/internal/observability"
	"github.com/skeptomai/arcology/internal/pki"
)

var _ = Describe("PKI stage (M3)", Label("envtest"), func() {
	var (
		bg  = context.Background()
		t0  = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
		clk *clocktesting.FakePassiveClock
		fe  *events.FakeRecorder
		rec *observability.Recorder
		r   *VirtualizedControlPlaneReconciler
	)

	newVCP := func(name string, mut func(*arcologyv1alpha1.VirtualizedControlPlane)) types.NamespacedName {
		vcp := &arcologyv1alpha1.VirtualizedControlPlane{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{
				Version:        testVersion,
				Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendPlain},
				DataStoreRef:   arcologyv1alpha1.DataStoreRef{Name: testReadyPool},
				Network:        arcologyv1alpha1.NetworkSpec{PodCIDR: testPodCIDR, ServiceCIDR: testServiceCIDR},
			},
		}
		vcp.Spec.Network.ServiceType = arcologyv1alpha1.ServiceTypeClusterIP // publishes at once, no LoadBalancer needed
		if mut != nil {
			mut(vcp)
		}
		Expect(k8sClient.Create(bg, vcp)).To(Succeed())
		nn := types.NamespacedName{Name: name, Namespace: testNamespace}
		DeferCleanup(func() {
			obj := &arcologyv1alpha1.VirtualizedControlPlane{}
			if k8sClient.Get(bg, nn, obj) == nil {
				obj.Finalizers = nil
				_ = k8sClient.Update(bg, obj)
				_ = k8sClient.Delete(bg, obj)
			}
		})
		return nn
	}
	reconcile := func(nn types.NamespacedName) ctrl.Result {
		res, err := r.Reconcile(bg, ctrl.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())
		return res
	}
	getVCP := func(nn types.NamespacedName) *arcologyv1alpha1.VirtualizedControlPlane {
		o := &arcologyv1alpha1.VirtualizedControlPlane{}
		Expect(k8sClient.Get(bg, nn, o)).To(Succeed())
		return o
	}
	secret := func(nn types.NamespacedName, suffix string) *corev1.Secret {
		s := &corev1.Secret{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: pki.SecretName(nn.Name, suffix)}, s)).To(Succeed(), suffix)
		return s
	}
	allSuffixes := []string{pki.SuffixCA, pki.SuffixProxyCA, pki.SuffixSA, pki.SuffixAPIServer, pki.SuffixKubeletClient,
		pki.SuffixFrontProxyClient, pki.SuffixControllerManager, pki.SuffixScheduler, pki.SuffixAdmin, pki.SuffixKubeconfig,
		pki.SuffixControllerManager + "-kubeconfig", pki.SuffixScheduler + "-kubeconfig"}

	BeforeEach(func() {
		clk = clocktesting.NewFakePassiveClock(t0)
		fe = events.NewFakeRecorder(100)
		rec = &observability.Recorder{Inner: fe}
		makeReadyPool()
		r = &VirtualizedControlPlaneReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: rec, Clock: clk,
			Drivers: map[arcologyv1alpha1.DataStoreType]datastore.Provisioner{arcologyv1alpha1.DataStoreTypeEtcd: &datastore.Fake{}}}
	})
	AfterEach(func() { Expect(rec.Dropped).To(BeEmpty()) })

	It("creates every Secret with the contract's name, type, label and owner, and reports CertificatesValid", func() {
		nn := newVCP("m3-basic", nil)
		res := reconcile(nn)
		vcp := getVCP(nn)

		for _, sfx := range allSuffixes {
			s := secret(nn, sfx)
			Expect(string(s.Type)).To(Equal(pki.SecretType), sfx)
			Expect(s.Labels).To(HaveKeyWithValue(pki.ClusterNameLabel, nn.Name), sfx)
			Expect(metav1.IsControlledBy(s, vcp)).To(BeTrue(), sfx+" is owned by the control plane so garbage collection removes it")
		}
		Expect(secret(nn, pki.SuffixKubeconfig).Data).To(HaveKey(pki.KubeconfigKey))
		for _, sfx := range []string{pki.SuffixCA, pki.SuffixProxyCA, pki.SuffixSA, pki.SuffixAPIServer, pki.SuffixAdmin} {
			Expect(secret(nn, sfx).Data).To(HaveKey(pki.CertKey))
			Expect(secret(nn, sfx).Data).To(HaveKey(pki.PrivateKey))
		}

		c := conditions.Get(vcp.Status.Conditions, arcologyv1alpha1.CertificatesValidCondition)
		Expect(c.Status).To(Equal(metav1.ConditionTrue))
		Expect(vcp.Status.CertificatesExpire).NotTo(BeNil())
		// The next look is no later than the rotation time (a year minus 30 days); the workload stage may ask for sooner.
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(res.RequeueAfter).To(BeNumerically("<=", pki.DefaultValidity-pki.DefaultRotateBefore+time.Minute))
	})

	It("is idempotent: a second reconcile rewrites nothing", func() {
		nn := newVCP("m3-idem", nil)
		reconcile(nn)
		before := map[string]string{}
		for _, sfx := range allSuffixes {
			before[sfx] = secret(nn, sfx).ResourceVersion
		}
		for range 2 {
			reconcile(nn)
		}
		for _, sfx := range allSuffixes {
			Expect(secret(nn, sfx).ResourceVersion).To(Equal(before[sfx]), sfx)
		}
	})

	It("recreates a deleted Secret", func() {
		nn := newVCP("m3-recreate", nil)
		reconcile(nn)
		for _, sfx := range []string{pki.SuffixAdmin, pki.SuffixKubeconfig, pki.SuffixAPIServer} {
			Expect(k8sClient.Delete(bg, secret(nn, sfx))).To(Succeed())
		}
		reconcile(nn)
		for _, sfx := range []string{pki.SuffixAdmin, pki.SuffixKubeconfig, pki.SuffixAPIServer} {
			Expect(secret(nn, sfx).Data).NotTo(BeEmpty(), sfx)
		}
		Expect(conditions.IsTrue(getVCP(nn).Status.Conditions, arcologyv1alpha1.CertificatesValidCondition)).To(BeTrue())
	})

	It("rotates leaf certificates before expiry and leaves the CAs and the service-account key untouched", func() {
		nn := newVCP("m3-rotate", func(v *arcologyv1alpha1.VirtualizedControlPlane) {
			validity, before := int32(3*3600), int32(3600) // rotate at +2h
			v.Spec.PKI.CertificateValiditySeconds = &validity
			v.Spec.PKI.RotateBeforeSeconds = &before
		})
		res := reconcile(nn)
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(res.RequeueAfter).To(BeNumerically("<=", 2*time.Hour+time.Minute))
		first := map[string][]byte{}
		for _, sfx := range allSuffixes {
			first[sfx] = secret(nn, sfx).Data[pki.CertKey]
		}
		firstKubeconfig := secret(nn, pki.SuffixKubeconfig).Data[pki.KubeconfigKey]
		firstExpiry := getVCP(nn).Status.CertificatesExpire.Time

		clk.SetTime(t0.Add(time.Hour + 59*time.Minute))
		reconcile(nn)
		Expect(secret(nn, pki.SuffixAdmin).Data[pki.CertKey]).To(Equal(first[pki.SuffixAdmin]), "not yet due")

		clk.SetTime(t0.Add(2*time.Hour + time.Minute))
		reconcile(nn)
		for _, sfx := range []string{pki.SuffixAPIServer, pki.SuffixKubeletClient, pki.SuffixFrontProxyClient,
			pki.SuffixControllerManager, pki.SuffixScheduler, pki.SuffixAdmin} {
			Expect(secret(nn, sfx).Data[pki.CertKey]).NotTo(Equal(first[sfx]), sfx+" should have been replaced")
		}
		for _, sfx := range []string{pki.SuffixCA, pki.SuffixProxyCA, pki.SuffixSA} {
			Expect(secret(nn, sfx).Data[pki.CertKey]).To(Equal(first[sfx]), sfx+" must be untouched by rotation")
		}
		Expect(secret(nn, pki.SuffixKubeconfig).Data[pki.KubeconfigKey]).NotTo(Equal(firstKubeconfig), "kubeconfig follows the new admin certificate")
		Expect(getVCP(nn).Status.CertificatesExpire.Time).To(BeTemporally(">", firstExpiry))
		Expect(conditions.IsTrue(getVCP(nn).Status.Conditions, arcologyv1alpha1.CertificatesValidCondition)).To(BeTrue())
	})

	It("turns CertificatesValid False and Stalled for an expired CA, and recovers when it is replaced", func() {
		nn := newVCP("m3-expiredca", nil)
		expired, err := pki.NewCA("kubernetes", t0.Add(-48*time.Hour), time.Hour)
		Expect(err).NotTo(HaveOccurred())
		bad := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: pki.SecretName(nn.Name, pki.SuffixCA), Namespace: nn.Namespace},
			Type:       pki.SecretType,
			Data:       map[string][]byte{pki.CertKey: expired.CertPEM, pki.PrivateKey: expired.KeyPEM},
		}
		Expect(k8sClient.Create(bg, bad)).To(Succeed())

		reconcile(nn)
		vcp := getVCP(nn)
		c := conditions.Get(vcp.Status.Conditions, arcologyv1alpha1.CertificatesValidCondition)
		Expect(c.Status).To(Equal(metav1.ConditionFalse))
		Expect(c.Reason).To(Equal("CertificateAuthorityInvalid"))
		Expect(conditions.IsTrue(vcp.Status.Conditions, arcologyv1alpha1.StalledCondition)).To(BeTrue())
		Expect(conditions.Get(vcp.Status.Conditions, arcologyv1alpha1.ReadyCondition).Status).To(Equal(metav1.ConditionFalse))

		good, err := pki.NewCA("kubernetes", t0, pki.CAValidity)
		Expect(err).NotTo(HaveOccurred())
		cur := secret(nn, pki.SuffixCA)
		cur.Data = map[string][]byte{pki.CertKey: good.CertPEM, pki.PrivateKey: good.KeyPEM}
		Expect(k8sClient.Update(bg, cur)).To(Succeed())

		reconcile(nn)
		vcp = getVCP(nn)
		Expect(conditions.IsTrue(vcp.Status.Conditions, arcologyv1alpha1.CertificatesValidCondition)).To(BeTrue())
		Expect(conditions.Get(vcp.Status.Conditions, arcologyv1alpha1.StalledCondition)).To(BeNil())
	})

	It("puts the published endpoint into the serving certificate and the kubeconfigs", func() {
		nn := newVCP("m3-endpoint", nil)
		reconcile(nn)
		host := "m3-endpoint-apiserver.default.svc"
		Expect(getVCP(nn).Spec.ControlPlaneEndpoint.Host).To(Equal(host))
		Expect(pki.KubeconfigServer(secret(nn, pki.SuffixKubeconfig).Data[pki.KubeconfigKey])).To(Equal("https://" + host + ":6443"))
		kc, err := pki.ParseKeyCert(secret(nn, pki.SuffixAPIServer).Data[pki.CertKey], secret(nn, pki.SuffixAPIServer).Data[pki.PrivateKey])
		Expect(err).NotTo(HaveOccurred())
		Expect(kc.Cert.VerifyHostname(host)).To(Succeed(), "the endpoint stage runs before the PKI, so the first certificate already has the address")
	})

	It("does nothing for the PKI while paused", func() {
		nn := newVCP("m3-paused", nil)
		vcp := getVCP(nn)
		vcp.Annotations = map[string]string{lifecycle.PausedAnnotation: trueStr}
		Expect(k8sClient.Update(bg, vcp)).To(Succeed())
		reconcile(nn)
		err := k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: pki.SecretName(nn.Name, pki.SuffixCA)}, &corev1.Secret{})
		Expect(k8serrors.IsNotFound(err)).To(BeTrue())
	})

	It("stalls with a clear reason for the CertManager mode, which is not implemented yet", func() {
		nn := newVCP("m3-certmanager", func(v *arcologyv1alpha1.VirtualizedControlPlane) {
			v.Spec.PKI.Mode = arcologyv1alpha1.PKIModeCertManager
			v.Spec.PKI.IssuerRef = &arcologyv1alpha1.ObjectRef{Name: "issuer", Kind: "ClusterIssuer", Group: "cert-manager.io"}
		})
		reconcile(nn)
		vcp := getVCP(nn)
		Expect(conditions.Get(vcp.Status.Conditions, arcologyv1alpha1.CertificatesValidCondition).Reason).To(Equal("CertManagerModeNotImplemented"))
		Expect(conditions.IsTrue(vcp.Status.Conditions, arcologyv1alpha1.StalledCondition)).To(BeTrue())
	})
})
