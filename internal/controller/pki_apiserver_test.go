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
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clocktesting "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/lifecycle"
	"github.com/skeptomai/arcology/internal/pki"
)

func freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func start(bin string, args ...string) {
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = GinkgoWriter, GinkgoWriter
	Expect(cmd.Start()).To(Succeed())
	DeferCleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
}

// L4 (early form), plan milestone M3: a real kube-apiserver started with our serving certificate,
// CAs, front-proxy material and service-account keys accepts clients that use our kubeconfigs.
var _ = Describe("PKI against a real kube-apiserver (M3, L4)", Label("integration"), func() {
	It("accepts the admin, scheduler and controller-manager kubeconfigs and rejects strangers", func() {
		bg := context.Background()
		binDir := getFirstFoundEnvTestBinaryDir()
		Expect(binDir).NotTo(BeEmpty(), "run make setup-envtest first")
		apiPort := freePort()

		// 1. Generate the PKI with the real stage, against the envtest API server's Secrets.
		vcp := &arcologyv1alpha1.VirtualizedControlPlane{
			ObjectMeta: metav1.ObjectMeta{Name: "m3-l4", Namespace: testNamespace},
			Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{
				Version:        testVersion,
				Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendPlain},
				DataStoreRef:   arcologyv1alpha1.DataStoreRef{Name: testPool},
				Network:        arcologyv1alpha1.NetworkSpec{PodCIDR: testPodCIDR, ServiceCIDR: testServiceCIDR},
			},
		}
		Expect(k8sClient.Create(bg, vcp)).To(Succeed())
		nn := types.NamespacedName{Name: vcp.Name, Namespace: vcp.Namespace}
		Expect(lifecycle.ApplyEndpoint(bg, k8sClient, vcp, arcologyv1alpha1.APIEndpoint{Host: "127.0.0.1", Port: int32(apiPort)})).To(Succeed())
		r := &VirtualizedControlPlaneReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Clock: clocktesting.NewFakePassiveClock(time.Now())}
		_, err := r.Reconcile(bg, ctrl.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())

		dir := GinkgoT().TempDir()
		write := func(suffix, key, file string) string {
			s := &corev1.Secret{}
			Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: pki.SecretName(nn.Name, suffix)}, s)).To(Succeed())
			p := filepath.Join(dir, file)
			Expect(os.WriteFile(p, s.Data[key], 0o600)).To(Succeed())
			return p
		}
		ca := write(pki.SuffixCA, pki.CertKey, "ca.crt")
		proxyCA := write(pki.SuffixProxyCA, pki.CertKey, "front-proxy-ca.crt")
		saPub := write(pki.SuffixSA, pki.CertKey, "sa.pub")
		saKey := write(pki.SuffixSA, pki.PrivateKey, "sa.key")
		srvCrt := write(pki.SuffixAPIServer, pki.CertKey, "apiserver.crt")
		srvKey := write(pki.SuffixAPIServer, pki.PrivateKey, "apiserver.key")
		fpCrt := write(pki.SuffixFrontProxyClient, pki.CertKey, "front-proxy-client.crt")
		fpKey := write(pki.SuffixFrontProxyClient, pki.PrivateKey, "front-proxy-client.key")
		klCrt := write(pki.SuffixKubeletClient, pki.CertKey, "kubelet-client.crt")
		klKey := write(pki.SuffixKubeletClient, pki.PrivateKey, "kubelet-client.key")

		// 2. Start a real etcd and kube-apiserver with that PKI.
		etcdPort, peerPort := freePort(), freePort()
		start(filepath.Join(binDir, "etcd"), "--data-dir", filepath.Join(dir, "etcd"),
			"--listen-client-urls", fmt.Sprintf("http://127.0.0.1:%d", etcdPort),
			"--advertise-client-urls", fmt.Sprintf("http://127.0.0.1:%d", etcdPort),
			"--listen-peer-urls", fmt.Sprintf("http://127.0.0.1:%d", peerPort))
		start(filepath.Join(binDir, apiserverName),
			"--etcd-servers", fmt.Sprintf("http://127.0.0.1:%d", etcdPort),
			"--bind-address", "127.0.0.1", "--secure-port", fmt.Sprint(apiPort),
			"--tls-cert-file", srvCrt, "--tls-private-key-file", srvKey,
			"--client-ca-file", ca,
			"--service-account-key-file", saPub, "--service-account-signing-key-file", saKey,
			"--service-account-issuer", "https://kubernetes.default.svc", "--api-audiences", "https://kubernetes.default.svc",
			"--authorization-mode", "RBAC", "--service-cluster-ip-range", testServiceCIDR,
			"--requestheader-client-ca-file", proxyCA, "--requestheader-allowed-names", "front-proxy-client",
			"--requestheader-username-headers", "X-Remote-User", "--requestheader-group-headers", "X-Remote-Group",
			"--requestheader-extra-headers-prefix", "X-Remote-Extra-",
			"--proxy-client-cert-file", fpCrt, "--proxy-client-key-file", fpKey,
			"--kubelet-client-certificate", klCrt, "--kubelet-client-key", klKey)

		clientFor := func(suffix string) *kubernetes.Clientset {
			s := &corev1.Secret{}
			Expect(k8sClient.Get(bg, client.ObjectKey{Namespace: nn.Namespace, Name: pki.SecretName(nn.Name, suffix)}, s)).To(Succeed())
			rc, err := clientcmd.RESTConfigFromKubeConfig(s.Data[pki.KubeconfigKey])
			Expect(err).NotTo(HaveOccurred())
			rc.Host = fmt.Sprintf("https://127.0.0.1:%d", apiPort) // the controller-manager and scheduler kubeconfigs point at the pod-local port 6443
			rc.Timeout = 5 * time.Second
			cs, err := kubernetes.NewForConfig(rc)
			Expect(err).NotTo(HaveOccurred())
			return cs
		}

		// 3. The admin kubeconfig works: our serving certificate is trusted through our CA.
		admin := clientFor(pki.SuffixKubeconfig)
		Eventually(func() error {
			_, err := admin.CoreV1().Namespaces().Get(bg, "kube-system", metav1.GetOptions{})
			return err
		}, 90*time.Second, time.Second).Should(Succeed())

		// 4. The service-account keypair works: the API server signs and accepts a token.
		_, err = admin.CoreV1().ServiceAccounts("default").Create(bg, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "probe"}}, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())
		tok, err := admin.CoreV1().ServiceAccounts("default").CreateToken(bg, "probe", &authv1.TokenRequest{}, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())
		tokenClient, err := kubernetes.NewForConfig(&rest.Config{
			Host: fmt.Sprintf("https://127.0.0.1:%d", apiPort), BearerToken: tok.Status.Token,
			TLSClientConfig: rest.TLSClientConfig{CAFile: ca},
		})
		Expect(err).NotTo(HaveOccurred())
		// The token has no RBAC rights, so the request is Forbidden (authenticated, not Unauthorized),
		// and the error names the service account the signing key vouched for.
		_, err = tokenClient.CoreV1().Namespaces().List(bg, metav1.ListOptions{})
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "expected Forbidden, got %v", err)
		Expect(err.Error()).To(ContainSubstring("system:serviceaccount:default:probe"))

		// 5. The other kubeconfigs authenticate as their identities: the built-in ClusterRoles for
		// the scheduler and the controller-manager let them list nodes, and a namespace list is
		// denied by name, which shows who the API server thinks they are.
		for suffix, user := range map[string]string{
			pki.SuffixScheduler + "-kubeconfig":         "system:kube-scheduler",
			pki.SuffixControllerManager + "-kubeconfig": "system:kube-controller-manager",
		} {
			cs := clientFor(suffix)
			// The built-in RBAC objects appear a moment after the API server starts.
			Eventually(func() error {
				_, err := cs.CoreV1().Nodes().List(bg, metav1.ListOptions{})
				return err
			}, 60*time.Second, time.Second).Should(Succeed(), suffix)
			_, err := cs.CoreV1().Secrets("kube-system").List(bg, metav1.ListOptions{})
			if suffix == pki.SuffixScheduler+"-kubeconfig" {
				Expect(apierrors.IsForbidden(err)).To(BeTrue(), "%s: %v", suffix, err)
				Expect(err.Error()).To(ContainSubstring(user))
			}
		}

		// 6. Strangers are rejected: no client certificate, and a certificate from another CA.
		anon, err := kubernetes.NewForConfig(&rest.Config{Host: fmt.Sprintf("https://127.0.0.1:%d", apiPort),
			TLSClientConfig: rest.TLSClientConfig{CAFile: ca}, Timeout: 5 * time.Second})
		Expect(err).NotTo(HaveOccurred())
		_, err = anon.CoreV1().Namespaces().List(bg, metav1.ListOptions{})
		Expect(err).To(HaveOccurred(), "anonymous access must not list namespaces")
		other, err := pki.NewCA("kubernetes", time.Now(), time.Hour)
		Expect(err).NotTo(HaveOccurred())
		leaf, err := pki.IssueLeaf(other, pki.LeafSpec{CommonName: "kubernetes-admin", Organizations: []string{"system:masters"}}, time.Now(), time.Hour)
		Expect(err).NotTo(HaveOccurred())
		forged, err := kubernetes.NewForConfig(&rest.Config{Host: fmt.Sprintf("https://127.0.0.1:%d", apiPort),
			TLSClientConfig: rest.TLSClientConfig{CAFile: ca, CertData: leaf.CertPEM, KeyData: leaf.KeyPEM}, Timeout: 5 * time.Second})
		Expect(err).NotTo(HaveOccurred())
		_, err = forged.CoreV1().Namespaces().List(bg, metav1.ListOptions{})
		Expect(err).To(HaveOccurred(), "a certificate from another CA must be rejected")
	})
})
