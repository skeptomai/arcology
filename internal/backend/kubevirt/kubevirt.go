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

package kubevirt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/endpoint"
	"github.com/skeptomai/arcology/internal/guestmanifest"
)

const (
	keyName = "name"
	// TemplateHashAnnotation on a VirtualMachine holds the hash of what it was built from. A VM whose hash differs
	// from the desired one is replaced, one at a time.
	TemplateHashAnnotation = "arcology.skeptomai.com/template-hash"
	// VersionAnnotation records the Kubernetes version the VM runs, for Observe.
	VersionAnnotation = "arcology.skeptomai.com/version"
	// ProgressDeadline is how long a replacement VM may take to become ready before the rollout is reported as failed.
	ProgressDeadline = 180 * time.Second
	// GuestMemoryFloor is added to the components' memory for the guest operating system.
	GuestMemoryFloor = 384 << 20
	// MemoryLimitFactor turns a memory request into the share of guest memory a component may use (as in the Kata backend).
	MemoryLimitFactor  = 4
	apiserverPort      = 6443
	configShare        = "guest-config"
	apiserverComponent = "kube-apiserver"
)

// VMGVK is the KubeVirt VirtualMachine kind. Objects are handled as unstructured so the project takes no dependency on
// the KubeVirt Go module.
var VMGVK = schema.GroupVersionKind{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine"}

// Backend implements backend.Backend with one VirtualMachine per replica.
type Backend struct {
	Client client.Client
	Scheme *runtime.Scheme
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

var _ backend.Backend = (*Backend)(nil)

func (b *Backend) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// Name implements backend.Backend.
func (b *Backend) Name() string { return string(arcologyv1alpha1.BackendKubeVirt) }

// Capabilities implements backend.Backend. Material delivered by virtiofs reaches a running guest without a restart; with
// CloudInit delivery Deliver reports that a restart is needed, so the core rolls instead. An upgrade replaces VMs. Live
// migration is requested through the eviction strategy and only happens where the lab's storage allows it.
func (b *Backend) Capabilities() backend.Capabilities {
	return backend.Capabilities{LiveMaterialUpdate: true, InPlaceUpgrade: false, LiveMigration: true}
}

// Validate implements backend.Backend.
func (b *Backend) Validate(vcp *arcologyv1alpha1.VirtualizedControlPlane) field.ErrorList {
	var errs field.ErrorList
	v := vcp.Spec.Virtualization
	path := field.NewPath("spec", "virtualization")
	if v.Backend != arcologyv1alpha1.BackendKubeVirt {
		errs = append(errs, field.Invalid(path.Child("backend"), v.Backend, "not the KubeVirt backend"))
	}
	if v.KubeVirt == nil || v.KubeVirt.Image == "" {
		errs = append(errs, field.Required(path.Child("kubeVirt", "image"), "the guest image is required"))
	}
	return errs
}

// WatchedObjects lists the kinds the controller should watch for this backend's workloads.
func (b *Backend) WatchedObjects() []client.Object {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(VMGVK)
	return []client.Object{u}
}

func vmName(vcp *arcologyv1alpha1.VirtualizedControlPlane, i int) string {
	return fmt.Sprintf("%s-cp-%d", vcp.Name, i)
}

func configName(vcp *arcologyv1alpha1.VirtualizedControlPlane) string {
	return vcp.Name + "-guest-config"
}

func labels(vcp *arcologyv1alpha1.VirtualizedControlPlane) map[string]string {
	return map[string]string{endpoint.SelectorLabel: vcp.Name, "app.kubernetes.io/managed-by": "arcology"}
}

// guestImage is the guest image for a Kubernetes version. An image reference with no tag or digest is a repository, and the
// version is its tag (one image per version, so an upgrade changes the image); a reference with a tag or digest is used as
// given, which pins it.
func guestImage(vcp *arcologyv1alpha1.VirtualizedControlPlane, version string) string {
	kv := vcp.Spec.Virtualization.KubeVirt
	if kv == nil {
		return ""
	}
	img := kv.Image
	last := img[strings.LastIndex(img, "/")+1:]
	if strings.Contains(last, ":") || strings.Contains(img, "@") {
		return img
	}
	return img + ":" + version
}

// pullPolicy is how the VM's disk and kernel images are pulled. A tag can be rebuilt, so tags are pulled on every start;
// only a digest-pinned reference may come from a node's cache.
func pullPolicy(image string) string {
	if strings.Contains(image, "@") {
		return "IfNotPresent"
	}
	return "Always"
}

// ClusterDomain is the management cluster's DNS domain.
const ClusterDomain = "cluster.local"

// dnsSearch is the search list a pod in the control plane's namespace has. A guest does not get it from DHCP, and the datastore's
// Service names end in .svc, so without it they do not resolve.
func dnsSearch(vcp *arcologyv1alpha1.VirtualizedControlPlane) []string {
	return []string{vcp.Namespace + ".svc." + ClusterDomain, "svc." + ClusterDomain, ClusterDomain}
}

// advertiseAddress is the cluster IP of the tenant's apiserver Service.
func (b *Backend) advertiseAddress(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) (string, error) {
	svc := &corev1.Service{}
	if err := b.Client.Get(ctx, client.ObjectKey{Namespace: vcp.Namespace, Name: endpoint.ServiceName(vcp)}, svc); err != nil {
		return "", fmt.Errorf("read the apiserver Service for the advertise address: %w", err)
	}
	if ip := svc.Spec.ClusterIP; ip != "" && ip != corev1.ClusterIPNone {
		return ip, nil
	}
	return "", fmt.Errorf("the apiserver Service %s has no cluster IP yet", svc.Name)
}

// withAdvertiseAddress returns the spec with --advertise-address=<ip> added to the kube-apiserver, unless the spec sets one already.
// The caller's spec is not modified.
func withAdvertiseAddress(spec backend.ControlPlaneSpec, ip string) backend.ControlPlaneSpec {
	out := spec
	out.Components = make([]backend.ComponentSpec, len(spec.Components))
	for i, c := range spec.Components {
		out.Components[i] = c
		if c.Name != apiserverComponent || slices.ContainsFunc(c.Args, func(a string) bool { return strings.HasPrefix(a, "--advertise-address") }) {
			continue
		}
		out.Components[i].Args = append(slices.Clone(c.Args), "--advertise-address="+ip)
	}
	return out
}

// delivery is the material delivery mode of vcp.
func delivery(vcp *arcologyv1alpha1.VirtualizedControlPlane) arcologyv1alpha1.MaterialDelivery {
	if k := vcp.Spec.Virtualization.KubeVirt; k != nil && k.MaterialDelivery != "" {
		return k.MaterialDelivery
	}
	return "VirtioFS"
}

// guestMemory sizes the guest: a floor for the operating system plus each component's memory limit (its own, or
// MemoryLimitFactor times its request).
func guestMemory(spec backend.ControlPlaneSpec) int64 {
	total := int64(GuestMemoryFloor)
	for _, c := range spec.Components {
		if l, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			total += l.Value()
		} else if r, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
			total += r.Value() * MemoryLimitFactor
		}
	}
	return total
}

