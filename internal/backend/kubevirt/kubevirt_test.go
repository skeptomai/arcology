package kubevirt

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/guestmanifest"
)

const (
	guestConfigName = "t-guest-config"
	vmZero          = "t-cp-0"
)

var ctx = context.Background()

func newVCP(replicas int32, deliveryMode arcologyv1alpha1.MaterialDelivery) *arcologyv1alpha1.VirtualizedControlPlane {
	return &arcologyv1alpha1.VirtualizedControlPlane{
		ObjectMeta: metav1.ObjectMeta{Name: "t", Namespace: "ns", UID: "uid"},
		Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{
			Replicas: &replicas,
			Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendKubeVirt,
				KubeVirt: &arcologyv1alpha1.KubeVirtSpec{Image: "reg/guest:v1.35.5", MaterialDelivery: deliveryMode,
					NodeSelector: map[string]string{"node-class": "performance"}}},
		},
	}
}

func newSpec(version string, replicas int32) backend.ControlPlaneSpec {
	return backend.ControlPlaneSpec{Version: version, Replicas: replicas,
		Material: []backend.MaterialRef{{Name: "ca", SecretName: "t-ca"}, {Name: "cert", SecretName: "t-cert", RestartOnChange: true}},
		Components: []backend.ComponentSpec{{Name: apiserverName, Command: []string{apiserverName}, Args: []string{"--version-tag=" + version},
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")}},
			Mounts:    []backend.MountRef{{Material: "ca", Path: "/pki/ca", Keys: []string{tlsCrt}}, {Material: "cert", Path: "/pki/cert"}},
			Probes:    backend.Probes{Readiness: &backend.Probe{Path: "/readyz", Port: 6443, PeriodSeconds: 5, FailureThreshold: 3}}}}}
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
	// The endpoint stage has created the tenant's apiserver Service by the time the workload is reconciled.
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: apiserverSecret, Namespace: "ns"}, Spec: corev1.ServiceSpec{ClusterIP: "10.43.0.99"}}
	if err := c.Create(ctx, svc); err != nil {
		t.Fatal(err)
	}
	return &Backend{Client: c, Scheme: s}, c
}

func vms(t *testing.T, c client.Client) []unstructured.Unstructured {
	t.Helper()
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(schema.GroupVersionKind{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachineList"})
	if err := c.List(ctx, l, client.InNamespace("ns")); err != nil {
		t.Fatal(err)
	}
	return l.Items
}

func setReady(t *testing.T, c client.Client, name string, ready bool) {
	t.Helper()
	vm := &unstructured.Unstructured{}
	vm.SetGroupVersionKind(VMGVK)
	if err := c.Get(ctx, client.ObjectKey{Namespace: "ns", Name: name}, vm); err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(vm.Object, ready, "status", "ready"); err != nil {
		t.Fatal(err)
	}
	if err := c.Update(ctx, vm); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileBuildsTheVirtualMachines(t *testing.T) {
	b, c := newBackend(t)
	vcp := newVCP(2, "")
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 2)); err != nil {
		t.Fatal(err)
	}
	got := vms(t, c)
	if len(got) != 2 {
		t.Fatalf("VMs = %d, want 2", len(got))
	}
	vm := got[0]
	if rs, _, _ := unstructured.NestedString(vm.Object, "spec", "runStrategy"); rs != "Always" {
		t.Errorf("runStrategy = %q", rs)
	}
	img, _, _ := unstructured.NestedString(vm.Object, "spec", "template", "spec", "domain", "firmware", "kernelBoot", "container", "image")
	if img != "reg/guest:v1.35.5" {
		t.Errorf("kernelBoot image = %q", img)
	}
	fs, _, _ := unstructured.NestedSlice(vm.Object, "spec", "template", "spec", "domain", "devices", "filesystems")
	if len(fs) != 3 { // guest-config, ca, cert
		t.Errorf("virtiofs filesystems = %d, want 3", len(fs))
	}
	mem, _, _ := unstructured.NestedString(vm.Object, "spec", "template", "spec", "domain", "memory", "guest")
	if mem != "1408Mi" { // 384Mi floor + 4 x 256Mi
		t.Errorf("guest memory = %q, want 1408Mi", mem)
	}
	if ns, _, _ := unstructured.NestedStringMap(vm.Object, "spec", "template", "spec", "nodeSelector"); ns["node-class"] != "performance" {
		t.Errorf("nodeSelector = %v", ns)
	}
	if _, found, _ := unstructured.NestedMap(vm.Object, "spec", "template", "spec", "readinessProbe", "httpGet"); !found {
		t.Error("the VM has no readiness probe; a dead apiserver would not make it not-ready")
	}
	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "ns", Name: guestConfigName}, cm); err != nil || cm.Data["kube-apiserver.service"] == "" || cm.Data["manifest.json"] == "" {
		t.Errorf("guest configuration missing: %v %v", err, cm.Data)
	}
	pdb := &policyv1.PodDisruptionBudget{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "ns", Name: "t-controlplane"}, pdb); err != nil {
		t.Errorf("no PodDisruptionBudget: %v", err)
	} else if pdb.Spec.MaxUnavailable != nil || pdb.Spec.MinAvailable == nil || pdb.Spec.MinAvailable.IntValue() != 1 {
		// maxUnavailable cannot be used: the VirtualMachineInstance has no scale subresource.
		t.Errorf("PDB = %+v, want minAvailable 1 for 2 replicas and no maxUnavailable", pdb.Spec)
	}
}

