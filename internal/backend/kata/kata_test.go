package kata

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/backend"
)

func vcp(k *arcologyv1alpha1.KataSpec) *arcologyv1alpha1.VirtualizedControlPlane {
	return &arcologyv1alpha1.VirtualizedControlPlane{
		ObjectMeta: metav1.ObjectMeta{Name: "t", Namespace: "ns", UID: "uid"},
		Spec:       arcologyv1alpha1.VirtualizedControlPlaneSpec{Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendKata, Kata: k}},
	}
}

func newBackend(t *testing.T) (*Backend, client.Client) {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := arcologyv1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).Build()
	return New(c, s), c
}

func spec(res corev1.ResourceRequirements) backend.ControlPlaneSpec {
	return backend.ControlPlaneSpec{Version: "v1.35.5", Replicas: 1, Components: []backend.ComponentSpec{
		{Name: "kube-apiserver", Image: "k/apiserver:v1.35.5", Resources: res}}}
}

func TestReconcileSelectsTheKataRuntimeAndSizesTheGuest(t *testing.T) {
	b, c := newBackend(t)
	v := vcp(nil)
	req := corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")}}
	if _, err := b.Reconcile(context.Background(), v, spec(req)); err != nil {
		t.Fatal(err)
	}
	d := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "t-controlplane"}, d); err != nil {
		t.Fatal(err)
	}
	ps := d.Spec.Template.Spec
	if ps.RuntimeClassName == nil || *ps.RuntimeClassName != "kata" {
		t.Fatalf("runtimeClassName = %v, want kata", ps.RuntimeClassName)
	}
	got := ps.Containers[0].Resources.Limits[corev1.ResourceMemory]
	if want := resource.MustParse("1Gi"); got.Cmp(want) != 0 {
		t.Fatalf("memory limit = %s, want %s", got.String(), want.String())
	}
}

func TestKataSpecWinsOverDefaults(t *testing.T) {
	b, c := newBackend(t)
	v := vcp(&arcologyv1alpha1.KataSpec{RuntimeClassName: "kata-qemu", NodeSelector: map[string]string{"katacapable": "true"}})
	own := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("300Mi")}}
	if _, err := b.Reconcile(context.Background(), v, spec(own)); err != nil {
		t.Fatal(err)
	}
	d := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "t-controlplane"}, d); err != nil {
		t.Fatal(err)
	}
	ps := d.Spec.Template.Spec
	if *ps.RuntimeClassName != "kata-qemu" {
		t.Fatalf("runtimeClassName = %s", *ps.RuntimeClassName)
	}
	if ps.NodeSelector["katacapable"] != "true" {
		t.Fatalf("nodeSelector = %v", ps.NodeSelector)
	}
	got := ps.Containers[0].Resources.Limits[corev1.ResourceMemory]
	if want := resource.MustParse("300Mi"); got.Cmp(want) != 0 {
		t.Fatalf("operator's limit not kept: %s", got.String())
	}
}

func TestNameValidateCapabilities(t *testing.T) {
	b, _ := newBackend(t)
	if b.Name() != "Kata" {
		t.Fatalf("Name = %s", b.Name())
	}
	if errs := b.Validate(vcp(nil)); len(errs) != 0 {
		t.Fatalf("valid spec rejected: %v", errs)
	}
	plainVCP := vcp(nil)
	plainVCP.Spec.Virtualization.Backend = arcologyv1alpha1.BackendPlain
	if errs := b.Validate(plainVCP); len(errs) == 0 {
		t.Fatal("a Plain spec was accepted by the Kata backend")
	}
	if !b.Capabilities().LiveMaterialUpdate || b.Capabilities().LiveMigration {
		t.Fatalf("capabilities = %+v", b.Capabilities())
	}
}