// vmTemplate builds the VirtualMachine for replica i, without the template hash.
func vmTemplate(vcp *arcologyv1alpha1.VirtualizedControlPlane, spec backend.ControlPlaneSpec, i int) map[string]any {
	kv := vcp.Spec.Virtualization.KubeVirt
	image := guestImage(vcp, spec.Version)
	liveDelivery := delivery(vcp) != "CloudInit"
	var filesystems, disks, volumes []any
	disks = append(disks, map[string]any{keyName: "rootdisk", "disk": map[string]any{"bus": "virtio"}})
	volumes = append(volumes, map[string]any{keyName: "rootdisk", "containerDisk": map[string]any{"image": image, "imagePullPolicy": pullPolicy(image)}})
	share := func(name string, source map[string]any) {
		volumes = append(volumes, mergeName(name, source))
		if liveDelivery {
			filesystems = append(filesystems, map[string]any{keyName: name, "virtiofs": map[string]any{}})
		} else {
			// CloudInit delivery: the data is attached once, as a read-only disk the guest agent mounts; it never updates.
			disks = append(disks, map[string]any{keyName: name, "serial": name, "disk": map[string]any{"bus": "virtio"}})
		}
	}
	share(configShare, map[string]any{"configMap": map[string]any{keyName: configName(vcp)}})
	for _, m := range spec.Material {
		share(m.Name, map[string]any{"secret": map[string]any{"secretName": m.SecretName}})
	}
	memory := guestMemory(spec)
	devices := map[string]any{
		"disks":      disks,
		"interfaces": []any{map[string]any{keyName: "default", "masquerade": map[string]any{}}},
	}
	if len(filesystems) > 0 {
		devices["filesystems"] = filesystems
	}
	podSpec := map[string]any{
		"domain": map[string]any{
			"cpu":    map[string]any{"cores": int64(1)},
			"memory": map[string]any{"guest": fmt.Sprintf("%dMi", (memory+(1<<20)-1)>>20)},
			"firmware": map[string]any{"kernelBoot": map[string]any{
				"kernelArgs": "console=ttyS0 root=/dev/vda rootfstype=ext4 rw net.ifnames=0",
				"container": map[string]any{
					"image": image, "kernelPath": "/boot/vmlinuz", "initrdPath": "/boot/initrd", "imagePullPolicy": pullPolicy(image)},
			}},
			"devices": devices,
		},
		"networks":                      []any{map[string]any{keyName: "default", "pod": map[string]any{}}},
		"volumes":                       volumes,
		"evictionStrategy":              evictionStrategy(kv),
		"terminationGracePeriodSeconds": int64(30),
	}
	if p := readiness(spec); p != nil {
		podSpec["readinessProbe"] = p
	}
	if kv != nil && len(kv.NodeSelector) > 0 {
		podSpec["nodeSelector"] = toAnyMap(kv.NodeSelector)
	}
	lbl := toAnyMap(labels(vcp))
	lbl["arcology.skeptomai.com/replica"] = fmt.Sprintf("%d", i)
	return map[string]any{
		"spec": map[string]any{
			"runStrategy": "Always",
			"template":    map[string]any{"metadata": map[string]any{"labels": lbl}, "spec": podSpec},
		},
	}
}

