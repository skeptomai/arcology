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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/datastore/etcd"
	"github.com/skeptomai/arcology/internal/pki"
	"github.com/skeptomai/arcology/internal/render"
	tenantstage "github.com/skeptomai/arcology/internal/tenant"
)

const bindAllFlag = "--bind-address=0.0.0.0"

// startRenderedAPIServer materializes the rendered Material into a temp directory, rewrites only
// what a process on this host must differ in (paths, bind address, port), and starts the real
// kube-apiserver with the rendered flags. It returns a client built from the admin kubeconfig.
func startRenderedAPIServer(spec backend.ControlPlaneSpec, cluster, ns string) (*kubernetes.Clientset, int) {
	bg := context.Background()
	root := GinkgoT().TempDir()
	port := freePort()
	secretOf := map[string]*corev1.Secret{}
	for _, m := range spec.Material {
		s := &corev1.Secret{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: ns, Name: m.SecretName}, s)).To(Succeed(), m.Name)
		secretOf[m.Name] = s
	}
	api := spec.Components[0]
	Expect(api.Name).To(Equal(apiserverName))
	for _, mnt := range api.Mounts {
		dir := strings.Replace(mnt.Path, "/etc/kubernetes", filepath.Join(root, "etc"), 1)
		Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
		for k, v := range secretOf[mnt.Material].Data {
			if len(mnt.Keys) > 0 && !slices.Contains(mnt.Keys, k) {
				continue // the rendered spec limits which keys the apiserver may see
			}
			Expect(os.WriteFile(filepath.Join(dir, k), v, 0o600)).To(Succeed())
		}
	}
	args := make([]string, 0, len(api.Args))
	for _, a := range api.Args {
		a = strings.ReplaceAll(a, "/etc/kubernetes", filepath.Join(root, "etc"))
		switch {
		case a == fmt.Sprintf("--secure-port=%d", render.SecurePort):
			a = fmt.Sprintf("--secure-port=%d", port)
		case a == bindAllFlag:
			a = "--bind-address=127.0.0.1"
		}
		args = append(args, a)
	}
	start(filepath.Join(getFirstFoundEnvTestBinaryDir(), apiserverName), args...)

	admin := &corev1.Secret{}
	Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: ns, Name: pki.SecretName(cluster, pki.SuffixKubeconfig)}, admin)).To(Succeed())
	rc, err := clientcmd.RESTConfigFromKubeConfig(admin.Data[pki.KubeconfigKey])
	Expect(err).NotTo(HaveOccurred())
	rc.Host = fmt.Sprintf("https://127.0.0.1:%d", port)
	rc.Timeout = 10 * time.Second
	cs, err := kubernetes.NewForConfig(rc)
	Expect(err).NotTo(HaveOccurred())
	return cs, port
}

// L4 for milestone M5: two real kube-apiservers on one datastore pool, started with the rendered
// flags, each with its own PKI and binding.
var _ = Describe("Rendered control planes on one shared etcd pool (M5, L4)", Label("integration"), func() {
	It("serves two tenants from one pool without them seeing each other", func() {
		bg := context.Background()
		f := newPoolFixture("l4-shared")
		stage := &pki.Stage{Client: k8sClient, Scheme: k8sClient.Scheme()}
		type tenant struct {
			vcp *arcologyv1alpha1.VirtualizedControlPlane
			api *kubernetes.Clientset
		}
		ts := make([]tenant, 0, 2)
		for _, name := range []string{"l4-ten-a", "l4-ten-b"} {
			v := f.vcp(name)
			binding, err := f.driver.Bind(bg, f.pool, v)
			Expect(err).NotTo(HaveOccurred())
			_, err = stage.Reconcile(bg, v, v.Name, time.Now())
			Expect(err).NotTo(HaveOccurred())
			spec, err := render.Render(v, render.Inputs{ClusterName: v.Name, Binding: binding})
			Expect(err).NotTo(HaveOccurred())
			cs, _ := startRenderedAPIServer(spec, v.Name, v.Namespace)
			ts = append(ts, tenant{v, cs})
		}
		a, b := ts[0], ts[1]

		// Both serve /readyz.
		for _, t := range ts {
			Eventually(func() error {
				_, err := t.api.Discovery().RESTClient().Get().AbsPath("/readyz").DoRaw(bg)
				return err
			}, 120*time.Second, time.Second).Should(Succeed(), t.vcp.Name)
		}

		// Tenant A's objects are invisible to B, and a same-named object is independent.
		cmA := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "only-a"}, Data: map[string]string{"who": "a"}}
		_, err := a.api.CoreV1().ConfigMaps("default").Create(bg, cmA, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())
		_, err = b.api.CoreV1().ConfigMaps("default").Get(bg, "only-a", metav1.GetOptions{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "tenant B must not see tenant A's object: %v", err)

		for name, t := range map[string]tenant{"a": a, "b": b} {
			_, err := t.api.CoreV1().ConfigMaps("default").Create(bg,
				&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "same"}, Data: map[string]string{"who": name}}, metav1.CreateOptions{})
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(a.api.CoreV1().ConfigMaps("default").Delete(bg, "same", metav1.DeleteOptions{})).To(Succeed())
		got, err := b.api.CoreV1().ConfigMaps("default").Get(bg, "same", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred(), "deleting a key in A is invisible in B")
		Expect(got.Data["who"]).To(Equal("b"))

		// The data lives under each tenant's own prefix, and no compaction key was written at the root
		// (the rendered flags turn the apiserver's own compaction off).
		// --etcd-prefix is the registry prefix itself, so keys sit directly under the tenant prefix.
		resp, err := f.admin.Get(bg, etcd.TenantPrefix(a.vcp)+"/configmaps/default/only-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Kvs).To(HaveLen(1))
		none, err := f.admin.Get(bg, "compact_rev_key")
		Expect(err).NotTo(HaveOccurred())
		Expect(none.Kvs).To(BeEmpty())

		// And at the datastore: A's own certificate cannot read B's range.
		_, err = f.tenant(a.vcp).Get(bg, etcd.TenantPrefix(b.vcp)+"/configmaps/default/same")
		Expect(denied(err)).To(BeTrue(), "A's etcd credentials must not read B's range: %v", err)
	})
})

