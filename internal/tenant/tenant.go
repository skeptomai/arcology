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

// Package tenant is stage 8 of the pipeline: it installs addons into the tenant cluster and
// publishes the join material (bootstrap token and cluster-info in the format kubeadm expects), by
// talking to the tenant's own API through its endpoint with the admin certificate.
package tenant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/pki"
)

// Defaults and names.
const (
	kubeSystem      = "kube-system"
	kubePublic      = "kube-public"
	coreDNS         = "coredns"
	kubeDNS         = "kube-dns"
	sysCoreDNS      = "system:coredns"
	rbacGroup       = "rbac.authorization.k8s.io"
	verbGet         = "get"
	kindGroup       = "Group"
	kindClusterRole = "ClusterRole"
	corefileKey     = "Corefile"
)

const (
	// DefaultCoreDNSImage is the CoreDNS image used when none is configured [?: the version suits
	// Kubernetes 1.34 to 1.37 by assumption, and is checked only against what the lab nodes can pull].
	DefaultCoreDNSImage = "coredns/coredns:v1.12.1"
	DefaultRegistry     = "registry.k8s.io"
	TokenTTL            = 24 * time.Hour
	TokenRefreshWithin  = time.Hour
	bootstrapGroup      = "system:bootstrappers:kubeadm:default-node-token"
)

// JoinTokenSecretName is the management-cluster Secret holding the current join token.
func JoinTokenSecretName(cluster string) string { return pki.SecretName(cluster, "join-token") }

// Connector builds a client for the tenant API from its endpoint and the admin credentials.
type Connector func(ctx context.Context, host string, port int32, caPEM, certPEM, keyPEM []byte) (client.Client, error)

// Dial is the real connector.
func Dial(_ context.Context, host string, port int32, caPEM, certPEM, keyPEM []byte) (client.Client, error) {
	cfg := &rest.Config{
		Host:            "https://" + net.JoinHostPort(host, strconv.Itoa(int(port))),
		TLSClientConfig: rest.TLSClientConfig{CAData: caPEM, CertData: certPEM, KeyData: keyPEM},
		Timeout:         15 * time.Second,
	}
	return client.New(cfg, client.Options{Scheme: clientgoscheme.Scheme})
}

// Result reports what the stage did.
type Result struct {
	// TokenExpires is when the current join token expires.
	TokenExpires time.Time
	// Messages describe what was applied, for events and the condition message.
	Applied []string
}

// Stage installs addons and join material.
type Stage struct {
	Mgmt     client.Client // the management cluster, for the join-token Secret
	Scheme   *runtime.Scheme
	Connect  Connector
	Registry string // image registry override (a mirror); empty means registry.k8s.io
	Now      func() time.Time
}

func (s *Stage) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Reconcile is idempotent: every object is created or brought back to the desired shape.
func (s *Stage) Reconcile(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, cluster string) (Result, error) {
	var res Result
	ep := vcp.Spec.ControlPlaneEndpoint
	caSec, adminSec := &corev1.Secret{}, &corev1.Secret{}
	if err := s.Mgmt.Get(ctx, client.ObjectKey{Namespace: vcp.Namespace, Name: pki.SecretName(cluster, pki.SuffixCA)}, caSec); err != nil {
		return res, err
	}
	if err := s.Mgmt.Get(ctx, client.ObjectKey{Namespace: vcp.Namespace, Name: pki.SecretName(cluster, pki.SuffixAdmin)}, adminSec); err != nil {
		return res, err
	}
	tc, err := s.Connect(ctx, ep.Host, ep.Port, caSec.Data[pki.CertKey], adminSec.Data[pki.CertKey], adminSec.Data[pki.PrivateKey])
	if err != nil {
		return res, fmt.Errorf("connect to the tenant API: %w", err)
	}
	if vcp.Spec.Addons.CoreDNS == arcologyv1alpha1.AddonModeDisabled {
		if err := s.removeCoreDNS(ctx, tc); err != nil {
			return res, err
		}
	} else {
		if err := s.applyCoreDNS(ctx, tc, vcp); err != nil {
			return res, fmt.Errorf("install CoreDNS: %w", err)
		}
		res.Applied = append(res.Applied, "CoreDNS")
	}
	exp, err := s.applyJoinMaterial(ctx, tc, vcp, cluster, caSec.Data[pki.CertKey])
	if err != nil {
		return res, fmt.Errorf("publish join material: %w", err)
	}
	res.TokenExpires = exp
	res.Applied = append(res.Applied, "join material")
	return res, nil
}

