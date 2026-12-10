package pki

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

const (
	testMount = "arcology"
	tlsCrt    = "tls.crt"
)

func TestOpenBaoExporterWritesEachRootSecret(t *testing.T) {
	got := map[string]map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "s.tok" || r.Method != http.MethodPost {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var in struct {
			Data map[string]string `json:"data"`
		}
		_ = json.Unmarshal(b, &in)
		got[r.URL.Path] = in.Data
	}))
	defer srv.Close()
	tokFile := filepath.Join(t.TempDir(), "tok")
	_ = os.WriteFile(tokFile, []byte("s.tok\n"), 0o600)
	e := &OpenBaoExporter{Addr: srv.URL, Mount: testMount, TokenFile: tokFile, Client: srv.Client()}
	vcp := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Name: "t", Namespace: "ns"}}
	roots := []*corev1.Secret{
		{ObjectMeta: metav1.ObjectMeta{Name: "t-ca"}, Data: map[string][]byte{tlsCrt: []byte("CERT"), "tls.key": {0, 255}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "t-sa"}, Data: map[string][]byte{tlsCrt: []byte("PUB"), "tls.key": []byte("PRIV")}},
	}
	if err := e.Export(context.Background(), vcp, roots); err != nil {
		t.Fatal(err)
	}
	ca := got["/v1/arcology/data/ns/t/t-ca"]
	if ca[tlsCrt] != "43455254" || ca["tls.key"] != "00ff" || ca["controlPlane"] != "t" || ca["namespace"] != "ns" {
		t.Fatalf("ca payload: %v", ca)
	}
	if _, ok := got["/v1/arcology/data/ns/t/t-sa"]; !ok || len(got) != 2 {
		t.Fatalf("paths written: %v", got)
	}
}

func TestOpenBaoExporterReportsRefusalAndMissingToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "permission denied", http.StatusForbidden) }))
	defer srv.Close()
	tokFile := filepath.Join(t.TempDir(), "tok")
	_ = os.WriteFile(tokFile, []byte("x"), 0o600)
	vcp := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Name: "t", Namespace: "ns"}}
	roots := []*corev1.Secret{{ObjectMeta: metav1.ObjectMeta{Name: "t-ca"}, Data: map[string][]byte{tlsCrt: []byte("c")}}}
	if err := (&OpenBaoExporter{Addr: srv.URL, Mount: testMount, TokenFile: tokFile, Client: srv.Client()}).Export(context.Background(), vcp, roots); err == nil {
		t.Fatal("a refused write must be an error so the export is retried")
	}
	if err := (&OpenBaoExporter{Addr: srv.URL, Mount: testMount, TokenFile: "/nonexistent", Client: srv.Client()}).Export(context.Background(), vcp, roots); err == nil {
		t.Fatal("a missing token must be an error")
	}
}
