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

// Package pki builds the control plane's certificate authorities, leaf certificates,
// service-account keypair and kubeconfigs, with no Kubernetes client dependency so it is
// testable on its own. Secret handling is in secrets.go and stage.go.
package pki

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"time"
)

// KeyCert is a certificate with its private key, in parsed and PEM form.
type KeyCert struct {
	Cert    *x509.Certificate
	Key     crypto.Signer
	CertPEM []byte
	KeyPEM  []byte
}

// clockSkew backdates NotBefore so a slightly slow client clock still accepts the certificate.
const clockSkew = time.Minute

// CAValidity is how long a certificate authority lasts. CAs are never rotated automatically (the
// plan: rotation keeps the CA), so this is long, and a CA that does expire is reported rather
// than silently replaced.
const CAValidity = 10 * 365 * 24 * time.Hour

func newSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

func encodeKey(k crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func finish(tmpl, parent *x509.Certificate, pub crypto.PublicKey, signer crypto.Signer, key crypto.Signer) (*KeyCert, error) {
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, signer)
	if err != nil {
		return nil, fmt.Errorf("create certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	keyPEM, err := encodeKey(key)
	if err != nil {
		return nil, err
	}
	return &KeyCert{Cert: cert, Key: key,
		CertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), KeyPEM: keyPEM}, nil
}

// NewCA creates a self-signed certificate authority.
func NewCA(commonName string, now time.Time, validity time.Duration) (*KeyCert, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	return finish(tmpl, tmpl, key.Public(), key, key)
}

// LeafSpec describes one leaf certificate.
type LeafSpec struct {
	CommonName    string
	Organizations []string
	Usages        []x509.ExtKeyUsage
	DNSNames      []string
	IPs           []net.IP
}

// IssueLeaf issues a leaf certificate signed by ca.
func IssueLeaf(ca *KeyCert, s LeafSpec, now time.Time, validity time.Duration) (*KeyCert, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: s.CommonName, Organization: s.Organizations},
		NotBefore:    now.Add(-clockSkew),
		NotAfter:     now.Add(validity),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  s.Usages,
		DNSNames:     s.DNSNames,
		IPAddresses:  s.IPs,
	}
	return finish(tmpl, ca.Cert, key.Public(), ca.Key, key)
}

// ParseKeyCert parses PEM certificate and key into a KeyCert and checks they belong together.
func ParseKeyCert(certPEM, keyPEM []byte) (*KeyCert, error) {
	cb, _ := pem.Decode(certPEM)
	if cb == nil {
		return nil, errors.New("no certificate PEM block")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, err
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, errors.New("no key PEM block")
	}
	signer, err := parsePrivateKey(kb.Bytes)
	if err != nil {
		return nil, err
	}
	if !publicKeysEqual(cert.PublicKey, signer.Public()) {
		return nil, errors.New("key does not match certificate")
	}
	return &KeyCert{Cert: cert, Key: signer, CertPEM: certPEM, KeyPEM: keyPEM}, nil
}

func publicKeysEqual(a, b crypto.PublicKey) bool {
	type eq interface{ Equal(crypto.PublicKey) bool }
	if e, ok := a.(eq); ok {
		return e.Equal(b)
	}
	return false
}

// NewServiceAccountKey makes the service-account signing keypair (RSA, like kubeadm). It returns
// the private and public keys in PEM form. It is never rotated automatically: rotating it
// invalidates every token the tenant has issued.
func NewServiceAccountKey() (privPEM, pubPEM []byte, err error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, err
	}
	priv, err := encodeKey(k)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	return priv, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// Expired reports whether the certificate is outside its validity at now.
func Expired(c *x509.Certificate, now time.Time) bool {
	return now.Before(c.NotBefore) || !now.Before(c.NotAfter)
}

// RotationDue reports whether a certificate must be replaced: expired, or within before of expiry.
func RotationDue(c *x509.Certificate, now time.Time, before time.Duration) bool {
	return Expired(c, now) || !now.Before(c.NotAfter.Add(-before))
}

// RotationTime is when a certificate becomes due for rotation.
func RotationTime(c *x509.Certificate, before time.Duration) time.Time {
	return c.NotAfter.Add(-before)
}

// SameCert reports whether two PEM certificates are byte-identical after parsing.
func SameCert(a, b []byte) bool { return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b)) }

// Loopback returns 127.0.0.1 and ::1, for certificates of locally running servers.
func Loopback() []net.IP { return []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")} }

// parsePrivateKey accepts the three DER encodings operators produce: PKCS#8 (what this package
// writes), SEC1 EC ("EC PRIVATE KEY", the openssl default for EC keys) and PKCS#1 RSA.
func parsePrivateKey(der []byte) (crypto.Signer, error) {
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		if s, ok := k.(crypto.Signer); ok {
			return s, nil
		}
		return nil, errors.New("key is not a signer")
	}
	if k, err := x509.ParseECPrivateKey(der); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return k, nil
	}
	return nil, errors.New("private key is not PKCS#8, SEC1 EC or PKCS#1 RSA")
}