func upsert[T client.Object](ctx context.Context, c client.Client, obj T, mutate func()) error {
	_, err := controllerutil.CreateOrUpdate(ctx, c, obj, func() error { mutate(); return nil })
	return err
}

// ---- CoreDNS

const corefile = `.:53 {
    errors
    health {
       lameduck 5s
    }
    ready
    kubernetes cluster.local in-addr.arpa ip6.arpa {
       pods insecure
       fallthrough in-addr.arpa ip6.arpa
       ttl 30
    }
    prometheus :9153
    forward . /etc/resolv.conf {
       max_concurrent 1000
    }
    cache 30 {
       disable success cluster.local
       disable denial cluster.local
    }
    loop
    reload
    loadbalance
}
`

// DNSServiceIP is the cluster DNS address: the tenth address of the service CIDR (kubeadm's convention).
func DNSServiceIP(serviceCIDR string) (string, error) {
	p, err := netip.ParsePrefix(serviceCIDR)
	if err != nil {
		return "", err
	}
	a := p.Masked().Addr()
	for range 10 {
		a = a.Next()
	}
	if !p.Contains(a) {
		return "", fmt.Errorf("service CIDR %s is too small for a DNS address", serviceCIDR)
	}
	return a.String(), nil
}

func (s *Stage) coreDNSImage() string {
	reg := s.Registry
	if reg == "" {
		reg = DefaultRegistry
	}
	return reg + "/" + DefaultCoreDNSImage
}

func (s *Stage) applyCoreDNS(ctx context.Context, tc client.Client, vcp *arcologyv1alpha1.VirtualizedControlPlane) error {
	dnsIP, err := DNSServiceIP(vcp.Spec.Network.ServiceCIDR)
	if err != nil {
		return err
	}
	const ns = kubeSystem
	lbl := map[string]string{"k8s-app": "kube-dns"}
	managed := managedLabels()
	if err := upsert(ctx, tc, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: coreDNS, Namespace: ns}}, func() {}); err != nil {
		return err
	}
	cr := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: sysCoreDNS}}
	if err := upsert(ctx, tc, cr, func() {
		cr.Labels = managed
		cr.Rules = []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"endpoints", "services", "pods", "namespaces"}, Verbs: []string{"list", "watch"}},
			{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{verbGet}},
			{APIGroups: []string{"discovery.k8s.io"}, Resources: []string{"endpointslices"}, Verbs: []string{"list", "watch"}},
		}
	}); err != nil {
		return err
	}
	crb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: sysCoreDNS}}
	if err := upsert(ctx, tc, crb, func() {
		crb.Labels = managed
		crb.RoleRef = rbacv1.RoleRef{APIGroup: rbacGroup, Kind: kindClusterRole, Name: sysCoreDNS}
		crb.Subjects = []rbacv1.Subject{{Kind: "ServiceAccount", Name: coreDNS, Namespace: ns}}
	}); err != nil {
		return err
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: coreDNS, Namespace: ns}}
	if err := upsert(ctx, tc, cm, func() { cm.Data = map[string]string{corefileKey: corefile} }); err != nil {
		return err
	}
	replicas := int32(2)
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: coreDNS, Namespace: ns}}
	if err := upsert(ctx, tc, dep, func() {
		dep.Labels = lbl
		dep.Spec.Replicas = &replicas
		dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: lbl}
		dep.Spec.Template = corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: lbl},
			Spec: corev1.PodSpec{
				ServiceAccountName: coreDNS, PriorityClassName: "system-cluster-critical", DNSPolicy: corev1.DNSDefault,
				Tolerations: []corev1.Toleration{
					{Key: "CriticalAddonsOnly", Operator: corev1.TolerationOpExists},
					{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule},
				},
				NodeSelector: map[string]string{"kubernetes.io/os": "linux"},
				Containers: []corev1.Container{{
					Name: coreDNS, Image: s.coreDNSImage(), Args: []string{"-conf", "/etc/coredns/Corefile"},
					Ports: []corev1.ContainerPort{
						{Name: "dns", ContainerPort: 53, Protocol: corev1.ProtocolUDP},
						{Name: "dns-tcp", ContainerPort: 53, Protocol: corev1.ProtocolTCP},
						{Name: "metrics", ContainerPort: 9153, Protocol: corev1.ProtocolTCP},
					},
					Resources:      corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: mustQty("100m"), corev1.ResourceMemory: mustQty("70Mi")}},
					VolumeMounts:   []corev1.VolumeMount{{Name: "config", MountPath: "/etc/coredns", ReadOnly: true}},
					LivenessProbe:  &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstr.FromInt32(8080)}}, InitialDelaySeconds: 60, TimeoutSeconds: 5, FailureThreshold: 5},
					ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/ready", Port: intstr.FromInt32(8181)}}},
				}},
				Volumes: []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: coreDNS}, Items: []corev1.KeyToPath{{Key: corefileKey, Path: corefileKey}}}}}},
			},
		}
	}); err != nil {
		return err
	}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: kubeDNS, Namespace: ns}}
	return upsert(ctx, tc, svc, func() {
		svc.Labels = map[string]string{"k8s-app": "kube-dns", "kubernetes.io/name": "CoreDNS"}
		svc.Spec.Selector = lbl
		svc.Spec.ClusterIP = dnsIP
		svc.Spec.Ports = []corev1.ServicePort{
			{Name: "dns", Port: 53, Protocol: corev1.ProtocolUDP, TargetPort: intstr.FromInt32(53)},
			{Name: "dns-tcp", Port: 53, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(53)},
			{Name: "metrics", Port: 9153, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(9153)},
		}
	})
}

