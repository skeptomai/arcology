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
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"slices"
	"testing"
	"time"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

const testAdminCN = "kubernetes-admin"

var t0 = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

func mustCA(t *testing.T) *KeyCert {
	t.Helper()
	ca, err := NewCA("kubernetes", t0, CAValidity)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func TestCAContents(t *testing.T) {
	ca := mustCA(t)
	c := ca.Cert
	if !c.IsCA || !c.BasicConstraintsValid || c.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Fatalf("not a usable CA: %+v", c)
	}
	if c.Subject.CommonName != "kubernetes" {
		t.Fatalf("subject %q", c.Subject.CommonName)
	}
	if !c.NotBefore.Before(t0) || !c.NotAfter.Equal(t0.Add(CAValidity)) {
		t.Fatalf("validity %v to %v", c.NotBefore, c.NotAfter)
	}
	// Round trip through PEM.
	if _, err := ParseKeyCert(ca.CertPEM, ca.KeyPEM); err != nil {
		t.Fatal(err)
	}
}

func TestLeafContents(t *testing.T) {
	ca := mustCA(t)
	spec := LeafSpec{CommonName: testAdminCN, Organizations: []string{"system:masters"},
		Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, DNSNames: []string{"a.example"}, IPs: []net.IP{net.ParseIP("10.0.0.1")}}
	l, err := IssueLeaf(ca, spec, t0, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c := l.Cert
	if c.Subject.CommonName != testAdminCN || len(c.Subject.Organization) != 1 || c.Subject.Organization[0] != "system:masters" {
		t.Fatalf("subject %v", c.Subject)
	}
	if c.IsCA || len(c.ExtKeyUsage) != 1 || c.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Fatalf("usages %v isCA=%v", c.ExtKeyUsage, c.IsCA)
	}
	if c.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		t.Fatal("no digital signature")
	}
	if len(c.DNSNames) != 1 || len(c.IPAddresses) != 1 {
		t.Fatalf("SANs %v %v", c.DNSNames, c.IPAddresses)
	}
	if !c.NotAfter.Equal(t0.Add(24 * time.Hour)) {
		t.Fatalf("NotAfter %v", c.NotAfter)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	if _, err := c.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: t0.Add(time.Hour), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatalf("does not verify against its CA: %v", err)
	}
}

func TestServingSANsCoverEndpointAndInClusterNames(t *testing.T) {
	vcp := &arcologyv1alpha1.VirtualizedControlPlane{}
	vcp.Name, vcp.Namespace = "tenant-a", "tenants"
	vcp.Spec.Network.ServiceCIDR = "10.96.0.0/12"
	vcp.Spec.Network.DNSNames = []string{"api.example.com"}
	vcp.Spec.Network.Address = "198.51.100.241"
	vcp.Spec.ControlPlaneEndpoint.Host = "k8s.example.com"
	dns, ips := ServingSANs(vcp)
	for _, want := range []string{"kubernetes.default.svc", "tenant-a.tenants.svc", "api.example.com", "k8s.example.com", "localhost"} {
		if !contains(dns, want) {
			t.Errorf("missing DNS SAN %q in %v", want, dns)
		}
	}
	for _, want := range []string{"10.96.0.1", "198.51.100.241", "127.0.0.1"} {
		if !containsIP(ips, want) {
			t.Errorf("missing IP SAN %q in %v", want, ips)
		}
	}
}

func contains(s []string, v string) bool { return slices.Contains(s, v) }

func containsIP(s []net.IP, v string) bool {
	for _, x := range s {
		if x.Equal(net.ParseIP(v)) {
			return true
		}
	}
	return false
}

func TestRotationTimingWithFakeClock(t *testing.T) {
	ca := mustCA(t)
	l, _ := IssueLeaf(ca, LeafSpec{CommonName: "x"}, t0, 10*24*time.Hour)
	before := 3 * 24 * time.Hour
	for _, tc := range []struct {
		at   time.Duration
		want bool
	}{
		{0, false}, {6 * 24 * time.Hour, false}, {7*24*time.Hour - time.Second, false},
		{7 * 24 * time.Hour, true}, {9 * 24 * time.Hour, true}, {11 * 24 * time.Hour, true},
	} {
		if got := RotationDue(l.Cert, t0.Add(tc.at), before); got != tc.want {
			t.Errorf("at +%v: due=%v want %v", tc.at, got, tc.want)
		}
	}
	if !Expired(l.Cert, t0.Add(10*24*time.Hour)) || Expired(l.Cert, t0.Add(10*24*time.Hour-time.Second)) {
		t.Error("expiry boundary wrong")
	}
	if !RotationTime(l.Cert, before).Equal(t0.Add(7 * 24 * time.Hour)) {
		t.Error("rotation time wrong")
	}
}

