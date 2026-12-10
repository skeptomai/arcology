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

package pki

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

// Cluster API contract constants for the Secrets. CAPI contract.
const (
	SecretType       = "cluster.x-k8s.io/secret"
	ClusterNameLabel = "cluster.x-k8s.io/cluster-name"
	KubeconfigKey    = "value"
	CertKey          = corev1.TLSCertKey
	PrivateKey       = corev1.TLSPrivateKeyKey
)

// Secret name suffixes. `<cluster>-ca`, `<cluster>-proxy`, `<cluster>-sa` and `<cluster>-kubeconfig`
// are the names Cluster API tooling expects; the rest are ours.
const (
	SuffixCA                = "ca"
	SuffixProxyCA           = "proxy"
	SuffixSA                = "sa"
	SuffixKubeconfig        = "kubeconfig"
	SuffixAPIServer         = "apiserver"
	SuffixKubeletClient     = "apiserver-kubelet-client"
	SuffixFrontProxyClient  = "front-proxy-client"
	SuffixControllerManager = "controller-manager"
	SuffixScheduler         = "scheduler"
	SuffixAdmin             = "admin"
)

// SecretName builds `<cluster>-<suffix>`.
func SecretName(cluster, suffix string) string { return cluster + "-" + suffix }

// Defaults used when spec.pki leaves the durations unset.
const (
	DefaultValidity     = 365 * 24 * time.Hour
	DefaultRotateBefore = 30 * 24 * time.Hour
)

// Durations resolves validity and rotate-before from the spec. rotate-before is clamped so a
// certificate keeps at least two minutes of life before it is due.
func Durations(p arcologyv1alpha1.PKISpec) (validity, before time.Duration) {
	validity, before = DefaultValidity, DefaultRotateBefore
	if p.CertificateValiditySeconds != nil {
		validity = time.Duration(*p.CertificateValiditySeconds) * time.Second
	}
	if p.RotateBeforeSeconds != nil {
		before = time.Duration(*p.RotateBeforeSeconds) * time.Second
	}
	// Never rotate "before" more than leaves two minutes of life, or every reconcile would reissue.
	if limit := validity - 2*time.Minute; before > limit {
		before = max(limit, 0)
	}
	return validity, before
}

// RootMaterialExporter is the hook M13 implements to copy root material (CAs, service-account
// keys) outside the management cluster. In M3 it is an interface only.
type RootMaterialExporter interface {
	Export(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, roots []*corev1.Secret) error
}

// NopExporter does nothing; it is the default until M13.
type NopExporter struct{}

// Export implements RootMaterialExporter.
func (NopExporter) Export(context.Context, *arcologyv1alpha1.VirtualizedControlPlane, []*corev1.Secret) error {
	return nil
}

// Problems the stage reports instead of fixing, because they need an operator.
var (
	ErrCAExpired = errors.New("a certificate authority is expired or not yet valid")
	ErrCAInvalid = errors.New("a certificate authority Secret cannot be parsed")
)

// Outcome is what the stage reports back to the reconciler.
type Outcome struct {
	// Earliest is the earliest NotAfter over every certificate the stage manages.
	Earliest time.Time
	// RotateAt is the earliest time a leaf becomes due for rotation; zero if none.
	RotateAt time.Time
	// Reissued names the Secrets (by suffix) that were created or replaced this pass.
	Reissued []string
}

// Stage is the PKI stage of the pipeline.
type Stage struct {
	Client   client.Client
	Scheme   *runtime.Scheme
	Exporter RootMaterialExporter
}

type leaf struct {
	suffix  string
	ca      string // suffix of the signing CA's Secret
	spec    LeafSpec
	serving bool
}