func TestCloudInitDeliveryAttachesDisksAndNeedsARestart(t *testing.T) {
	b, c := newBackend(t)
	vcp := newVCP(1, "CloudInit")
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 1)); err != nil {
		t.Fatal(err)
	}
	vm := vms(t, c)[0]
	if _, found, _ := unstructured.NestedSlice(vm.Object, "spec", "template", "spec", "domain", "devices", "filesystems"); found {
		t.Error("CloudInit delivery must not use virtiofs")
	}
	disks, _, _ := unstructured.NestedSlice(vm.Object, "spec", "template", "spec", "domain", "devices", "disks")
	if len(disks) != 4 { // rootdisk + config + 2 material
		t.Errorf("disks = %d, want 4", len(disks))
	}
	if restart, _ := b.Deliver(ctx, vcp, []backend.MaterialRef{{Name: "ca"}}); !restart {
		t.Error("CloudInit delivery must report that a restart is needed")
	}
	if restart, _ := b.Deliver(ctx, newVCP(1, ""), []backend.MaterialRef{{Name: "ca"}}); restart {
		t.Error("virtiofs delivery must not need a restart")
	}
}

func TestVersionChangeReplacesOneVMAtATime(t *testing.T) {
	b, c := newBackend(t)
	vcp := newVCP(2, "")
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 2)); err != nil {
		t.Fatal(err)
	}
	setReady(t, c, vmZero, true)
	setReady(t, c, "t-cp-1", true)

	st, err := b.Reconcile(ctx, vcp, newSpec(v1360, 2)) // version change: both VMs are stale
	if err != nil {
		t.Fatal(err)
	}
	if left := vms(t, c); len(left) != 1 {
		t.Fatalf("after the first pass %d VMs remain, want 1 (only one replaced at a time)", len(left))
	}
	if st.UpdatedReplicas != 0 || st.ReadyReplicas != 1 {
		t.Errorf("status = %+v, want 0 updated and 1 ready", st)
	}
	// The replacement is created on the next pass but is not ready, so the other stale VM must be left alone.
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1360, 2)); err != nil {
		t.Fatal(err)
	}
	if left := vms(t, c); len(left) != 2 {
		t.Fatalf("VMs = %d, want 2 (replacement created)", len(left))
	}
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1360, 2)); err != nil {
		t.Fatal(err)
	}
	if left := vms(t, c); len(left) != 2 {
		t.Fatalf("VMs = %d: the second stale VM was replaced while the first replacement was not ready", len(left))
	}
	// When the replacement is ready, the next stale one goes.
	for _, vm := range vms(t, c) {
		if vm.GetAnnotations()[VersionAnnotation] == v1360 {
			setReady(t, c, vm.GetName(), true)
		}
	}
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1360, 2)); err != nil {
		t.Fatal(err)
	}
	if left := vms(t, c); len(left) != 1 {
		t.Fatalf("VMs = %d, want 1 after the second replacement began", len(left))
	}
}

func TestScaleDownRemovesHigherReplicas(t *testing.T) {
	b, c := newBackend(t)
	vcp := newVCP(3, "")
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 3)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 1)); err != nil {
		t.Fatal(err)
	}
	left := vms(t, c)
	if len(left) != 1 || left[0].GetName() != vmZero {
		t.Fatalf("after scale to 1: %d VMs, first %q", len(left), left[0].GetName())
	}
}

