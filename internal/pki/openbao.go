package pki

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

// OpenBaoExporter copies root material (the CAs and the service-account key pair) into an OpenBao kv-v2 mount, one secret per Kubernetes Secret:
//
//	<mount>/data/<namespace>/<control plane>/<secret name>   {"data": {"tls.crt": "<base64>", "tls.key": "<base64>", "secretName": ..., "namespace": ..., "controlPlane": ...}}
//
// The policy created by hack/openbao/setup.sh lets the token create, read, update and list under the mount only: it can never delete a backup.
// The token file is read on every export, so rotating the token needs no restart. Standard library only.
type OpenBaoExporter struct {
	Addr      string // https://openbao.openbao.svc:8200
	Mount     string // arcology
	TokenFile string
	CAFile    string // optional: the CA that signed OpenBao's serving certificate
	Client    *http.Client
}

var _ RootMaterialExporter = (*OpenBaoExporter)(nil)

func (e *OpenBaoExporter) client() (*http.Client, error) {
	if e.Client != nil {
		return e.Client, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if e.CAFile != "" {
		pem, err := os.ReadFile(e.CAFile)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates in %s", e.CAFile)
		}
		cfg.RootCAs = pool
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}, nil
}

// Path is the kv-v2 data path of one root Secret.
func (e *OpenBaoExporter) Path(namespace, controlPlane, secretName string) string {
	return "/v1/" + strings.Trim(e.Mount, "/") + "/data/" + url.PathEscape(namespace) + "/" + url.PathEscape(controlPlane) + "/" + url.PathEscape(secretName)
}

// Export implements RootMaterialExporter.
func (e *OpenBaoExporter) Export(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, roots []*corev1.Secret) error {
	tok, err := os.ReadFile(e.TokenFile)
	if err != nil || strings.TrimSpace(string(tok)) == "" {
		return fmt.Errorf("read the OpenBao token from %q: %v", e.TokenFile, err)
	}
	cl, err := e.client()
	if err != nil {
		return err
	}
	for _, sec := range roots {
		data := map[string]string{"namespace": vcp.Namespace, "controlPlane": vcp.Name, "secretName": sec.Name}
		for k, v := range sec.Data {
			data[k] = fmt.Sprintf("%x", v) // hex: unambiguous and safe in JSON; hack/openbao/restore-root-material.sh reverses it
		}
		body, _ := json.Marshal(map[string]any{"data": data})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(e.Addr, "/")+e.Path(vcp.Namespace, vcp.Name, sec.Name), bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("X-Vault-Token", strings.TrimSpace(string(tok)))
		req.Header.Set("Content-Type", "application/json")
		resp, err := cl.Do(req)
		if err != nil {
			return fmt.Errorf("write %s to OpenBao: %w", sec.Name, err)
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("write %s to OpenBao: %s: %s", sec.Name, resp.Status, bytes.TrimSpace(msg))
		}
	}
	return nil
}
