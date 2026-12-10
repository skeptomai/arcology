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

package probe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/skeptomai/arcology/internal/pki"
)

func serve(t *testing.T, status int) (host string, port int32, ca, cert, key []byte) {
	t.Helper()
	now := time.Now()
	caKC, err := pki.NewCA("kubernetes", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := pki.IssueLeaf(caKC, pki.LeafSpec{CommonName: "kube-apiserver", IPs: pki.Loopback(), Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cl, err := pki.IssueLeaf(caKC, pki.LeafSpec{CommonName: "kubernetes-admin", Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pair, _ := tls.X509KeyPair(srv.CertPEM, srv.KeyPEM)
	roots := x509.NewCertPool()
	roots.AddCert(caKC.Cert)
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
	}))
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12,
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	h, p, _ := net.SplitHostPort(ts.Listener.Addr().String())
	pi, _ := strconv.Atoi(p)
	return h, int32(pi), caKC.CertPEM, cl.CertPEM, cl.KeyPEM
}

func TestReadyzOK(t *testing.T) {
	h, p, ca, c, k := serve(t, 200)
	if err := Readyz(context.Background(), h, p, ca, c, k); err != nil {
		t.Fatal(err)
	}
}

func TestReadyzNotReady(t *testing.T) {
	h, p, ca, c, k := serve(t, 500)
	if err := Readyz(context.Background(), h, p, ca, c, k); err == nil {
		t.Fatal("a 500 must be an error")
	}
}

func TestReadyzRejectsWrongCA(t *testing.T) {
	h, p, _, c, k := serve(t, 200)
	other, _ := pki.NewCA("other", time.Now(), time.Hour)
	if err := Readyz(context.Background(), h, p, other.CertPEM, c, k); err == nil {
		t.Fatal("a server certificate from another CA must not be trusted")
	}
}

func TestReadyzNothingListening(t *testing.T) {
	_, _, ca, c, k := serve(t, 200)
	if err := Readyz(context.Background(), "127.0.0.1", 1, ca, c, k); err == nil {
		t.Fatal("expected a connection error")
	}
}

func TestReadyzBadMaterial(t *testing.T) {
	if err := Readyz(context.Background(), "127.0.0.1", 1, []byte("junk"), nil, nil); err == nil {
		t.Fatal("expected an error for an unparsable CA")
	}
}
