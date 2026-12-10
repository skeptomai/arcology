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

// Package render turns a VirtualizedControlPlane into the runtime-neutral ControlPlaneSpec: the
// exact components to run, with image, arguments, probes and the material each one needs. It is
// pure and deterministic, and identical for every backend.
package render

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/datastore"
	"github.com/skeptomai/arcology/internal/pki"
)

// Supported Kubernetes minor versions of the tenant control plane. The golden tests cover each. The
// flag set is checked against a real kube-apiserver only for the version of the envtest binary [M];
// for the others it is the same flag set by assumption [?] until each is run.
const (
	MinSupportedMinor = 34
	MaxSupportedMinor = 37
)

// DefaultRegistry hosts the control plane images; a mirror replaces it through Inputs.Registry.
const DefaultRegistry = "registry.k8s.io"

const (
	bindAll  = "--bind-address=0.0.0.0"
	portName = "https"
	healthz  = "/healthz"
)

// Paths inside the workload where material appears.
const (
	PKIRoot    = "/etc/kubernetes/pki"
	SecurePort = 6443
	// ServiceAccountIssuer is the issuer, the same default kubeadm uses.
	ServiceAccountIssuer = "https://kubernetes.default.svc.cluster.local"
)

// Inputs are what the renderer needs beyond the control plane object.
type Inputs struct {
	// ClusterName names the Secrets (the owning Cluster's name, or the object's own).
	ClusterName string
	// Binding is the datastore binding from stage 2.
	Binding datastore.Binding
	// Registry overrides DefaultRegistry (for a pull-through mirror).
	Registry string
}

// Minor returns the minor version of v1.MINOR.PATCH without checking the supported range.
func Minor(v string) (int, error) {
	m := versionRE.FindStringSubmatch(v)
	if m == nil {
		return 0, fmt.Errorf("version %q is not of the form v1.MINOR.PATCH", v)
	}
	return strconv.Atoi(m[1])
}

var versionRE = regexp.MustCompile(`^v1\.(\d+)\.(\d+)(?:[-+].*)?$`)

// ParseVersion returns the minor version, or an error if the version is malformed or unsupported.
func ParseVersion(v string) (int, error) {
	m := versionRE.FindStringSubmatch(v)
	if m == nil {
		return 0, fmt.Errorf("version %q is not of the form v1.MINOR.PATCH", v)
	}
	minor, _ := strconv.Atoi(m[1])
	if minor < MinSupportedMinor || minor > MaxSupportedMinor {
		return 0, fmt.Errorf("kubernetes v1.%d is not supported (supported: v1.%d to v1.%d)", minor, MinSupportedMinor, MaxSupportedMinor)
	}
	return minor, nil
}

// Material logical names.
const (
	mCA, mProxy, mSA, mAPIServer, mKubelet, mFrontProxy = "ca", "proxy", "sa", "apiserver", "kubelet-client", "front-proxy-client"
	mDatastore, mCMKubeconfig, mSchedKubeconfig         = "datastore", "controller-manager-kubeconfig", "scheduler-kubeconfig"
)

func crt(m string) string  { return PKIRoot + "/" + m + "/" + pki.CertKey }
func key(m string) string  { return PKIRoot + "/" + m + "/" + pki.PrivateKey }
func conf(m string) string { return PKIRoot + "/" + m + "/" + pki.KubeconfigKey }