func (s *Stage) removeCoreDNS(ctx context.Context, tc client.Client) error {
	for _, o := range []client.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: coreDNS, Namespace: kubeSystem}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: kubeDNS, Namespace: kubeSystem}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: coreDNS, Namespace: kubeSystem}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: coreDNS, Namespace: kubeSystem}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: sysCoreDNS}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: sysCoreDNS}},
	} {
		if err := tc.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// ---- join material

// CACertHash is the value for kubeadm's --discovery-token-ca-cert-hash: sha256 of the CA's
// SubjectPublicKeyInfo.
func CACertHash(caPEM []byte) (string, error) {
	b, _ := pem.Decode(caPEM)
	if b == nil {
		return "", fmt.Errorf("no CA certificate PEM block")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func randomString(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func (s *Stage) applyJoinMaterial(ctx context.Context, tc client.Client, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	cluster string, caPEM []byte) (time.Time, error) {
	managed := managedLabels()
	ep := vcp.Spec.ControlPlaneEndpoint
	server := "https://" + net.JoinHostPort(ep.Host, strconv.Itoa(int(ep.Port)))

	// cluster-info: a kubeconfig with only the server and the CA, readable anonymously. The
	// controller-manager's bootstrap signer adds the signatures kubeadm verifies.
	info, err := clientcmd.Write(func() clientcmdapi.Config {
		c := clientcmdapi.NewConfig()
		c.Clusters[""] = &clientcmdapi.Cluster{Server: server, CertificateAuthorityData: caPEM}
		return *c
	}())
	if err != nil {
		return time.Time{}, err
	}
	ci := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cluster-info", Namespace: kubePublic}}
	if err := upsert(ctx, tc, ci, func() {
		if ci.Data == nil {
			ci.Data = map[string]string{}
		}
		ci.Data["kubeconfig"] = string(info) // other keys (the signatures) are left alone
	}); err != nil {
		return time.Time{}, err
	}
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: "kubeadm:bootstrap-signer-clusterinfo", Namespace: kubePublic}}
	if err := upsert(ctx, tc, role, func() {
		role.Labels = managed
		role.Rules = []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"configmaps"}, ResourceNames: []string{"cluster-info"}, Verbs: []string{verbGet}}}
	}); err != nil {
		return time.Time{}, err
	}
	rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "kubeadm:bootstrap-signer-clusterinfo", Namespace: kubePublic}}
	if err := upsert(ctx, tc, rb, func() {
		rb.Labels = managed
		rb.RoleRef = rbacv1.RoleRef{APIGroup: rbacGroup, Kind: "Role", Name: role.Name}
		rb.Subjects = []rbacv1.Subject{{Kind: "User", APIGroup: rbacGroup, Name: "system:anonymous"}}
	}); err != nil {
		return time.Time{}, err
	}
	for _, b := range []struct{ name, role, group string }{
		{"kubeadm:kubelet-bootstrap", "system:node-bootstrapper", bootstrapGroup},
		{"kubeadm:node-autoapprove-bootstrap", "system:certificates.k8s.io:certificatesigningrequests:nodeclient", bootstrapGroup},
		{"kubeadm:node-autoapprove-certificate-rotation", "system:certificates.k8s.io:certificatesigningrequests:selfnodeclient", "system:nodes"},
	} {
		crb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: b.name}}
		if err := upsert(ctx, tc, crb, func() {
			crb.Labels = managed
			crb.RoleRef = rbacv1.RoleRef{APIGroup: rbacGroup, Kind: kindClusterRole, Name: b.role}
			crb.Subjects = []rbacv1.Subject{{Kind: kindGroup, APIGroup: rbacGroup, Name: b.group}}
		}); err != nil {
			return time.Time{}, err
		}
	}
	if err := s.applyJoinConfig(ctx, tc, vcp, cluster); err != nil {
		return time.Time{}, err
	}
	return s.ensureToken(ctx, tc, vcp, cluster, caPEM)
}

