package kubevirt

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/skeptomai/arcology/internal/backend"
)

const (
	apiserverSecret = "t-apiserver"
	v1355           = "v1.35.5"
	v1360           = "v1.36.0"
	apiserverName   = "kube-apiserver"
	tlsCrt          = "tls.crt"
	apiserverCert   = "apiserver-cert"
)

func sample() backend.ControlPlaneSpec {
	return backend.ControlPlaneSpec{
		Version: v1355, Replicas: 1,
		Material: []backend.MaterialRef{
			{Name: "ca", SecretName: "t-ca"},
			{Name: apiserverCert, SecretName: apiserverSecret, RestartOnChange: true},
		},
		Components: []backend.ComponentSpec{
			{Name: apiserverName, Image: "unused", Command: []string{apiserverName},
				Args: []string{"--secure-port=6443", "--etcd-prefix=/a b/$x%y"},
				Env:  []backend.EnvVar{{Name: "B", Value: "2"}, {Name: "A", Value: `say "hi"`}},
				Mounts: []backend.MountRef{{Material: "ca", Path: "/etc/kubernetes/pki/ca", Keys: []string{tlsCrt}},
					{Material: apiserverCert, Path: "/etc/kubernetes/pki/apiserver"}},
				Probes: backend.Probes{Liveness: &backend.Probe{Path: "/livez", Port: 6443, PeriodSeconds: 10, FailureThreshold: 8}}},
			{Name: "kube-scheduler", Command: []string{"kube-scheduler"}},
		},
	}
}

func TestRenderUnits(t *testing.T) {
	r, err := Render(sample())
	if err != nil {
		t.Fatal(err)
	}
	u := r.Units["kube-apiserver.service"]
	for _, want := range []string{
		`After=arcology-agent.service`,
		`Environment="A=say \"hi\""`,
		`ExecStart="kube-apiserver" "--secure-port=6443" "--etcd-prefix=/a b/$$x%%y"`,
		"Restart=always",
		"BindReadOnlyPaths=/run/arcology/views/kube-apiserver/etc/kubernetes/pki/ca:/etc/kubernetes/pki/ca\n", // a view of its own per component
		"StandardOutput=journal+console", // kubectl logs on the launcher pod shows component output
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit missing %q:\n%s", want, u)
		}
	}
	if strings.Index(u, `Environment="A=`) > strings.Index(u, `Environment="B=`) {
		t.Error("environment is not sorted by name")
	}
	if _, ok := r.Units["kube-scheduler.service"]; !ok {
		t.Error("scheduler unit missing")
	}
}

func TestRenderManifest(t *testing.T) {
	r, err := Render(sample())
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(r.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != v1355 || len(m.Mounts) != 2 || len(m.Components) != 2 {
		t.Fatalf("manifest = %+v", m)
	}
	if got := m.Mounts[0]; got.Material != "ca" || len(got.Keys) != 1 || got.Keys[0] != tlsCrt {
		t.Errorf("limited keys lost: %+v", got)
	}
	api := m.Components[0]
	if len(api.RestartOn) != 0 {
		t.Errorf("restartOn = %v: the backend rolls VMs for start-only material, the agent must not restart components", api.RestartOn)
	}
	if len(api.Probes) != 1 || api.Probes[0].Kind != "liveness" || api.Probes[0].Port != 6443 {
		t.Errorf("probes = %+v", api.Probes)
	}
}

func TestRenderIsDeterministic(t *testing.T) {
	a, _ := Render(sample())
	b, _ := Render(sample())
	if string(a.Manifest) != string(b.Manifest) || a.Units["kube-apiserver.service"] != b.Units["kube-apiserver.service"] {
		t.Fatal("rendering the same spec twice gave different bytes")
	}
}

func TestRenderRejectsBadSpecs(t *testing.T) {
	s := sample()
	s.Components[0].Mounts = append(s.Components[0].Mounts, backend.MountRef{Material: "nope", Path: "/x"})
	if _, err := Render(s); err == nil {
		t.Error("a mount of unknown material was accepted")
	}
	s = sample()
	s.Components[1].Command = nil
	if _, err := Render(s); err == nil {
		t.Error("a component with no command was accepted")
	}
}

func TestRenderCarriesTheDNSSearchList(t *testing.T) {
	r, err := Render(sample(), "ns.svc.cluster.local", "cluster.local")
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(r.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.DNSSearch) != 2 || m.DNSSearch[0] != "ns.svc.cluster.local" {
		t.Errorf("dnsSearch = %v", m.DNSSearch)
	}
}