// Reconcile creates and maintains every Secret the PKI needs. It never touches a CA or the
// service-account key once they exist. cluster is the name used in Secret names (the owning
// Cluster's name, or the control plane's own).
func (s *Stage) Reconcile(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, cluster string,
	now time.Time) (Outcome, error) {
	var out Outcome
	validity, before := Durations(vcp.Spec.PKI)
	exp := s.Exporter
	if exp == nil {
		exp = NopExporter{}
	}

	cas := map[string]*KeyCert{}
	var roots []*corev1.Secret // the CAs and the service-account key: the material that cannot be regenerated
	for _, c := range []struct{ suffix, cn string }{{SuffixCA, "kubernetes"}, {SuffixProxyCA, "front-proxy-ca"}} {
		kc, sec, created, err := s.ensureCA(ctx, vcp, cluster, c.suffix, c.cn, now)
		if err != nil {
			return out, err
		}
		cas[c.suffix] = kc
		if created {
			out.Reissued = append(out.Reissued, c.suffix)
		}
		roots = append(roots, sec)
		out.track(kc.Cert, 0)
	}
	saSec, saCreated, err := s.ensureSA(ctx, vcp, cluster)
	if err != nil {
		return out, err
	}
	if saCreated {
		out.Reissued = append(out.Reissued, SuffixSA)
	}
	roots = append(roots, saSec)
	if err := s.exportRoots(ctx, vcp, exp, roots); err != nil {
		return out, fmt.Errorf("export root material: %w", err)
	}

	issued := map[string]*KeyCert{}
	for _, l := range leaves(vcp) {
		ca := cas[l.ca]
		kc, created, err := s.ensureLeaf(ctx, vcp, cluster, l, ca, now, validity, before)
		if err != nil {
			return out, err
		}
		issued[l.suffix] = kc
		if created {
			out.Reissued = append(out.Reissued, l.suffix)
		}
		out.track(kc.Cert, before)
	}

	// The admin kubeconfig points at the published endpoint. The controller-manager and scheduler talk to
	// the apiserver in their own pod (as kubeadm's static pods do), so during a rolling upgrade a new
	// controller-manager never talks to an older apiserver (version skew), and they do not depend on the endpoint.
	server := apiServerURL(vcp, cluster)
	local := "https://127.0.0.1:6443"
	for _, k := range []struct{ secret, leafSuffix, user, server string }{
		{SuffixKubeconfig, SuffixAdmin, "kubernetes-admin", server},
		{SuffixControllerManager + "-kubeconfig", SuffixControllerManager, "system:kube-controller-manager", local},
		{SuffixScheduler + "-kubeconfig", SuffixScheduler, "system:kube-scheduler", local},
	} {
		created, err := s.ensureKubeconfig(ctx, vcp, cluster, k.secret, k.server, k.user, cas[SuffixCA], issued[k.leafSuffix])
		if err != nil {
			return out, err
		}
		if created {
			out.Reissued = append(out.Reissued, k.secret)
		}
	}
	return out, nil
}

func (o *Outcome) track(c *x509.Certificate, before time.Duration) {
	if o.Earliest.IsZero() || c.NotAfter.Before(o.Earliest) {
		o.Earliest = c.NotAfter
	}
	if before > 0 {
		if t := RotationTime(c, before); o.RotateAt.IsZero() || t.Before(o.RotateAt) {
			o.RotateAt = t
		}
	}
}