// applyJoinConfig publishes what `kubeadm join` reads from the cluster before it starts the kubelet: the kubeadm-config
// ConfigMap (cluster-wide settings) and the kubelet-config ConfigMap (the kubelet's settings), with the roles that let
// bootstrap tokens and nodes read them. Found by joining a real worker (M10): without these the join fails in preflight.
func (s *Stage) applyJoinConfig(ctx context.Context, tc client.Client, vcp *arcologyv1alpha1.VirtualizedControlPlane, cluster string) error {
	managed := managedLabels()
	ep := vcp.Spec.ControlPlaneEndpoint
	dnsIP, err := DNSServiceIP(vcp.Spec.Network.ServiceCIDR)
	if err != nil {
		return fmt.Errorf("cluster DNS address: %w", err)
	}
	cc := fmt.Sprintf(`apiVersion: kubeadm.k8s.io/v1beta4
kind: ClusterConfiguration
clusterName: %s
controlPlaneEndpoint: %s
kubernetesVersion: %s
networking:
  dnsDomain: cluster.local
  podSubnet: %s
  serviceSubnet: %s
`, cluster, net.JoinHostPort(ep.Host, strconv.Itoa(int(ep.Port))), vcp.Spec.Version, vcp.Spec.Network.PodCIDR, vcp.Spec.Network.ServiceCIDR)
	kc := fmt.Sprintf(`apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
authentication:
  anonymous:
    enabled: false
  webhook:
    cacheTTL: 0s
    enabled: true
  x509:
    clientCAFile: /etc/kubernetes/pki/ca.crt
authorization:
  mode: Webhook
cgroupDriver: systemd
clusterDNS:
- %s
clusterDomain: cluster.local
rotateCertificates: true
`, dnsIP)
	// kubeadm join checks whether the node already exists, using the bootstrap token, before it starts the kubelet.
	gn := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "kubeadm:get-nodes"}}
	if err := upsert(ctx, tc, gn, func() {
		gn.Labels = managedLabels()
		gn.Rules = []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{verbGet}}}
	}); err != nil {
		return err
	}
	gnb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "kubeadm:get-nodes"}}
	if err := upsert(ctx, tc, gnb, func() {
		gnb.Labels = managedLabels()
		gnb.RoleRef = rbacv1.RoleRef{APIGroup: rbacGroup, Kind: kindClusterRole, Name: gn.Name}
		gnb.Subjects = []rbacv1.Subject{{Kind: kindGroup, APIGroup: rbacGroup, Name: bootstrapGroup}}
	}); err != nil {
		return err
	}
	for _, c := range []struct{ name, key, data, role string }{
		{"kubeadm-config", "ClusterConfiguration", cc, "kubeadm:nodes-kubeadm-config"},
		{"kubelet-config", "kubelet", kc, "kubeadm:kubelet-config"},
	} {
		cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: c.name, Namespace: kubeSystem}}
		if err := upsert(ctx, tc, cm, func() {
			cm.Labels = managed
			cm.Data = map[string]string{c.key: c.data}
		}); err != nil {
			return err
		}
		role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: c.role, Namespace: kubeSystem}}
		if err := upsert(ctx, tc, role, func() {
			role.Labels = managed
			role.Rules = []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"configmaps"}, ResourceNames: []string{c.name}, Verbs: []string{verbGet}}}
		}); err != nil {
			return err
		}
		rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: c.role, Namespace: kubeSystem}}
		if err := upsert(ctx, tc, rb, func() {
			rb.Labels = managed
			rb.RoleRef = rbacv1.RoleRef{APIGroup: rbacGroup, Kind: "Role", Name: role.Name}
			rb.Subjects = []rbacv1.Subject{
				{Kind: kindGroup, APIGroup: rbacGroup, Name: bootstrapGroup},
				{Kind: kindGroup, APIGroup: rbacGroup, Name: "system:nodes"},
			}
		}); err != nil {
			return err
		}
	}
	return nil
}