func TestObserveAndRoll(t *testing.T) {
	b, c := newBackend(t)
	vcp := newVCP(2, "")
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 2)); err != nil {
		t.Fatal(err)
	}
	b.Now = func() time.Time { return time.Now() }
	// Stamp the creation time as the API server would.
	for _, vm := range vms(t, c) {
		vm.SetCreationTimestamp(metav1.NewTime(time.Now()))
		if err := c.Update(ctx, &vm); err != nil {
			t.Fatal(err)
		}
	}
	setReady(t, c, vmZero, true)
	h, err := b.Observe(ctx, vcp)
	if err != nil {
		t.Fatal(err)
	}
	if !h.Running || h.Replicas != 1 || h.VersionReplicas[v1355] != 1 || h.RolloutFailed {
		t.Errorf("health = %+v", h)
	}
	if p, _ := b.Roll(ctx, vcp, backend.RollPlan{}); p.Done {
		t.Error("Roll reported done with a replica not ready")
	}
	setReady(t, c, "t-cp-1", true)
	if p, _ := b.Roll(ctx, vcp, backend.RollPlan{}); !p.Done {
		t.Error("Roll should be done with both replicas ready on one hash")
	}
	// A VM that stays not ready past the deadline is a failed rollout, while the ready one keeps serving.
	setReady(t, c, "t-cp-1", false)
	b.Now = func() time.Time { return time.Now().Add(ProgressDeadline + time.Minute) }
	h, _ = b.Observe(ctx, vcp)
	if !h.RolloutFailed || !h.Running {
		t.Errorf("health after the deadline = %+v, want RolloutFailed and still Running", h)
	}
}

func TestValidateNameCapabilitiesCleanup(t *testing.T) {
	b, c := newBackend(t)
	if b.Name() != "KubeVirt" {
		t.Errorf("Name = %s", b.Name())
	}
	bad := newVCP(1, "")
	bad.Spec.Virtualization.KubeVirt = nil
	if errs := b.Validate(bad); len(errs) == 0 {
		t.Error("a spec without a guest image was accepted")
	}
	if errs := b.Validate(newVCP(1, "")); len(errs) != 0 {
		t.Errorf("valid spec rejected: %v", errs)
	}
	if !b.Capabilities().LiveMaterialUpdate || b.Capabilities().InPlaceUpgrade {
		t.Errorf("capabilities = %+v", b.Capabilities())
	}
	vcp := newVCP(2, "")
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 2)); err != nil {
		t.Fatal(err)
	}
	if err := b.Cleanup(ctx, vcp); err != nil {
		t.Fatal(err)
	}
	if left := vms(t, c); len(left) != 0 {
		t.Errorf("%d VMs left after cleanup", len(left))
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "ns", Name: guestConfigName}, &corev1.ConfigMap{}); err == nil {
		t.Error("guest configuration left after cleanup")
	}
}

func TestGuestImageIsTheRepositoryTaggedWithTheVersion(t *testing.T) {
	cases := []struct{ image, version, want string }{
		{"reg:5004/arcology/guest", v1355, "reg:5004/arcology/guest:v1.35.5"}, // a registry port is not a tag
		{"reg/guest", v1360, "reg/guest:v1.36.0"},
		{"reg/guest:custom", v1360, "reg/guest:custom"},
		{"reg/guest@sha256:abc", v1360, "reg/guest@sha256:abc"},
	}
	for _, c := range cases {
		vcp := newVCP(1, "")
		vcp.Spec.Virtualization.KubeVirt.Image = c.image
		if got := guestImage(vcp, c.version); got != c.want {
			t.Errorf("guestImage(%q, %s) = %q, want %q", c.image, c.version, got, c.want)
		}
	}
}

func TestPullPolicyPullsTagsAndCachesDigests(t *testing.T) {
	if got := pullPolicy("reg/guest:v1.35.5"); got != "Always" {
		t.Errorf("a tag must be pulled on every start (it can be rebuilt), got %s", got)
	}
	if got := pullPolicy("reg/guest@sha256:abc"); got != "IfNotPresent" {
		t.Errorf("a digest may come from the node cache, got %s", got)
	}
}

func TestGuestConfigCarriesTheSearchDomainsOfThePodNamespace(t *testing.T) {
	b, c := newBackend(t)
	if _, err := b.Reconcile(ctx, newVCP(1, ""), newSpec(v1355, 1)); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "ns", Name: guestConfigName}, cm); err != nil {
		t.Fatal(err)
	}
	if got := cm.Data["manifest.json"]; !strings.Contains(got, `"ns.svc.cluster.local"`) || !strings.Contains(got, `"svc.cluster.local"`) {
		t.Errorf("guest manifest lacks the namespace search domains:\n%s", got)
	}
}

func secret(name, data string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"}, Data: map[string][]byte{"tls.crt": []byte(data)}}
}

