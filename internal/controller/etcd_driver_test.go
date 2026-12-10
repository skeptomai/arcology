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
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	clientv3 "go.etcd.io/etcd/client/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/datastore"
	etcddriver "github.com/skeptomai/arcology/internal/datastore/etcd"
	"github.com/skeptomai/arcology/internal/pki"
)

// poolFixture is a real single-member, TLS-authenticated etcd with auth enabled, plus a pool object
// and credentials Secret pointing at it, as an operator would set one up.
type poolFixture struct {
	pool   *arcologyv1alpha1.VirtualizedControlPlaneDataStore
	driver *etcddriver.Driver
	admin  *clientv3.Client
	ca     *pki.KeyCert
}

func newPoolFixture(name string, extraEtcdArgs ...string) *poolFixture {
	bg := context.Background()
	binDir := getFirstFoundEnvTestBinaryDir()
	Expect(binDir).NotTo(BeEmpty(), "run make setup-envtest first")
	dir := GinkgoT().TempDir()
	now := time.Now()

	ca, err := pki.NewCA("pool-ca", now, time.Hour)
	Expect(err).NotTo(HaveOccurred())
	srv, err := pki.IssueLeaf(ca, pki.LeafSpec{CommonName: "etcd", DNSNames: []string{"localhost"}, IPs: nil,
		Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}, now, time.Hour)
	Expect(err).NotTo(HaveOccurred())
	srvWithIP, err := reissueWithLoopback(ca, srv, now)
	Expect(err).NotTo(HaveOccurred())
	root, err := pki.IssueLeaf(ca, pki.LeafSpec{CommonName: "root", Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, now, time.Hour)
	Expect(err).NotTo(HaveOccurred())

	write := func(file string, data []byte) string {
		p := filepath.Join(dir, file)
		Expect(os.WriteFile(p, data, 0o600)).To(Succeed())
		return p
	}
	caFile := write("ca.crt", ca.CertPEM)
	crt, key := write("srv.crt", srvWithIP.CertPEM), write("srv.key", srvWithIP.KeyPEM)
	port, peer := freePort(), freePort()
	url := fmt.Sprintf("https://127.0.0.1:%d", port)
	args := make([]string, 0, 15+len(extraEtcdArgs))
	args = append(args, "--data-dir", filepath.Join(dir, "data"),
		"--listen-client-urls", url, "--advertise-client-urls", url,
		"--listen-peer-urls", fmt.Sprintf("http://127.0.0.1:%d", peer),
		"--client-cert-auth", "--trusted-ca-file", caFile, "--cert-file", crt, "--key-file", key)
	start(filepath.Join(binDir, "etcd"), append(args, extraEtcdArgs...)...)

	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	rootPair, err := tls.X509KeyPair(root.CertPEM, root.KeyPEM)
	Expect(err).NotTo(HaveOccurred())
	cli, err := clientv3.New(clientv3.Config{Endpoints: []string{url}, DialTimeout: 5 * time.Second,
		TLS: &tls.Config{Certificates: []tls.Certificate{rootPair}, RootCAs: roots, MinVersion: tls.VersionTLS12}})
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = cli.Close() })
	Eventually(func() error {
		_, err := cli.Status(bg, url)
		return err
	}, 30*time.Second, 250*time.Millisecond).Should(Succeed())

	// Operator bootstrap: the root user and role, then authentication on.
	_, err = cli.UserAddWithOptions(bg, "root", "", &clientv3.UserAddOptions{NoPassword: true})
	Expect(err).NotTo(HaveOccurred())
	_, err = cli.RoleAdd(bg, "root")
	Expect(err).NotTo(HaveOccurred())
	_, err = cli.UserGrantRole(bg, "root", "root")
	Expect(err).NotTo(HaveOccurred())
	_, err = cli.AuthEnable(bg)
	Expect(err).NotTo(HaveOccurred())

	credsName := name + "-creds"
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: credsName, Namespace: testNamespace},
		Data: map[string][]byte{etcddriver.KeyCA: ca.CertPEM, etcddriver.KeyCAKey: ca.KeyPEM,
			etcddriver.KeyRootCrt: root.CertPEM, etcddriver.KeyRootKey: root.KeyPEM}}
	Expect(k8sClient.Create(bg, sec)).To(Succeed())
	DeferCleanup(func() { _ = k8sClient.Delete(bg, sec) })
	pool := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: arcologyv1alpha1.VirtualizedControlPlaneDataStoreSpec{Type: arcologyv1alpha1.DataStoreTypeEtcd, MaxTenants: 50,
			Endpoints: []string{url}, CredentialsSecretRef: &corev1.SecretReference{Name: credsName, Namespace: testNamespace}}}
	Expect(k8sClient.Create(bg, pool)).To(Succeed())
	DeferCleanup(func() { _ = k8sClient.Delete(bg, pool) })

	return &poolFixture{pool: pool, ca: ca, admin: cli,
		driver: &etcddriver.Driver{Client: k8sClient, Scheme: k8sClient.Scheme(), Backups: &datastore.MemoryBackupStore{}}}
}