// ensureToken keeps one current bootstrap token: the management Secret is the source of truth, the
// tenant Secret is recreated from it if missing, and a new token is made when it is missing or near expiry.
func (s *Stage) ensureToken(ctx context.Context, tc client.Client, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	cluster string, caPEM []byte) (time.Time, error) {
	now := s.now()
	hash, err := CACertHash(caPEM)
	if err != nil {
		return time.Time{}, err
	}
	key := client.ObjectKey{Namespace: vcp.Namespace, Name: JoinTokenSecretName(cluster)}
	sec := &corev1.Secret{}
	var id, secret string
	var exp time.Time
	haveToken := false
	if err := s.Mgmt.Get(ctx, key, sec); err == nil {
		id, secret = string(sec.Data["token-id"]), string(sec.Data["token-secret"])
		if t, perr := time.Parse(time.RFC3339, string(sec.Data["expiration"])); perr == nil && id != "" && secret != "" {
			exp, haveToken = t, now.Add(TokenRefreshWithin).Before(t)
		}
	} else if !apierrors.IsNotFound(err) {
		return time.Time{}, err
	}
	if !haveToken {
		id, secret, exp = randomString(6), randomString(16), now.Add(TokenTTL)
		sec = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace, Labels: map[string]string{pki.ClusterNameLabel: cluster}}}
		if _, err := controllerutil.CreateOrUpdate(ctx, s.Mgmt, sec, func() error {
			sec.Type = corev1.SecretTypeOpaque
			sec.Data = map[string][]byte{"token": []byte(id + "." + secret), "token-id": []byte(id), "token-secret": []byte(secret),
				"expiration": []byte(exp.UTC().Format(time.RFC3339)), "ca-cert-hash": []byte(hash)}
			return controllerutil.SetControllerReference(vcp, sec, s.Scheme)
		}); err != nil {
			return time.Time{}, err
		}
	} else if string(sec.Data["ca-cert-hash"]) != hash { // the CA was replaced: keep the hash right
		sec.Data["ca-cert-hash"] = []byte(hash)
		if err := s.Mgmt.Update(ctx, sec); err != nil {
			return time.Time{}, err
		}
	}
	ts := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "bootstrap-token-" + id, Namespace: kubeSystem}}
	err = upsert(ctx, tc, ts, func() {
		ts.Type = corev1.SecretTypeBootstrapToken
		ts.StringData = map[string]string{
			"token-id": id, "token-secret": secret, "expiration": exp.UTC().Format(time.RFC3339),
			"usage-bootstrap-authentication": "true", "usage-bootstrap-signing": "true",
			"auth-extra-groups": bootstrapGroup, "description": "Join token made by Arcology",
		}
	})
	if err != nil {
		return time.Time{}, err
	}
	// Remove tokens we made earlier that are no longer current.
	list := &corev1.SecretList{}
	if err := tc.List(ctx, list, client.InNamespace(kubeSystem)); err == nil {
		for i := range list.Items {
			it := &list.Items[i]
			if it.Type == corev1.SecretTypeBootstrapToken && it.Name != ts.Name && strings.Contains(string(it.Data["description"]), "Arcology") {
				_ = tc.Delete(ctx, it)
			}
		}
	}
	return exp, nil
}

func mustQty(s string) resource.Quantity { return resource.MustParse(s) }

// managedLabels marks objects Arcology wrote into a tenant.
func managedLabels() map[string]string {
	return map[string]string{"app.kubernetes.io/managed-by": "arcology"}
}