// evictionStrategy is the drain behaviour the control plane asked for; the default is to restart the VM elsewhere.
func evictionStrategy(kv *arcologyv1alpha1.KubeVirtSpec) string {
	if kv != nil && kv.EvictionStrategy != "" {
		return kv.EvictionStrategy
	}
	return "None"
}

func mergeName(name string, source map[string]any) map[string]any {
	out := map[string]any{keyName: name}
	maps.Copy(out, source)
	return out
}

func toAnyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// readiness turns the API server's readiness (or liveness) probe into the VM's readiness probe, so the VM is Ready only while
// the apiserver inside it answers: a running VM with a dead apiserver is not Ready (the paper's silent failure).
func readiness(spec backend.ControlPlaneSpec) map[string]any {
	for _, c := range spec.Components {
		if c.Name != "kube-apiserver" {
			continue
		}
		p := c.Probes.Readiness
		if p == nil {
			p = c.Probes.Liveness
		}
		if p == nil {
			return nil
		}
		period := p.PeriodSeconds
		if period == 0 {
			period = 10
		}
		fail := p.FailureThreshold
		if fail == 0 {
			fail = 3
		}
		return map[string]any{
			"httpGet":             map[string]any{"scheme": "HTTPS", "port": int64(p.Port), "path": p.Path},
			"initialDelaySeconds": int64(p.InitialDelaySeconds + 20),
			"periodSeconds":       int64(period),
			"failureThreshold":    int64(fail),
		}
	}
	return nil
}