// reissueWithLoopback issues a server certificate that also covers 127.0.0.1.
func reissueWithLoopback(ca, _ *pki.KeyCert, now time.Time) (*pki.KeyCert, error) {
	return pki.IssueLeaf(ca, pki.LeafSpec{CommonName: "etcd", DNSNames: []string{"localhost"}, IPs: pki.Loopback(),
		Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}, now, time.Hour)
}

func (f *poolFixture) vcp(name string) *arcologyv1alpha1.VirtualizedControlPlane {
	v := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{Version: testVersion,
			Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendPlain},
			DataStoreRef:   arcologyv1alpha1.DataStoreRef{Name: f.pool.Name},
			Network:        arcologyv1alpha1.NetworkSpec{PodCIDR: testPodCIDR, ServiceCIDR: testServiceCIDR}}}
	Expect(k8sClient.Create(context.Background(), v)).To(Succeed())
	DeferCleanup(func() { _ = k8sClient.Delete(context.Background(), v) })
	return v
}

// tenant opens an etcd client with the tenant's own certificate from its credentials Secret.
func (f *poolFixture) tenant(v *arcologyv1alpha1.VirtualizedControlPlane) *clientv3.Client {
	s := &corev1.Secret{}
	Expect(k8sClient.Get(context.Background(), client.ObjectKey{Namespace: v.Namespace, Name: etcddriver.CredentialsSecretName(v)}, s)).To(Succeed())
	pair, err := tls.X509KeyPair(s.Data[corev1.TLSCertKey], s.Data[corev1.TLSPrivateKeyKey])
	Expect(err).NotTo(HaveOccurred())
	roots := x509.NewCertPool()
	Expect(roots.AppendCertsFromPEM(s.Data[etcddriver.KeyCA])).To(BeTrue())
	cli, err := clientv3.New(clientv3.Config{Endpoints: f.pool.Spec.Endpoints, DialTimeout: 5 * time.Second,
		TLS: &tls.Config{Certificates: []tls.Certificate{pair}, RootCAs: roots, MinVersion: tls.VersionTLS12}})
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = cli.Close() })
	return cli
}

func denied(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "permission denied") || strings.Contains(err.Error(), "authentication failed") ||
		strings.Contains(err.Error(), "invalid auth"))
}