func leaves(vcp *arcologyv1alpha1.VirtualizedControlPlane) []leaf {
	dns, ips := ServingSANs(vcp)
	m := []string{"system:masters"}
	return []leaf{
		{SuffixAPIServer, SuffixCA, LeafSpec{CommonName: "kube-apiserver", Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			DNSNames: dns, IPs: ips}, true},
		{SuffixKubeletClient, SuffixCA, LeafSpec{CommonName: "kube-apiserver-kubelet-client", Organizations: m,
			Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, false},
		{SuffixFrontProxyClient, SuffixProxyCA, LeafSpec{CommonName: "front-proxy-client",
			Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, false},
		{SuffixControllerManager, SuffixCA, LeafSpec{CommonName: "system:kube-controller-manager",
			Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, false},
		{SuffixScheduler, SuffixCA, LeafSpec{CommonName: "system:kube-scheduler",
			Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, false},
		{SuffixAdmin, SuffixCA, LeafSpec{CommonName: "kubernetes-admin", Organizations: m,
			Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, false},
	}
}

// ServingSANs returns the names and addresses the API server certificate must cover: the spec's
// dnsNames, the endpoint, the in-cluster service names, localhost, and the first address of the
// service CIDR (the tenant's `kubernetes` Service).
func ServingSANs(vcp *arcologyv1alpha1.VirtualizedControlPlane) (dns []string, ips []net.IP) {
	ns, name := vcp.Namespace, vcp.Name
	dnsSet := append([]string{"kubernetes", "kubernetes.default", "kubernetes.default.svc",
		"kubernetes.default.svc.cluster.local", "localhost",
		name + "." + ns + ".svc", name + "." + ns + ".svc.cluster.local"}, vcp.Spec.Network.DNSNames...)
	ipSet := []string{"127.0.0.1", "::1"}
	add := func(h string) {
		if h == "" {
			return
		}
		if ip := net.ParseIP(h); ip != nil {
			ipSet = append(ipSet, h)
		} else {
			dnsSet = append(dnsSet, h)
		}
	}
	add(vcp.Spec.Network.Address)
	add(vcp.Spec.ControlPlaneEndpoint.Host)
	if p, err := netip.ParsePrefix(vcp.Spec.Network.ServiceCIDR); err == nil {
		ipSet = append(ipSet, p.Masked().Addr().Next().String())
	}
	slices.Sort(dnsSet)
	dns = slices.Compact(dnsSet)
	slices.Sort(ipSet)
	for _, s := range slices.Compact(ipSet) {
		ips = append(ips, net.ParseIP(s))
	}
	return dns, ips
}

// apiServerURL is where kubeconfigs point: the published endpoint once it is known, otherwise the
// in-cluster service name. Kubeconfigs are regenerated when this changes.
func apiServerURL(vcp *arcologyv1alpha1.VirtualizedControlPlane, _ string) string {
	host, port := vcp.Spec.ControlPlaneEndpoint.Host, vcp.Spec.ControlPlaneEndpoint.Port
	if host == "" {
		host = vcp.Name + "." + vcp.Namespace + ".svc"
	}
	if port == 0 {
		port = 6443
	}
	return "https://" + net.JoinHostPort(host, strconv.Itoa(int(port)))
}

func (s *Stage) newSecret(vcp *arcologyv1alpha1.VirtualizedControlPlane, cluster, suffix string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: SecretName(cluster, suffix), Namespace: vcp.Namespace,
		Labels: map[string]string{ClusterNameLabel: cluster, "app.kubernetes.io/managed-by": "arcology"},
	}, Type: SecretType}
}

// write creates or updates a Secret so its data equals data, owned by the control plane.
func (s *Stage) write(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, sec *corev1.Secret,
	data map[string][]byte) error {
	existing := &corev1.Secret{}
	err := s.Client.Get(ctx, client.ObjectKeyFromObject(sec), existing)
	switch {
	case apierrors.IsNotFound(err):
		sec.Data = data
		if err := controllerutil.SetControllerReference(vcp, sec, s.Scheme); err != nil {
			return err
		}
		return s.Client.Create(ctx, sec)
	case err != nil:
		return err
	}
	existing.Data = data
	existing.Type = SecretType // immutable; a mismatching existing type surfaces as an update error
	for k, v := range sec.Labels {
		if existing.Labels == nil {
			existing.Labels = map[string]string{}
		}
		existing.Labels[k] = v
	}
	if err := controllerutil.SetControllerReference(vcp, existing, s.Scheme); err != nil {
		return err
	}
	return s.Client.Update(ctx, existing)
}

func (s *Stage) get(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, cluster, suffix string) (*corev1.Secret, error) {
	sec := &corev1.Secret{}
	err := s.Client.Get(ctx, client.ObjectKey{Namespace: vcp.Namespace, Name: SecretName(cluster, suffix)}, sec)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	return sec, err
}

// AnnotationExported marks a root Secret whose copy outside the cluster has been written. A root Secret without it is exported, so
// material created while the exporter was down or not yet configured is backed up as soon as it works (a backfill), and a failed export is retried.
const AnnotationExported = "arcology.skeptomai.com/root-material-exported"

func (s *Stage) exportRoots(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, exp RootMaterialExporter, roots []*corev1.Secret) error {
	if _, nop := exp.(NopExporter); nop {
		return nil
	}
	var pending []*corev1.Secret
	for _, sec := range roots {
		if sec != nil && sec.Annotations[AnnotationExported] == "" {
			pending = append(pending, sec)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	if err := exp.Export(ctx, vcp, pending); err != nil {
		return err
	}
	stamp := time.Now().UTC().Format(time.RFC3339)
	for _, sec := range pending {
		orig := sec.DeepCopy()
		if sec.Annotations == nil {
			sec.Annotations = map[string]string{}
		}
		sec.Annotations[AnnotationExported] = stamp
		if err := s.Client.Patch(ctx, sec, client.MergeFrom(orig)); err != nil {
			return fmt.Errorf("mark %s exported: %w", sec.Name, err)
		}
	}
	return nil
}

func (s *Stage) ensureCA(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, cluster, suffix, cn string,
	now time.Time) (*KeyCert, *corev1.Secret, bool, error) {
	sec, err := s.get(ctx, vcp, cluster, suffix)
	if err != nil {
		return nil, nil, false, err
	}
	if sec != nil {
		kc, perr := ParseKeyCert(sec.Data[CertKey], sec.Data[PrivateKey])
		if perr != nil {
			return nil, nil, false, fmt.Errorf("%w: %s: %v", ErrCAInvalid, sec.Name, perr)
		}
		if Expired(kc.Cert, now) {
			return nil, nil, false, fmt.Errorf("%w: %s", ErrCAExpired, sec.Name)
		}
		return kc, sec, false, nil
	}
	kc, err := NewCA(cn, now, CAValidity)
	if err != nil {
		return nil, nil, false, err
	}
	sec = s.newSecret(vcp, cluster, suffix)
	if err := s.write(ctx, vcp, sec, map[string][]byte{CertKey: kc.CertPEM, PrivateKey: kc.KeyPEM}); err != nil {
		return nil, nil, false, err
	}
	return kc, sec, true, nil
}

func (s *Stage) ensureSA(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, cluster string) (*corev1.Secret, bool, error) {
	sec, err := s.get(ctx, vcp, cluster, SuffixSA)
	if err != nil {
		return nil, false, err
	}
	if sec != nil && len(sec.Data[CertKey]) > 0 && len(sec.Data[PrivateKey]) > 0 {
		return sec, false, nil // never rotated automatically
	}
	priv, pub, err := NewServiceAccountKey()
	if err != nil {
		return nil, false, err
	}
	n := s.newSecret(vcp, cluster, SuffixSA)
	// CAPI convention for <cluster>-sa: tls.crt holds the public key, tls.key the private key.
	err = s.write(ctx, vcp, n, map[string][]byte{CertKey: pub, PrivateKey: priv})
	return n, true, err
}

// leafNeedsReissue says why a stored leaf must be replaced, or "" if it is fine.
func leafNeedsReissue(kc *KeyCert, l leaf, ca *KeyCert, now time.Time, before time.Duration) string {
	switch {
	case kc.Cert.CheckSignatureFrom(ca.Cert) != nil:
		return "signed by a different CA"
	case RotationDue(kc.Cert, now, before):
		return "due for rotation"
	case kc.Cert.Subject.CommonName != l.spec.CommonName:
		return "subject changed"
	case l.serving && !sansMatch(kc.Cert, l.spec):
		return "subject alternative names changed"
	}
	return ""
}

func sansMatch(c *x509.Certificate, want LeafSpec) bool {
	got := slices.Clone(c.DNSNames)
	slices.Sort(got)
	w := slices.Clone(want.DNSNames)
	slices.Sort(w)
	if !slices.Equal(got, w) || len(c.IPAddresses) != len(want.IPs) {
		return false
	}
	for _, ip := range want.IPs {
		if !slices.ContainsFunc(c.IPAddresses, ip.Equal) {
			return false
		}
	}
	return true
}

func (s *Stage) ensureLeaf(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, cluster string, l leaf,
	ca *KeyCert, now time.Time, validity, before time.Duration) (*KeyCert, bool, error) {
	sec, err := s.get(ctx, vcp, cluster, l.suffix)
	if err != nil {
		return nil, false, err
	}
	if sec != nil {
		if kc, perr := ParseKeyCert(sec.Data[CertKey], sec.Data[PrivateKey]); perr == nil &&
			leafNeedsReissue(kc, l, ca, now, before) == "" {
			return kc, false, nil
		}
	}
	kc, err := IssueLeaf(ca, l.spec, now, validity)
	if err != nil {
		return nil, false, err
	}
	n := s.newSecret(vcp, cluster, l.suffix)
	err = s.write(ctx, vcp, n, map[string][]byte{CertKey: kc.CertPEM, PrivateKey: kc.KeyPEM})
	return kc, true, err
}

func (s *Stage) ensureKubeconfig(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, cluster, secretSuffix,
	server, user string, ca, cert *KeyCert) (bool, error) {
	sec, err := s.get(ctx, vcp, cluster, secretSuffix)
	if err != nil {
		return false, err
	}
	if sec != nil {
		cur := sec.Data[KubeconfigKey]
		if KubeconfigServer(cur) == server && SameCert(KubeconfigClientCert(cur), cert.CertPEM) &&
			SameCert(KubeconfigCA(cur), ca.CertPEM) {
			return false, nil
		}
	}
	data, err := BuildKubeconfig(cluster, server, user, ca.CertPEM, cert.CertPEM, cert.KeyPEM)
	if err != nil {
		return false, err
	}
	n := s.newSecret(vcp, cluster, secretSuffix)
	err = s.write(ctx, vcp, n, map[string][]byte{KubeconfigKey: data})
	return true, err
}
