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

package render

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/datastore"
)

func fixture(version string) (*arcologyv1alpha1.VirtualizedControlPlane, Inputs) {
	v := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Name: "tenant-a", Namespace: "tenants"}}
	v.Spec.Version = version
	v.Spec.Network.PodCIDR, v.Spec.Network.ServiceCIDR = "10.244.0.0/16", "10.96.0.0/12"
	v.Spec.ControlPlaneEndpoint = arcologyv1alpha1.APIEndpoint{Host: "198.51.100.241", Port: 6443}
	return v, Inputs{ClusterName: "tenant-a", Binding: datastore.Binding{
		Endpoints: []string{"https://etcd-0:2379", "https://etcd-1:2379", "https://etcd-2:2379"},
		Prefix:    "/tenants/tenants/tenant-a", SecretName: "tenant-a-datastore"}}
}

// TestGolden renders every supported version and compares with the golden file. Run with
// UPDATE_GOLDEN=1 to rewrite them after a deliberate change.
func TestGolden(t *testing.T) {
	for _, version := range []string{"v1.34.0", "v1.35.5", "v1.36.0", "v1.37.0"} {
		t.Run(version, func(t *testing.T) {
			v, in := fixture(version)
			spec, err := Render(v, in)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := json.MarshalIndent(spec, "", "  ")
			got = append(got, '\n')
			path := filepath.Join("testdata", version+".golden.json")
			if os.Getenv("UPDATE_GOLDEN") != "" {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("missing golden file (run with UPDATE_GOLDEN=1): %v", err)
			}
			if string(got) != string(want) {
				t.Errorf("render differs from %s; run with UPDATE_GOLDEN=1 if the change is intended", path)
			}
		})
	}
}

func TestDeterministicAndBackendNeutral(t *testing.T) {
	v, in := fixture("v1.35.5")
	first, _ := Render(v, in)
	for range 5 {
		again, _ := Render(v, in)
		if !reflect.DeepEqual(first, again) {
			t.Fatal("render is not deterministic")
		}
	}
	// Backend-neutral: the backend choice must not change the render.
	v.Spec.Virtualization.Backend = arcologyv1alpha1.BackendKubeVirt
	other, _ := Render(v, in)
	if !reflect.DeepEqual(first, other) {
		t.Fatal("render depends on the backend")
	}
}

func TestVersions(t *testing.T) {
	for v, ok := range map[string]bool{"v1.33.9": false, "v1.34.0": true, "v1.37.2": true, "v1.38.0": false, "v2.0.0": false, "1.35.0": false, "v1.35": false, "v1.35.5-rc.1": true} {
		_, err := ParseVersion(v)
		if (err == nil) != ok {
			t.Errorf("ParseVersion(%q) error=%v, want ok=%v", v, err, ok)
		}
	}
}

func TestFlagsAreSortedUniqueAndSafe(t *testing.T) {
	v, in := fixture("v1.35.5")
	spec, _ := Render(v, in)
	for _, c := range spec.Components {
		if !slices.IsSorted(c.Args) {
			t.Errorf("%s: arguments are not sorted, so diffs would be noisy", c.Name)
		}
		seen := map[string]bool{}
		for _, a := range c.Args {
			name, _, _ := strings.Cut(a, "=")
			if seen[name] {
				t.Errorf("%s: duplicate flag %s", c.Name, name)
			}
			seen[name] = true
		}
	}
	api := spec.Components[0]
	if !slices.Contains(api.Args, "--etcd-compaction-interval=0s") {
		t.Error("tenant apiserver must run with compaction off (pool compacts centrally)")
	}
	if !slices.Contains(api.Args, "--etcd-prefix=/tenants/tenants/tenant-a") {
		t.Error("apiserver must use the tenant's prefix")
	}
	// The apiserver must never see a private key of a CA: only the controller-manager mounts the CA key.
	for _, m := range api.Mounts {
		if (m.Material == "ca" || m.Material == "proxy") && (len(m.Keys) != 1 || m.Keys[0] != "tls.crt") {
			t.Errorf("apiserver mounts %s with keys %v; it must see only tls.crt", m.Material, m.Keys)
		}
	}
	cm := spec.Components[1]
	if !slices.ContainsFunc(cm.Mounts, func(m backend.MountRef) bool { return m.Material == "ca" && len(m.Keys) == 0 }) {
		t.Error("the controller-manager signs certificates, so it needs the whole CA Secret (with its key)")
	}
}

func TestErrors(t *testing.T) {
	v, in := fixture("v1.35.5")
	bad := in
	bad.Binding.Endpoints = nil
	if _, err := Render(v, bad); err == nil {
		t.Error("an incomplete binding must be an error")
	}
	bad = in
	bad.ClusterName = ""
	if _, err := Render(v, bad); err == nil {
		t.Error("a missing cluster name must be an error")
	}
	v.Spec.Version = "v1.20.0"
	if _, err := Render(v, in); err == nil {
		t.Error("an unsupported version must be an error")
	}
}

func TestRegistryMirror(t *testing.T) {
	v, in := fixture("v1.35.5")
	in.Registry = "lab-host:5001"
	spec, _ := Render(v, in)
	for _, c := range spec.Components {
		if !strings.HasPrefix(c.Image, "lab-host:5001/") || !strings.HasSuffix(c.Image, ":v1.35.5") {
			t.Errorf("%s image %q", c.Name, c.Image)
		}
	}
}