// L4 for milestone M7: the addons and join material stage against a real tenant apiserver.
var _ = Describe("Addons and join material against a real tenant API (M7, L4)", Label("integration"), func() {
	It("installs CoreDNS and a join token that the tenant accepts", func() {
		bg := context.Background()
		f := newPoolFixture("l4-addons")
		v := f.vcp("l4-addons-cp")
		binding, err := f.driver.Bind(bg, f.pool, v)
		Expect(err).NotTo(HaveOccurred())
		_, err = (&pki.Stage{Client: k8sClient, Scheme: k8sClient.Scheme()}).Reconcile(bg, v, v.Name, time.Now())
		Expect(err).NotTo(HaveOccurred())
		spec, err := render.Render(v, render.Inputs{ClusterName: v.Name, Binding: binding})
		Expect(err).NotTo(HaveOccurred())
		cs, port := startRenderedAPIServer(spec, v.Name, v.Namespace)
		Eventually(func() error {
			_, err := cs.Discovery().RESTClient().Get().AbsPath("/readyz").DoRaw(bg)
			return err
		}, 120*time.Second, time.Second).Should(Succeed())

		v.Spec.ControlPlaneEndpoint = arcologyv1alpha1.APIEndpoint{Host: "127.0.0.1", Port: int32(port)}
		stage := &tenantstage.Stage{Mgmt: k8sClient, Scheme: k8sClient.Scheme(), Connect: tenantstage.Dial}
		Eventually(func() error {
			_, err := stage.Reconcile(bg, v, v.Name)
			return err
		}, 60*time.Second, 2*time.Second).Should(Succeed(), "the bootstrap RBAC appears a moment after the API server starts")
		_, err = stage.Reconcile(bg, v, v.Name) // idempotent
		Expect(err).NotTo(HaveOccurred())

		dep, err := cs.AppsV1().Deployments("kube-system").Get(bg, "coredns", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(*dep.Spec.Replicas).To(Equal(int32(2)))
		svc, err := cs.CoreV1().Services("kube-system").Get(bg, "kube-dns", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(svc.Spec.ClusterIP).To(Equal("10.0.0.10"))

		js := &corev1.Secret{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: v.Namespace, Name: tenantstage.JoinTokenSecretName(v.Name)}, js)).To(Succeed())
		token := string(js.Data["token"])
		// The tenant has the matching bootstrap token Secret.
		_, err = cs.CoreV1().Secrets("kube-system").Get(bg, "bootstrap-token-"+string(js.Data["token-id"]), metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		// The token authenticates: Forbidden (not Unauthorized) and the error names the bootstrap user.
		ca := &corev1.Secret{}
		Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: v.Namespace, Name: pki.SecretName(v.Name, pki.SuffixCA)}, ca)).To(Succeed())
		tokenClient, err := kubernetes.NewForConfig(&rest.Config{Host: fmt.Sprintf("https://127.0.0.1:%d", port), BearerToken: token,
			TLSClientConfig: rest.TLSClientConfig{CAData: ca.Data[pki.CertKey]}, Timeout: 10 * time.Second})
		Expect(err).NotTo(HaveOccurred())
		_, err = tokenClient.CoreV1().Namespaces().List(bg, metav1.ListOptions{})
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "expected Forbidden, got %v", err)
		Expect(err.Error()).To(ContainSubstring("system:bootstrap:" + string(js.Data["token-id"])))
		// A wrong token is Unauthorized.
		bad, _ := kubernetes.NewForConfig(&rest.Config{Host: fmt.Sprintf("https://127.0.0.1:%d", port), BearerToken: "abcdef.0123456789abcdef",
			TLSClientConfig: rest.TLSClientConfig{CAData: ca.Data[pki.CertKey]}, Timeout: 10 * time.Second})
		_, err = bad.CoreV1().Namespaces().List(bg, metav1.ListOptions{})
		Expect(apierrors.IsUnauthorized(err)).To(BeTrue(), "a wrong token must be Unauthorized, got %v", err)
		// cluster-info is readable without credentials and carries the endpoint and the CA.
		anon, _ := kubernetes.NewForConfig(&rest.Config{Host: fmt.Sprintf("https://127.0.0.1:%d", port),
			TLSClientConfig: rest.TLSClientConfig{CAData: ca.Data[pki.CertKey]}, Timeout: 10 * time.Second})
		ci, err := anon.CoreV1().ConfigMaps("kube-public").Get(bg, "cluster-info", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(ci.Data["kubeconfig"]).To(ContainSubstring(fmt.Sprintf("127.0.0.1:%d", port)))
	})
})