// L3 for milestone M4: the experiment 37 isolation matrix, run through the driver against a real etcd.
var _ = Describe("Etcd driver against a real etcd (M4, L3)", Label("integration"), func() {
	bg := context.Background()
	opCtx := func() context.Context {
		c, cancel := context.WithTimeout(bg, 10*time.Second)
		DeferCleanup(cancel)
		return c
	}

	It("isolates tenants: cross-tenant read, write, list and watch are denied, admin operations are denied", func() {
		f := newPoolFixture("l3-matrix")
		a, b := f.vcp("l3-a"), f.vcp("l3-b")
		_, err := f.driver.Bind(bg, f.pool, a)
		Expect(err).NotTo(HaveOccurred())
		_, err = f.driver.Bind(bg, f.pool, b)
		Expect(err).NotTo(HaveOccurred())
		ca, cb := f.tenant(a), f.tenant(b)
		pa, pb := etcddriver.TenantPrefix(a)+"/", etcddriver.TenantPrefix(b)+"/"

		// Own prefix works.
		_, err = ca.Put(opCtx(), pa+"k", "a-secret")
		Expect(err).NotTo(HaveOccurred())
		got, err := ca.Get(opCtx(), pa+"k")
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Kvs).To(HaveLen(1))
		_, err = cb.Put(opCtx(), pb+"k", "b-secret")
		Expect(err).NotTo(HaveOccurred())

		// Cross-tenant read, write, delete, list, whole-keyspace read, watch.
		_, err = ca.Get(opCtx(), pb+"k")
		Expect(denied(err)).To(BeTrue(), "cross-tenant read: %v", err)
		_, err = ca.Put(opCtx(), pb+"k", "x")
		Expect(denied(err)).To(BeTrue(), "cross-tenant write: %v", err)
		_, err = ca.Delete(opCtx(), pb+"k")
		Expect(denied(err)).To(BeTrue(), "cross-tenant delete: %v", err)
		_, err = ca.Get(opCtx(), pb, clientv3.WithPrefix())
		Expect(denied(err)).To(BeTrue(), "cross-tenant list: %v", err)
		_, err = ca.Get(opCtx(), "", clientv3.WithPrefix())
		Expect(denied(err)).To(BeTrue(), "whole-keyspace read: %v", err)
		_, err = ca.Get(opCtx(), "\x00", clientv3.WithFromKey())
		Expect(denied(err)).To(BeTrue(), "from-key read: %v", err)
		wctx, cancel := context.WithTimeout(bg, 5*time.Second)
		defer cancel()
		var werr error
		for resp := range ca.Watch(wctx, pb, clientv3.WithPrefix()) {
			if werr = resp.Err(); werr != nil {
				break
			}
		}
		Expect(denied(werr)).To(BeTrue(), "cross-tenant watch: %v", werr)
		// B's data is intact.
		bk, err := f.admin.Get(opCtx(), pb+"k")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(bk.Kvs[0].Value)).To(Equal("b-secret"))

		// Admin operations are denied to tenants.
		_, err = ca.UserList(opCtx())
		Expect(denied(err)).To(BeTrue(), "user list: %v", err)
		_, err = ca.AuthDisable(opCtx())
		Expect(denied(err)).To(BeTrue(), "auth disable: %v", err)
		_, err = ca.Defragment(opCtx(), f.pool.Spec.Endpoints[0])
		Expect(denied(err)).To(BeTrue(), "defragment: %v", err)
		_, err = ca.RoleGrantPermission(opCtx(), etcddriver.TenantName(a), "", "\x00", clientv3.PermissionType(clientv3.PermReadWrite))
		Expect(denied(err)).To(BeTrue(), "self-granting permissions: %v", err)
		snap, err := ca.Snapshot(opCtx())
		if err == nil {
			buf := make([]byte, 1)
			_, err = snap.Read(buf)
			_ = snap.Close()
		}
		Expect(denied(err)).To(BeTrue(), "snapshot: %v", err)

		// Leases that hold another tenant's key are protected.
		lease, err := cb.Grant(opCtx(), 600)
		Expect(err).NotTo(HaveOccurred())
		_, err = cb.Put(opCtx(), pb+"leased", "v", clientv3.WithLease(lease.ID))
		Expect(err).NotTo(HaveOccurred())
		_, err = ca.Revoke(opCtx(), lease.ID)
		Expect(denied(err)).To(BeTrue(), "revoking another tenant's leased lease: %v", err)
		_, err = ca.KeepAliveOnce(opCtx(), lease.ID)
		Expect(err).To(HaveOccurred(), "keeping another tenant's lease alive")
		_, err = ca.Leases(opCtx())
		Expect(denied(err)).To(BeTrue(), "listing leases: %v", err)
	})

	It("makes Bind idempotent and safe under concurrency, and repairs a deleted credentials Secret", func() {
		f := newPoolFixture("l3-bind")
		v := f.vcp("l3-idem")
		first, err := f.driver.Bind(bg, f.pool, v)
		Expect(err).NotTo(HaveOccurred())
		key := client.ObjectKey{Namespace: v.Namespace, Name: first.SecretName}
		s1 := &corev1.Secret{}
		Expect(k8sClient.Get(bg, key, s1)).To(Succeed())
		second, err := f.driver.Bind(bg, f.pool, v)
		Expect(err).NotTo(HaveOccurred())
		s2 := &corev1.Secret{}
		Expect(k8sClient.Get(bg, key, s2)).To(Succeed())
		Expect(s2.ResourceVersion).To(Equal(s1.ResourceVersion), "an idempotent Bind rewrites nothing")
		Expect(second.Prefix).To(Equal(first.Prefix))
		users, err := f.admin.UserList(bg)
		Expect(err).NotTo(HaveOccurred())
		count := 0
		for _, u := range users.Users {
			if u == etcddriver.TenantName(v) {
				count++
			}
		}
		Expect(count).To(Equal(1))

		// Concurrent: the same control plane eight times, and eight different ones at once.
		var wg sync.WaitGroup
		errs := make(chan error, 16)
		for range 8 {
			wg.Go(func() { _, e := f.driver.Bind(bg, f.pool, v); errs <- e })
		}
		for i := range 8 {
			other := f.vcp(fmt.Sprintf("l3-conc-%d", i))
			wg.Go(func() { _, e := f.driver.Bind(bg, f.pool, other); errs <- e })
		}
		wg.Wait()
		close(errs)
		for e := range errs {
			Expect(e).NotTo(HaveOccurred())
		}

		// A deleted Secret is reissued and works.
		Expect(k8sClient.Delete(bg, s2)).To(Succeed())
		_, err = f.driver.Bind(bg, f.pool, v)
		Expect(err).NotTo(HaveOccurred())
		_, err = f.tenant(v).Put(opCtx(), etcddriver.TenantPrefix(v)+"/after", "ok")
		Expect(err).NotTo(HaveOccurred())
	})

	It("releases with Retain (data kept, access revoked) and with Delete (data removed)", func() {
		f := newPoolFixture("l3-release")
		keep, drop := f.vcp("l3-keep"), f.vcp("l3-drop")
		for _, v := range []*arcologyv1alpha1.VirtualizedControlPlane{keep, drop} {
			_, err := f.driver.Bind(bg, f.pool, v)
			Expect(err).NotTo(HaveOccurred())
			_, err = f.tenant(v).Put(opCtx(), etcddriver.TenantPrefix(v)+"/k", "v")
			Expect(err).NotTo(HaveOccurred())
		}
		keepClient, dropClient := f.tenant(keep), f.tenant(drop)

		Expect(f.driver.Release(bg, f.pool, keep, "Retain")).To(Succeed())
		Expect(f.driver.Release(bg, f.pool, drop, "Delete")).To(Succeed())
		Expect(f.driver.Release(bg, f.pool, keep, "Retain")).To(Succeed(), "Release is idempotent")

		kv, err := f.admin.Get(opCtx(), etcddriver.TenantPrefix(keep)+"/k")
		Expect(err).NotTo(HaveOccurred())
		Expect(kv.Kvs).To(HaveLen(1), "Retain keeps the data")
		dv, err := f.admin.Get(opCtx(), etcddriver.TenantPrefix(drop)+"/", clientv3.WithPrefix())
		Expect(err).NotTo(HaveOccurred())
		Expect(dv.Kvs).To(BeEmpty(), "Delete removes the data")

		// Credentials are revoked: the certificates they issued no longer work.
		_, err = keepClient.Get(opCtx(), etcddriver.TenantPrefix(keep)+"/k")
		Expect(err).To(HaveOccurred(), "revoked credentials must not read")
		_, err = dropClient.Put(opCtx(), etcddriver.TenantPrefix(drop)+"/k", "v")
		Expect(err).To(HaveOccurred(), "revoked credentials must not write")
		sec := &corev1.Secret{}
		Expect(client.IgnoreNotFound(k8sClient.Get(bg, client.ObjectKey{Namespace: keep.Namespace, Name: etcddriver.CredentialsSecretName(keep)}, sec))).To(Succeed())
		Expect(sec.Name).To(BeEmpty(), "the credentials Secret is removed")
	})

	It("backs up and restores one tenant without touching its neighbour", func() {
		f := newPoolFixture("l3-backup")
		a, b := f.vcp("l3-bk-a"), f.vcp("l3-bk-b")
		for _, v := range []*arcologyv1alpha1.VirtualizedControlPlane{a, b} {
			_, err := f.driver.Bind(bg, f.pool, v)
			Expect(err).NotTo(HaveOccurred())
		}
		ca, cb := f.tenant(a), f.tenant(b)
		pa, pb := etcddriver.TenantPrefix(a)+"/", etcddriver.TenantPrefix(b)+"/"
		want := map[string]string{}
		for i := range 250 { // more than one page and more than one transaction batch
			k, v := fmt.Sprintf("%sobj/%03d", pa, i), fmt.Sprintf("value-%d", i)
			_, err := ca.Put(opCtx(), k, v)
			Expect(err).NotTo(HaveOccurred())
			want[k] = v
		}
		_, err := cb.Put(opCtx(), pb+"keep", "neighbour")
		Expect(err).NotTo(HaveOccurred())

		ref, err := f.driver.Backup(bg, f.pool, a)
		Expect(err).NotTo(HaveOccurred())

		// Damage tenant A: delete half, change a key, add a stray.
		for i := 0; i < 250; i += 2 {
			_, err := ca.Delete(opCtx(), fmt.Sprintf("%sobj/%03d", pa, i))
			Expect(err).NotTo(HaveOccurred())
		}
		_, err = ca.Put(opCtx(), pa+"obj/001", "corrupted")
		Expect(err).NotTo(HaveOccurred())
		_, err = ca.Put(opCtx(), pa+"stray", "x")
		Expect(err).NotTo(HaveOccurred())

		Expect(f.driver.Restore(bg, f.pool, a, ref)).To(Succeed())
		got, err := f.admin.Get(opCtx(), pa, clientv3.WithPrefix())
		Expect(err).NotTo(HaveOccurred())
		have := map[string]string{}
		for _, kv := range got.Kvs {
			have[string(kv.Key)] = string(kv.Value)
		}
		Expect(have).To(Equal(want), "the tenant's range is exactly the backup")
		nb, err := cb.Get(opCtx(), pb+"keep")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(nb.Kvs[0].Value)).To(Equal("neighbour"), "the neighbour is untouched")

		// A backup of one tenant cannot be restored into another.
		Expect(f.driver.Restore(bg, f.pool, b, ref)).NotTo(Succeed())
	})

	It("reports health and maintains the pool (compact and defragment) under data", func() {
		f := newPoolFixture("l3-health")
		a := f.vcp("l3-h-a")
		_, err := f.driver.Bind(bg, f.pool, a)
		Expect(err).NotTo(HaveOccurred())
		ca := f.tenant(a)
		for i := range 200 {
			_, err := ca.Put(opCtx(), fmt.Sprintf("%sk", etcddriver.TenantPrefix(a)+"/"), strings.Repeat("x", 2000+i))
			Expect(err).NotTo(HaveOccurred())
		}
		h, err := f.driver.Health(bg, f.pool)
		Expect(err).NotTo(HaveOccurred())
		Expect(h.Healthy).To(BeTrue(), h.Message)
		Expect(h.SizeBytes).To(BeNumerically(">", 0))
		Expect(h.Tenants).To(Equal(1))
		Expect(h.Alarms).To(BeEmpty())

		rep, err := f.driver.Maintain(bg, f.pool)
		Expect(err).NotTo(HaveOccurred())
		Expect(rep.DefragDurations).To(HaveLen(1))
		after, err := ca.Get(opCtx(), etcddriver.TenantPrefix(a)+"/k")
		Expect(err).NotTo(HaveOccurred())
		Expect(after.Kvs).To(HaveLen(1), "tenant data survives maintenance")
	})

	It("records, without asserting, the pool-wide blast radius when one tenant fills the quota", func() {
		f := newPoolFixture("l3-quota", "--quota-backend-bytes", fmt.Sprint(8<<20))
		a, b := f.vcp("l3-q-a"), f.vcp("l3-q-b")
		for _, v := range []*arcologyv1alpha1.VirtualizedControlPlane{a, b} {
			_, err := f.driver.Bind(bg, f.pool, v)
			Expect(err).NotTo(HaveOccurred())
		}
		ca, cb := f.tenant(a), f.tenant(b)
		_, err := cb.Put(opCtx(), etcddriver.TenantPrefix(b)+"/before", "ok")
		Expect(err).NotTo(HaveOccurred())

		blob := strings.Repeat("z", 512<<10)
		var fillErr error
		writes := 0
		for i := range 100 {
			_, fillErr = ca.Put(opCtx(), fmt.Sprintf("%s/fill/%03d", etcddriver.TenantPrefix(a), i), blob)
			if fillErr != nil {
				break
			}
			writes++
		}
		_, neighbourErr := cb.Put(opCtx(), etcddriver.TenantPrefix(b)+"/after", "blocked?")
		_, neighbourReadErr := cb.Get(opCtx(), etcddriver.TenantPrefix(b)+"/before")
		h, herr := f.driver.Health(bg, f.pool)

		AddReportEntry("quota blast radius", fmt.Sprintf(
			"tenant A wrote %d x 512 KiB before: %v; tenant B write afterwards: %v; tenant B read afterwards: %v; pool health: healthy=%v alarms=%v err=%v",
			writes, fillErr, neighbourErr, neighbourReadErr, h.Healthy, h.Alarms, herr))
		// Only the driver's own reporting is asserted: it must surface the alarm.
		Expect(herr).NotTo(HaveOccurred())
		if fillErr != nil {
			Expect(h.Healthy).To(BeFalse(), "a NOSPACE alarm makes the pool unhealthy so the pool controller stops binding to it")
			Expect(h.Alarms).NotTo(BeEmpty())
		}
	})
})