func TestDurationsClampRotateBefore(t *testing.T) {
	v, b := Durations(arcologyv1alpha1.PKISpec{})
	if v != DefaultValidity || b != DefaultRotateBefore {
		t.Fatalf("defaults %v %v", v, b)
	}
	secs, rot := int32(3600), int32(3590)
	v, b = Durations(arcologyv1alpha1.PKISpec{CertificateValiditySeconds: &secs, RotateBeforeSeconds: &rot})
	if v != time.Hour || b != time.Hour-2*time.Minute {
		t.Fatalf("clamp: %v %v", v, b)
	}
}

func TestServiceAccountKeypairMatches(t *testing.T) {
	priv, pub, err := NewServiceAccountKey()
	if err != nil || len(priv) == 0 || len(pub) == 0 {
		t.Fatalf("err=%v", err)
	}
	if string(priv) == string(pub) {
		t.Fatal("private and public key are the same")
	}
}

func TestKubeconfigRoundTrip(t *testing.T) {
	ca := mustCA(t)
	l, _ := IssueLeaf(ca, LeafSpec{CommonName: testAdminCN}, t0, time.Hour)
	data, err := BuildKubeconfig("c", "https://x:6443", testAdminCN, ca.CertPEM, l.CertPEM, l.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	if KubeconfigServer(data) != "https://x:6443" || !SameCert(KubeconfigClientCert(data), l.CertPEM) || !SameCert(KubeconfigCA(data), ca.CertPEM) {
		t.Fatal("kubeconfig contents do not round trip")
	}
}

func TestLeafReissueDecisions(t *testing.T) {
	ca := mustCA(t)
	other := mustCA(t)
	spec := LeafSpec{CommonName: "kube-apiserver", DNSNames: []string{"a"}}
	l := leaf{suffix: "apiserver", ca: SuffixCA, spec: spec, serving: true}
	fresh, _ := IssueLeaf(ca, spec, t0, 100*24*time.Hour)
	before := 30 * 24 * time.Hour
	if why := leafNeedsReissue(fresh, l, ca, t0, before); why != "" {
		t.Fatalf("fresh leaf flagged: %s", why)
	}
	if leafNeedsReissue(fresh, l, other, t0, before) == "" {
		t.Error("a leaf from another CA must be reissued")
	}
	if leafNeedsReissue(fresh, l, ca, t0.Add(80*24*time.Hour), before) == "" {
		t.Error("a leaf inside the rotation window must be reissued")
	}
	l2 := l
	l2.spec.DNSNames = []string{"a", "b"}
	if leafNeedsReissue(fresh, l2, ca, t0, before) == "" {
		t.Error("a SAN change must reissue the serving certificate")
	}
}

// TestParseKeyCertAcceptsOperatorKeyFormats: a lab CA made with `openssl ecparam -genkey` has a SEC1 key;
// an RSA key made by openssl genrsa is PKCS#1. Both must work, not only the PKCS#8 this package writes.
func TestParseKeyCertAcceptsOperatorKeyFormats(t *testing.T) {
	ca := mustCA(t)
	ec := ca.Key.(*ecdsa.PrivateKey)
	sec1, err := x509.MarshalECPrivateKey(ec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseKeyCert(ca.CertPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: sec1})); err != nil {
		t.Fatalf("SEC1 EC key rejected: %v", err)
	}
	if _, err := ParseKeyCert(ca.CertPEM, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("junk")})); err == nil {
		t.Fatal("junk key accepted")
	}
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "rsa"}, NotBefore: t0.Add(-time.Hour), NotAfter: t0.Add(time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &rk.PublicKey, rk)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if _, err := ParseKeyCert(certPEM, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rk)})); err != nil {
		t.Fatalf("PKCS#1 RSA key rejected: %v", err)
	}
}