// Start-only material (client certificates) rolls the VMs one at a time when it changes; live material (the CA) does not.
func TestRotationOfStartOnlyMaterialReplacesVMsOneAtATime(t *testing.T) {
	b, c := newBackend(t)
	vcp := newVCP(2, "")
	for _, s := range []*corev1.Secret{secret("t-ca", "ca1"), secret("t-cert", "cert1")} {
		if err := c.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	spec := newSpec(v1355, 2) // "ca" is live, "cert" is RestartOnChange
	if _, err := b.Reconcile(ctx, vcp, spec); err != nil {
		t.Fatal(err)
	}
	setReady(t, c, vmZero, true)
	setReady(t, c, "t-cp-1", true)

	// A change to the live material replaces nothing.
	ca := secret("t-ca", "ca2")
	existing := &corev1.Secret{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(ca), existing); err != nil {
		t.Fatal(err)
	}
	existing.Data = ca.Data
	if err := c.Update(ctx, existing); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Reconcile(ctx, vcp, spec); err != nil {
		t.Fatal(err)
	}
	if left := vms(t, c); len(left) != 2 {
		t.Fatalf("a change to live material replaced a VM (%d left)", len(left))
	}

	// A change to the start-only material replaces one VM, not both.
	if err := c.Get(ctx, client.ObjectKey{Namespace: "ns", Name: "t-cert"}, existing); err != nil {
		t.Fatal(err)
	}
	existing.Data = map[string][]byte{"tls.crt": []byte("cert2")}
	if err := c.Update(ctx, existing); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Reconcile(ctx, vcp, spec); err != nil {
		t.Fatal(err)
	}
	if left := vms(t, c); len(left) != 1 {
		t.Fatalf("after rotating start-only material %d VMs remain, want 1 (one replaced at a time)", len(left))
	}
}

func TestCleanupWaitsForVirtualMachinesToBeGone(t *testing.T) {
	b, c := newBackend(t)
	vcp := newVCP(1, "")
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 1)); err != nil {
		t.Fatal(err)
	}
	// Hold the VM as KubeVirt does while the guest shuts down: a finalizer keeps it after the delete request.
	vm := &unstructured.Unstructured{}
	vm.SetGroupVersionKind(VMGVK)
	if err := c.Get(ctx, client.ObjectKey{Namespace: "ns", Name: vmZero}, vm); err != nil {
		t.Fatal(err)
	}
	vm.SetFinalizers([]string{"kubevirt.io/virtualMachineControllerFinalize"})
	if err := c.Update(ctx, vm); err != nil {
		t.Fatal(err)
	}
	if err := b.Cleanup(ctx, vcp); err == nil {
		t.Fatal("Cleanup reported success while a VirtualMachine was still terminating")
	}
	vm = &unstructured.Unstructured{}
	vm.SetGroupVersionKind(VMGVK)
	if err := c.Get(ctx, client.ObjectKey{Namespace: "ns", Name: vmZero}, vm); err != nil {
		t.Fatal(err)
	}
	vm.SetFinalizers(nil)
	if err := c.Update(ctx, vm); err != nil {
		t.Fatal(err)
	}
	if err := b.Cleanup(ctx, vcp); err != nil {
		t.Fatalf("Cleanup failed once the VM was gone: %v", err)
	}
}

// A stale VM must not be replaced while another replica is missing (just deleted and not yet recreated), not only while one exists
// and is not ready. The check used to look only at VMs that exist, and visited replica 0 before recreating replica 1, so both were
// down at once (seen in a rotation run: the Service had no endpoints for about a minute).
func TestStaleVMIsKeptWhileAnotherReplicaIsMissing(t *testing.T) {
	b, c := newBackend(t)
	vcp := newVCP(2, "")
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 2)); err != nil {
		t.Fatal(err)
	}
	setReady(t, c, vmZero, true)
	setReady(t, c, "t-cp-1", true)
	// Replica 1 is gone (it was just replaced and has finished terminating); replica 0 is stale because the configuration changed.
	gone := &unstructured.Unstructured{}
	gone.SetGroupVersionKind(VMGVK)
	gone.SetNamespace("ns")
	gone.SetName("t-cp-1")
	if err := c.Delete(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1360, 2)); err != nil {
		t.Fatal(err)
	}
	items := vms(t, c)
	names := make([]string, 0, len(items))
	for _, vm := range items {
		names = append(names, vm.GetName())
	}
	if !slices.Contains(names, vmZero) {
		t.Fatalf("the stale replica 0 was deleted while replica 1 was missing; VMs now: %v (no replica would be serving)", names)
	}
	if !slices.Contains(names, "t-cp-1") {
		t.Fatalf("the missing replica 1 was not recreated; VMs now: %v", names)
	}
}