// Render builds the ControlPlaneSpec. The same inputs always give the same output.
func Render(vcp *arcologyv1alpha1.VirtualizedControlPlane, in Inputs) (backend.ControlPlaneSpec, error) {
	if _, err := ParseVersion(vcp.Spec.Version); err != nil {
		return backend.ControlPlaneSpec{}, err
	}
	if in.ClusterName == "" {
		return backend.ControlPlaneSpec{}, fmt.Errorf("cluster name is required")
	}
	if len(in.Binding.Endpoints) == 0 || in.Binding.Prefix == "" || in.Binding.SecretName == "" {
		return backend.ControlPlaneSpec{}, fmt.Errorf("datastore binding is incomplete")
	}
	reg := in.Registry
	if reg == "" {
		reg = DefaultRegistry
	}
	image := func(c string) string { return reg + "/" + c + ":" + vcp.Spec.Version }
	replicas := int32(1)
	if vcp.Spec.Replicas != nil {
		replicas = *vcp.Spec.Replicas
	}
	net := vcp.Spec.Network

	// Certificates and kubeconfigs are rotated; the components read them at start, so a change rolls the workload.
	restart := func(m backend.MaterialRef) backend.MaterialRef { m.RestartOnChange = true; return m }
	material := func(logical, suffix string) backend.MaterialRef {
		return backend.MaterialRef{Name: logical, SecretName: pki.SecretName(in.ClusterName, suffix)}
	}
	spec := backend.ControlPlaneSpec{
		Version:  vcp.Spec.Version,
		Replicas: replicas,
		Material: []backend.MaterialRef{
			material(mCA, pki.SuffixCA), material(mProxy, pki.SuffixProxyCA), material(mSA, pki.SuffixSA),
			restart(material(mAPIServer, pki.SuffixAPIServer)), restart(material(mKubelet, pki.SuffixKubeletClient)),
			restart(material(mFrontProxy, pki.SuffixFrontProxyClient)),
			restart(backend.MaterialRef{Name: mDatastore, SecretName: in.Binding.SecretName}),
			restart(material(mCMKubeconfig, pki.SuffixControllerManager+"-kubeconfig")),
			restart(material(mSchedKubeconfig, pki.SuffixScheduler+"-kubeconfig")),
		},
		Endpoint: backend.Endpoint{Host: vcp.Spec.ControlPlaneEndpoint.Host, Port: vcp.Spec.ControlPlaneEndpoint.Port},
	}
	mount := func(m string, keys ...string) backend.MountRef {
		return backend.MountRef{Material: m, Path: PKIRoot + "/" + m, Keys: keys}
	}

	apiserver := backend.ComponentSpec{
		Name:    "kube-apiserver",
		Image:   image("kube-apiserver"),
		Command: []string{"kube-apiserver"},
		Args: []string{
			"--allow-privileged=true",
			"--api-audiences=" + ServiceAccountIssuer,
			"--authorization-mode=Node,RBAC",
			bindAll,
			"--client-ca-file=" + crt(mCA),
			"--enable-admission-plugins=NodeRestriction",
			"--enable-bootstrap-token-auth=true",
			"--etcd-cafile=" + PKIRoot + "/" + mDatastore + "/ca.crt",
			"--etcd-certfile=" + crt(mDatastore),
			// The pool compacts centrally; the apiserver's own compaction key lives outside its
			// prefix and would collide between tenants (experiment 37).
			"--etcd-compaction-interval=0s",
			"--etcd-keyfile=" + key(mDatastore),
			"--etcd-prefix=" + in.Binding.Prefix,
			"--etcd-servers=" + strings.Join(in.Binding.Endpoints, ","),
			"--kubelet-client-certificate=" + crt(mKubelet),
			"--kubelet-client-key=" + key(mKubelet),
			"--kubelet-preferred-address-types=InternalIP,ExternalIP,Hostname",
			"--proxy-client-cert-file=" + crt(mFrontProxy),
			"--proxy-client-key-file=" + key(mFrontProxy),
			"--requestheader-allowed-names=front-proxy-client",
			"--requestheader-client-ca-file=" + crt(mProxy),
			"--requestheader-extra-headers-prefix=X-Remote-Extra-",
			"--requestheader-group-headers=X-Remote-Group",
			"--requestheader-username-headers=X-Remote-User",
			"--secure-port=" + strconv.Itoa(SecurePort),
			"--service-account-issuer=" + ServiceAccountIssuer,
			"--service-account-key-file=" + crt(mSA),
			"--service-account-signing-key-file=" + key(mSA),
			"--service-cluster-ip-range=" + net.ServiceCIDR,
			// On shutdown /readyz turns false at once but the server keeps serving for a while, so Services stop
			// routing to it before it closes: scaling down and rolling need no failed requests.
			"--shutdown-delay-duration=10s",
			"--tls-cert-file=" + crt(mAPIServer),
			"--tls-private-key-file=" + key(mAPIServer),
		},
		Ports: []backend.Port{{Name: portName, Port: SecurePort}},
		Probes: backend.Probes{
			Startup:   &backend.Probe{Path: "/livez", Port: SecurePort, PeriodSeconds: 5, FailureThreshold: 30},
			Liveness:  &backend.Probe{Path: "/livez", Port: SecurePort, PeriodSeconds: 10, FailureThreshold: 8},
			Readiness: &backend.Probe{Path: "/readyz", Port: SecurePort, PeriodSeconds: 5, FailureThreshold: 3},
		},
		// The apiserver sees the CA certificate but not the CA key.
		Mounts: []backend.MountRef{mount(mCA, pki.CertKey), mount(mProxy, pki.CertKey), mount(mSA), mount(mAPIServer),
			mount(mKubelet), mount(mFrontProxy), mount(mDatastore)},
	}

	controllerManager := backend.ComponentSpec{
		Name:    "kube-controller-manager",
		Image:   image("kube-controller-manager"),
		Command: []string{"kube-controller-manager"},
		Args: []string{
			"--allocate-node-cidrs=true",
			"--authentication-kubeconfig=" + conf(mCMKubeconfig),
			"--authorization-kubeconfig=" + conf(mCMKubeconfig),
			bindAll,
			"--client-ca-file=" + crt(mCA),
			"--cluster-cidr=" + net.PodCIDR,
			"--cluster-name=" + in.ClusterName,
			"--cluster-signing-cert-file=" + crt(mCA),
			"--cluster-signing-key-file=" + key(mCA),
			"--controllers=*,bootstrapsigner,tokencleaner",
			"--kubeconfig=" + conf(mCMKubeconfig),
			"--leader-elect=true",
			"--requestheader-client-ca-file=" + crt(mProxy),
			"--root-ca-file=" + crt(mCA),
			"--service-account-private-key-file=" + key(mSA),
			"--service-cluster-ip-range=" + net.ServiceCIDR,
			"--use-service-account-credentials=true",
		},
		Ports: []backend.Port{{Name: "cm-" + portName, Port: 10257}},
		Probes: backend.Probes{
			Startup:  &backend.Probe{Path: healthz, Port: 10257, PeriodSeconds: 5, FailureThreshold: 30},
			Liveness: &backend.Probe{Path: healthz, Port: 10257, PeriodSeconds: 10, FailureThreshold: 8},
		},
		Mounts: []backend.MountRef{mount(mCA), mount(mProxy, pki.CertKey), mount(mSA, pki.PrivateKey), mount(mCMKubeconfig)},
	}

	scheduler := backend.ComponentSpec{
		Name:    "kube-scheduler",
		Image:   image("kube-scheduler"),
		Command: []string{"kube-scheduler"},
		Args: []string{
			"--authentication-kubeconfig=" + conf(mSchedKubeconfig),
			"--authorization-kubeconfig=" + conf(mSchedKubeconfig),
			bindAll,
			"--kubeconfig=" + conf(mSchedKubeconfig),
			"--leader-elect=true",
		},
		Ports: []backend.Port{{Name: "sched-" + portName, Port: 10259}},
		Probes: backend.Probes{
			Startup:  &backend.Probe{Path: healthz, Port: 10259, PeriodSeconds: 5, FailureThreshold: 30},
			Liveness: &backend.Probe{Path: healthz, Port: 10259, PeriodSeconds: 10, FailureThreshold: 8},
		},
		Mounts: []backend.MountRef{mount(mSchedKubeconfig)},
	}
	tune := func(c *backend.ComponentSpec, t arcologyv1alpha1.ComponentTuning, cpu, mem string) {
		c.Resources = corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem)}}
		if t.Resources != nil {
			c.Resources = *t.Resources
		}
		c.Args = append(c.Args, t.ExtraArgs...)
	}
	// Requests only, no limits: the baseline (M6) measures real use before limits are chosen.
	tune(&apiserver, vcp.Spec.Components.APIServer, "100m", "256Mi")
	tune(&controllerManager, vcp.Spec.Components.ControllerManager, "25m", "64Mi")
	tune(&scheduler, vcp.Spec.Components.Scheduler, "10m", "32Mi")
	spec.Components = []backend.ComponentSpec{apiserver, controllerManager, scheduler}
	return spec, nil
}
