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

// Package endpoint is stage 5 of the pipeline: it publishes the control plane's API address.
// Three modes (decision D2): LoadBalancer (one address each), ClusterIP (inside the management
// cluster) and SharedSNI (many control planes behind one address through a TLS-passthrough route on
// a shared SNI router, which must never terminate TLS because the apiserver authenticates clients by
// certificate).
package endpoint

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

const (
	// APIServerPort is the port the apiserver listens on and the LoadBalancer and ClusterIP modes publish.
	APIServerPort = 6443
	// SelectorLabel is put on the workload's pods by the backend (M6) and selected by the Service.
	SelectorLabel = "arcology.skeptomai.com/control-plane"
	// MetalLBAddressAnnotation pins a LoadBalancer address.
	MetalLBAddressAnnotation = "metallb.universe.tf/loadBalancerIPs"
)

// TraefikRouteTCP is the shared router's TCP route kind.
var TraefikRouteTCP = schema.GroupVersionKind{Group: "traefik.io", Version: "v1alpha1", Kind: "IngressRouteTCP"}

// Config holds the operator's choices for the shared router.
type Config struct {
	// SharedEntryPoint is the Traefik entry point for SharedSNI routes; default "websecure".
	SharedEntryPoint string
	// SharedPort is the port clients use for SharedSNI endpoints; default 443.
	SharedPort int32
}

// Result is what the stage reports.
type Result struct {
	Host       string
	PortNumber int32
	// Ready is false while the address is not yet known (for example, a LoadBalancer without an address).
	Ready   bool
	Reason  string
	Message string
}

// Stage publishes the endpoint.
type Stage struct {
	Client client.Client
	Scheme *runtime.Scheme
	Config Config
}

// ServiceName is the Service that fronts the apiserver pods.
func ServiceName(vcp *arcologyv1alpha1.VirtualizedControlPlane) string {
	return vcp.Name + "-apiserver"
}

func (s *Stage) entryPoint() string {
	if s.Config.SharedEntryPoint != "" {
		return s.Config.SharedEntryPoint
	}
	return "websecure"
}

func (s *Stage) sharedPort() int32 {
	if s.Config.SharedPort != 0 {
		return s.Config.SharedPort
	}
	return 443
}

// Reconcile creates or updates the Service (and, for SharedSNI, the route) and returns the address.
// It is idempotent.
func (s *Stage) Reconcile(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) (Result, error) {
	mode := vcp.Spec.Network.ServiceType
	if mode == "" {
		mode = arcologyv1alpha1.ServiceTypeLoadBalancer
	}
	svc, err := s.reconcileService(ctx, vcp, mode)
	if err != nil {
		return Result{}, err
	}
	if mode != arcologyv1alpha1.ServiceTypeSharedSNI {
		if err := s.deleteRoute(ctx, vcp); err != nil {
			return Result{}, err
		}
	}
	switch mode {
	case arcologyv1alpha1.ServiceTypeClusterIP:
		return Result{Host: fmt.Sprintf("%s.%s.svc", svc.Name, svc.Namespace), PortNumber: APIServerPort, Ready: true, Reason: "ClusterIPPublished"}, nil
	case arcologyv1alpha1.ServiceTypeSharedSNI:
		host := vcp.Spec.Network.DNSNames[0]
		if err := s.reconcileRoute(ctx, vcp, host); err != nil {
			if meta.IsNoMatchError(err) {
				return Result{Reason: "SharedRouterNotInstalled", Message: "the Traefik IngressRouteTCP kind is not installed: " + err.Error()}, nil
			}
			return Result{}, err
		}
		return Result{Host: host, PortNumber: s.sharedPort(), Ready: true, Reason: "SharedRoutePublished"}, nil
	default: // LoadBalancer
		for _, ing := range svc.Status.LoadBalancer.Ingress {
			if ing.IP != "" {
				return Result{Host: ing.IP, PortNumber: APIServerPort, Ready: true, Reason: "LoadBalancerAddressAssigned"}, nil
			}
			if ing.Hostname != "" {
				return Result{Host: ing.Hostname, PortNumber: APIServerPort, Ready: true, Reason: "LoadBalancerAddressAssigned"}, nil
			}
		}
		return Result{Reason: "LoadBalancerPending", Message: "waiting for an address for Service " + svc.Name}, nil
	}
}

func (s *Stage) reconcileService(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	mode arcologyv1alpha1.ServiceType) (*corev1.Service, error) {
	want := corev1.ServiceTypeClusterIP
	if mode == arcologyv1alpha1.ServiceTypeLoadBalancer {
		want = corev1.ServiceTypeLoadBalancer
	}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: ServiceName(vcp), Namespace: vcp.Namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, s.Client, svc, func() error {
		svc.Labels = map[string]string{SelectorLabel: vcp.Name, "app.kubernetes.io/managed-by": "arcology"}
		svc.Spec.Type = want
		svc.Spec.Selector = map[string]string{SelectorLabel: vcp.Name}
		port := corev1.ServicePort{Name: "https", Port: APIServerPort, TargetPort: intstr.FromInt32(APIServerPort), Protocol: corev1.ProtocolTCP}
		if len(svc.Spec.Ports) == 1 && want == corev1.ServiceTypeLoadBalancer {
			port.NodePort = svc.Spec.Ports[0].NodePort // keep the allocated node port
		}
		svc.Spec.Ports = []corev1.ServicePort{port}
		if want == corev1.ServiceTypeLoadBalancer && vcp.Spec.Network.Address != "" {
			if svc.Annotations == nil {
				svc.Annotations = map[string]string{}
			}
			svc.Annotations[MetalLBAddressAnnotation] = vcp.Spec.Network.Address
		} else {
			delete(svc.Annotations, MetalLBAddressAnnotation)
		}
		return controllerutil.SetControllerReference(vcp, svc, s.Scheme)
	})
	return svc, err
}

func (s *Stage) route(vcp *arcologyv1alpha1.VirtualizedControlPlane) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(TraefikRouteTCP)
	u.SetName(vcp.Name)
	u.SetNamespace(vcp.Namespace)
	return u
}

func (s *Stage) reconcileRoute(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, host string) error {
	u := s.route(vcp)
	_, err := controllerutil.CreateOrUpdate(ctx, s.Client, u, func() error {
		u.SetLabels(map[string]string{SelectorLabel: vcp.Name, "app.kubernetes.io/managed-by": "arcology"})
		if err := unstructured.SetNestedField(u.Object, map[string]any{
			"entryPoints": []any{s.entryPoint()},
			"routes": []any{map[string]any{
				"match":    fmt.Sprintf("HostSNI(`%s`)", host),
				"services": []any{map[string]any{"name": ServiceName(vcp), "port": int64(APIServerPort)}},
			}},
			// Passthrough: the router never terminates TLS, so client certificates reach the apiserver.
			"tls": map[string]any{"passthrough": true},
		}, "spec"); err != nil {
			return err
		}
		return controllerutil.SetControllerReference(vcp, u, s.Scheme)
	})
	return err
}

func (s *Stage) deleteRoute(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) error {
	err := s.Client.Delete(ctx, s.route(vcp))
	if err != nil && !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
		return err
	}
	return nil
}