// materialHash hashes the data of the material marked RestartOnChange (client certificates and kubeconfigs, which the components read
// only at start). When it changes the VMs are replaced one at a time, so rotation needs no downtime; this is the same contract the
// Plain backend meets with its pod template annotation.
func (b *Backend) materialHash(ctx context.Context, ns string, mats []backend.MaterialRef) (string, error) {
	h := sha256.New()
	for _, m := range mats {
		if !m.RestartOnChange {
			continue
		}
		sec := &corev1.Secret{}
		if err := b.Client.Get(ctx, client.ObjectKey{Namespace: ns, Name: m.SecretName}, sec); err != nil {
			if apierrors.IsNotFound(err) { // not there yet: the hash changes when it appears
				_, _ = h.Write([]byte("missing:" + m.Name))
				continue
			}
			return "", fmt.Errorf("read material %s: %w", m.Name, err)
		}
		keys := make([]string, 0, len(sec.Data))
		for k := range sec.Data {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		_, _ = h.Write([]byte(m.Name))
		for _, k := range keys {
			_, _ = h.Write([]byte(k))
			_, _ = h.Write(sec.Data[k])
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// hashOf is the hash of everything a VM is built from: its template and the rendered guest configuration.
func hashOf(tmpl map[string]any, r Rendered, material string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(material))
	b, _ := json.Marshal(tmpl) // map keys are sorted by encoding/json, so this is deterministic
	_, _ = h.Write(b)
	units := make([]string, 0, len(r.Units))
	for k := range r.Units {
		units = append(units, k)
	}
	slices.Sort(units)
	for _, k := range units {
		_, _ = h.Write([]byte(k))
		_, _ = h.Write([]byte(r.Units[k]))
	}
	_, _ = h.Write(r.Manifest)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Reconcile implements backend.Backend: make the guest configuration, the VirtualMachines (one per replica, replaced one
// at a time when their hash changes) and the PodDisruptionBudget match the rendered spec.
func (b *Backend) Reconcile(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	desired backend.ControlPlaneSpec) (backend.WorkloadStatus, error) {
	// The guest sits behind NAT (masquerade), so the address the apiserver would pick for itself is private to the guest and the tenant's
	// own "kubernetes" Service would point at it, unreachable from the workers: CoreDNS and anything else that uses that Service in
	// the tenant breaks. Advertise the tenant endpoint's Service address instead, which is what nodes already reach.
	advertise, err := b.advertiseAddress(ctx, vcp)
	if err != nil {
		return backend.WorkloadStatus{}, err
	}
	desired = withAdvertiseAddress(desired, advertise)
	rendered, err := Render(desired, dnsSearch(vcp)...)
	if err != nil {
		return backend.WorkloadStatus{}, fmt.Errorf("render guest configuration: %w", err)
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: configName(vcp), Namespace: vcp.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, b.Client, cm, func() error {
		cm.Labels = labels(vcp)
		keep := map[string]string{} // keys an operator added for debugging survive the rewrite
		for k, v := range cm.Data {
			if strings.HasPrefix(k, guestmanifest.DebugPrefix) {
				keep[k] = v
			}
		}
		cm.Data = map[string]string{guestmanifest.ManifestFile: string(rendered.Manifest)}
		maps.Copy(cm.Data, rendered.Units)
		maps.Copy(cm.Data, keep)
		return controllerutil.SetControllerReference(vcp, cm, b.Scheme)
	}); err != nil {
		return backend.WorkloadStatus{}, fmt.Errorf("reconcile guest configuration: %w", err)
	}

	existing, err := b.list(ctx, vcp)
	if err != nil {
		return backend.WorkloadStatus{}, err
	}
	byName := map[string]*unstructured.Unstructured{}
	for i := range existing {
		byName[existing[i].GetName()] = &existing[i]
	}
	// Scale down: replicas above the desired count are removed.
	want := map[string]bool{}
	for i := int32(0); i < desired.Replicas; i++ {
		want[vmName(vcp, int(i))] = true
	}
	for name, vm := range byName {
		if !want[name] {
			if err := b.Client.Delete(ctx, vm); err != nil && !apierrors.IsNotFound(err) {
				return backend.WorkloadStatus{}, err
			}
			delete(byName, name)
		}
	}
	// Create what is missing; replace a stale VM only when every other replica exists and is ready (one at a time). A replica that is
	// missing counts as not ready: it may have just been deleted and not yet recreated, and visiting replica 0 before recreating
	// replica 1 must not take the last serving replica down.
	otherNotReady := func(skip string) bool {
		for i := int32(0); i < desired.Replicas; i++ {
			n := vmName(vcp, int(i))
			if n == skip {
				continue
			}
			if vm, ok := byName[n]; !ok || !vmReady(vm) {
				return true
			}
		}
		return false
	}
	var status backend.WorkloadStatus
	// One hash for every replica: the template differs between replicas only by the replica label, which is not part of what
	// a VM is built from.
	material, err := b.materialHash(ctx, vcp.Namespace, desired.Material)
	if err != nil {
		return backend.WorkloadStatus{}, err
	}
	hash := hashOf(vmTemplate(vcp, desired, 0), rendered, material)
	replacing := false // a VM was deleted in this pass; the next stale one waits for it to come back ready
	for i := 0; i < int(desired.Replicas); i++ {
		name := vmName(vcp, i)
		tmpl := vmTemplate(vcp, desired, i)
		vm, ok := byName[name]
		switch {
		case !ok:
			if err := b.create(ctx, vcp, name, tmpl, hash, desired.Version); err != nil {
				return backend.WorkloadStatus{}, err
			}
			replacing = true // a new VM is not ready yet, so no stale VM may be replaced in this pass
		case vm.GetAnnotations()[TemplateHashAnnotation] != hash:
			if desired.Replicas == 1 || (!replacing && !otherNotReady(name)) {
				if err := b.Client.Delete(ctx, vm); err != nil && !apierrors.IsNotFound(err) {
					return backend.WorkloadStatus{}, err
				}
				delete(byName, name) // recreated on the next pass, once it is gone
				replacing = true
			}
		default:
			status.UpdatedReplicas++
		}
		if vm, ok := byName[name]; ok && vmReady(vm) {
			status.ReadyReplicas++
		}
	}

	pdb := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: vcp.Name + "-controlplane", Namespace: vcp.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, b.Client, pdb, func() error {
		pdb.Labels = labels(vcp)
		pdb.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{endpoint.SelectorLabel: vcp.Name}}
		// An integer minAvailable: the budget cannot use maxUnavailable here, because the pods' controller (the VirtualMachineInstance)
		// has no scale subresource. One replica may be disrupted at a time; with a single replica a drain is still allowed.
		minAvailable := intstr.FromInt32(max(desired.Replicas-1, 0))
		pdb.Spec.MinAvailable = &minAvailable
		pdb.Spec.MaxUnavailable = nil
		return controllerutil.SetControllerReference(vcp, pdb, b.Scheme)
	}); err != nil {
		return backend.WorkloadStatus{}, fmt.Errorf("reconcile PodDisruptionBudget: %w", err)
	}
	return status, nil
}

func (b *Backend) create(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, name string, tmpl map[string]any, hash, version string) error {
	vm := &unstructured.Unstructured{Object: tmpl}
	vm.SetGroupVersionKind(VMGVK)
	vm.SetName(name)
	vm.SetNamespace(vcp.Namespace)
	vm.SetLabels(labels(vcp))
	vm.SetAnnotations(map[string]string{TemplateHashAnnotation: hash, VersionAnnotation: version})
	if err := controllerutil.SetControllerReference(vcp, vm, b.Scheme); err != nil {
		return err
	}
	if err := b.Client.Create(ctx, vm); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create VirtualMachine %s: %w", name, err)
	}
	return nil
}

func (b *Backend) list(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) ([]unstructured.Unstructured, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(schema.GroupVersionKind{Group: VMGVK.Group, Version: VMGVK.Version, Kind: VMGVK.Kind + "List"})
	if err := b.Client.List(ctx, l, client.InNamespace(vcp.Namespace), client.MatchingLabels{endpoint.SelectorLabel: vcp.Name}); err != nil {
		return nil, fmt.Errorf("list VirtualMachines: %w", err)
	}
	return l.Items, nil
}

// vmReady is true when KubeVirt reports the VM ready, which (with the readiness probe) means the apiserver inside answers.
func vmReady(vm *unstructured.Unstructured) bool {
	ready, _, _ := unstructured.NestedBool(vm.Object, "status", "ready")
	return ready && vm.GetDeletionTimestamp().IsZero()
}

// Observe implements backend.Backend.
func (b *Backend) Observe(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) (backend.WorkloadHealth, error) {
	vms, err := b.list(ctx, vcp)
	if err != nil {
		return backend.WorkloadHealth{}, err
	}
	h := backend.WorkloadHealth{VersionReplicas: map[string]int32{}}
	seen := map[string]bool{}
	for i := range vms {
		vm := &vms[i]
		if vmReady(vm) {
			h.Replicas++
			v := vm.GetAnnotations()[VersionAnnotation]
			seen[v] = true
			h.VersionReplicas[v]++
			continue
		}
		// A VM that has not become ready for longer than the deadline is a failed rollout; the others keep serving.
		if age := b.now().Sub(vm.GetCreationTimestamp().Time); age > ProgressDeadline && vm.GetDeletionTimestamp().IsZero() {
			h.RolloutFailed = true
			h.RolloutMessage = fmt.Sprintf("VirtualMachine %s has not become ready after %s", vm.GetName(), age.Round(time.Second))
		}
	}
	h.Running = h.Replicas >= 1
	for v := range seen {
		h.Versions = append(h.Versions, v)
	}
	slices.SortFunc(h.Versions, strings.Compare)
	return h, nil
}

// Roll implements backend.Backend. Replacement happens inside Reconcile, one VM at a time; this reports when it has finished.
func (b *Backend) Roll(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, _ backend.RollPlan) (backend.RollProgress, error) {
	vms, err := b.list(ctx, vcp)
	if err != nil {
		return backend.RollProgress{}, err
	}
	want := 1
	if vcp.Spec.Replicas != nil {
		want = int(*vcp.Spec.Replicas)
	}
	var ready int
	hash := ""
	for i := range vms {
		if vmReady(&vms[i]) {
			ready++
		}
		if h := vms[i].GetAnnotations()[TemplateHashAnnotation]; hash == "" {
			hash = h
		} else if h != hash {
			return backend.RollProgress{Done: false, Step: ready}, nil // two hashes: a replacement is in flight
		}
	}
	return backend.RollProgress{Done: len(vms) == want && ready >= want, Step: ready}, nil
}

// Deliver implements backend.Backend. With virtiofs a Secret update reaches the guest by itself; with CloudInit the data
// was fixed at boot, so a restart (a roll) is needed.
func (b *Backend) Deliver(_ context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, changed []backend.MaterialRef) (bool, error) {
	if vcp == nil || len(changed) == 0 {
		return false, nil
	}
	return delivery(vcp) == "CloudInit", nil
}

// Cleanup implements backend.Backend: delete what Reconcile created.
func (b *Backend) Cleanup(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) error {
	vms, err := b.list(ctx, vcp)
	if err != nil {
		return err
	}
	for i := range vms {
		if err := b.Client.Delete(ctx, &vms[i]); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	// The VMs are deleted but may take a while to stop (the guest shuts down). Do not release the finalizer until they are gone, so that
	// deleting the control plane really leaves nothing behind; the controller retries while this returns an error.
	if left, err := b.list(ctx, vcp); err != nil {
		return err
	} else if len(left) > 0 {
		return fmt.Errorf("%d VirtualMachines are still terminating", len(left))
	}
	for _, obj := range []client.Object{
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: configName(vcp), Namespace: vcp.Namespace}},
		&policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: vcp.Name + "-controlplane", Namespace: vcp.Namespace}},
	} {
		if err := b.Client.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}