// Keys an operator adds for debugging (debug-stop) survive the backend's rewrite of the guest ConfigMap, and do not replace the VMs.
func TestDebugKeysSurviveReconcileAndDoNotReplaceVMs(t *testing.T) {
	b, c := newBackend(t)
	vcp := newVCP(1, "")
	spec := newSpec(v1355, 1)
	if _, err := b.Reconcile(ctx, vcp, spec); err != nil {
		t.Fatal(err)
	}
	setReady(t, c, vmZero, true)
	cm := &corev1.ConfigMap{}
	key := client.ObjectKey{Namespace: "ns", Name: guestConfigName}
	if err := c.Get(ctx, key, cm); err != nil {
		t.Fatal(err)
	}
	cm.Data[guestmanifest.DebugStopFile] = apiserverName
	if err := c.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Reconcile(ctx, vcp, spec); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, key, cm); err != nil {
		t.Fatal(err)
	}
	if cm.Data[guestmanifest.DebugStopFile] != apiserverName {
		t.Errorf("the debug key was lost on reconcile: %v", cm.Data)
	}
	if cm.Data[guestmanifest.ManifestFile] == "" {
		t.Error("the manifest went missing")
	}
	if left := vms(t, c); len(left) != 1 || !vmReady(&left[0]) {
		t.Errorf("a debug key must not replace the VM (%d VMs)", len(left))
	}
}

// The guest is behind NAT: the address the apiserver would pick is private to it, and the tenant's kubernetes Service would point at
// it (seen live as 10.0.2.2:6443, which left CoreDNS not ready and every DNS lookup failing). The apiserver must advertise the
// Service's cluster IP, which the workers reach.
func TestAPIServerAdvertisesTheServiceClusterIP(t *testing.T) {
	b, c := newBackend(t)
	if _, err := b.Reconcile(ctx, newVCP(1, ""), newSpec(v1355, 1)); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "ns", Name: guestConfigName}, cm); err != nil {
		t.Fatal(err)
	}
	if got := cm.Data["kube-apiserver.service"]; !strings.Contains(got, `"--advertise-address=10.43.0.99"`) {
		t.Errorf("the apiserver unit does not advertise the Service IP:\n%s", got)
	}
}

func TestAdvertiseAddressIsNotDuplicatedAndDoesNotChangeTheCallersSpec(t *testing.T) {
	spec := newSpec(v1355, 1)
	out := withAdvertiseAddress(spec, "10.43.0.99")
	if len(spec.Components[0].Args) != len(newSpec(v1355, 1).Components[0].Args) {
		t.Error("the caller's spec was modified")
	}
	again := withAdvertiseAddress(out, "10.43.0.5")
	var n int
	for _, a := range again.Components[0].Args {
		if strings.HasPrefix(a, "--advertise-address") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("--advertise-address appears %d times, want 1 (an existing one is kept)", n)
	}
}

func TestReconcileWaitsForTheEndpointService(t *testing.T) {
	b, c := newBackend(t)
	gone := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: apiserverSecret, Namespace: "ns"}}
	if err := c.Delete(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Reconcile(ctx, newVCP(1, ""), newSpec(v1355, 1)); err == nil {
		t.Fatal("Reconcile succeeded without the apiserver Service, so no advertise address could be set")
	}
	if left := vms(t, c); len(left) != 0 {
		t.Errorf("a VM was created with no advertise address (%d)", len(left))
	}
}

func TestEvictionStrategyDefaultsToRestartAndCanBeChanged(t *testing.T) {
	b, c := newBackend(t)
	vcp := newVCP(1, "")
	if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 1)); err != nil {
		t.Fatal(err)
	}
	get := func() string {
		s, _, _ := unstructured.NestedString(vms(t, c)[0].Object, "spec", "template", "spec", "evictionStrategy")
		return s
	}
	if got := get(); got != "None" {
		t.Fatalf("default eviction strategy = %q, want None (a drain restarts the VM elsewhere; the lab cannot live-migrate)", got)
	}
	vcp.Spec.Virtualization.KubeVirt.EvictionStrategy = "LiveMigrateIfPossible"
	for range 2 { // a changed template replaces the VM: the old one goes first, the new one is created on the next pass
		if _, err := b.Reconcile(ctx, vcp, newSpec(v1355, 1)); err != nil {
			t.Fatal(err)
		}
	}
	if got := get(); got != "LiveMigrateIfPossible" {
		t.Fatalf("eviction strategy = %q after asking for LiveMigrateIfPossible", got)
	}
}
