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

// Package plain is the unvirtualized backend: one Deployment per control plane whose pods each
// hold all three components (decision D8), a PodDisruptionBudget and topology spread. It exists so
// that every later difference between backends is only the backend.
package plain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/endpoint"
)

const (
	// MaterialHashAnnotation on the pod template holds a hash of the material the components read only at
	// start. When rotation changes it, the Deployment rolls the pods one at a time.
	MaterialHashAnnotation = "arcology.skeptomai.com/material-hash"
	// ProgressDeadlineSeconds is how long a rollout may make no progress before it is reported as failed.
	ProgressDeadlineSeconds = 180
)

// materialHash hashes the data of the material marked RestartOnChange.
func (b *Backend) materialHash(ctx context.Context, ns string, mats []backend.MaterialRef) (string, error) {
	h := sha256.New()
	for _, m := range mats {
		if !m.RestartOnChange {
			continue
		}
		s := &corev1.Secret{}
		if err := b.Client.Get(ctx, client.ObjectKey{Namespace: ns, Name: m.SecretName}, s); err != nil {
			if apierrors.IsNotFound(err) { // not there yet: the pods wait for the volume; the hash changes when it appears
				_, _ = h.Write([]byte("missing:" + m.Name))
				continue
			}
			return "", fmt.Errorf("read material %s: %w", m.Name, err)
		}
		keys := make([]string, 0, len(s.Data))
		for k := range s.Data {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		_, _ = h.Write([]byte(m.Name))
		for _, k := range keys {
			_, _ = h.Write([]byte(k))
			_, _ = h.Write(s.Data[k])
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// Backend implements backend.Backend with plain pods.
type Backend struct {
	Client client.Client
	Scheme *runtime.Scheme
	// Kind is the backend this instance answers for; the zero value means Plain. The Kata backend reuses
	// everything here and differs only in how the pod is shaped (see Shape), because a Kata pod is an
	// ordinary pod with a RuntimeClass.
	Kind arcologyv1alpha1.Backend
	// Shape, when set, adjusts the pod spec after it is built (RuntimeClass, placement, sizing).
	Shape func(vcp *arcologyv1alpha1.VirtualizedControlPlane, spec *corev1.PodSpec)
}

func (b *Backend) kind() arcologyv1alpha1.Backend {
	if b.Kind == "" {
		return arcologyv1alpha1.BackendPlain
	}
	return b.Kind
}

var _ backend.Backend = (*Backend)(nil)

// Name implements backend.Backend.
func (b *Backend) Name() string { return string(b.kind()) }

// Capabilities implements backend.Backend. Mounted Secrets are synced by the kubelet, so material
// reaches a running pod without a restart (about a minute, measured elsewhere [M]); an upgrade
// replaces pods rather than changing them in place; a pod cannot live-migrate.
func (b *Backend) Capabilities() backend.Capabilities {
	return backend.Capabilities{LiveMaterialUpdate: true, InPlaceUpgrade: false, LiveMigration: false}
}

// Validate implements backend.Backend. The Plain backend has no settings of its own.
func (b *Backend) Validate(vcp *arcologyv1alpha1.VirtualizedControlPlane) field.ErrorList {
	var errs field.ErrorList
	v := vcp.Spec.Virtualization
	if v.Backend != b.kind() {
		errs = append(errs, field.Invalid(field.NewPath("spec", "virtualization", "backend"), v.Backend, "not the "+string(b.kind())+" backend"))
	}
	return errs
}

// Name of the workload objects.
func workloadName(vcp *arcologyv1alpha1.VirtualizedControlPlane) string {
	return vcp.Name + "-controlplane"
}

func labels(vcp *arcologyv1alpha1.VirtualizedControlPlane) map[string]string {
	return map[string]string{endpoint.SelectorLabel: vcp.Name, "app.kubernetes.io/managed-by": "arcology"}
}

// Reconcile implements backend.Backend: make the Deployment and PodDisruptionBudget match the
// rendered spec. It is idempotent and touches only objects owned by vcp.
func (b *Backend) Reconcile(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	desired backend.ControlPlaneSpec) (backend.WorkloadStatus, error) {
	hash, err := b.materialHash(ctx, vcp.Namespace, desired.Material)
	if err != nil {
		return backend.WorkloadStatus{}, err
	}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: workloadName(vcp), Namespace: vcp.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, b.Client, dep, func() error {
		dep.Labels = labels(vcp)
		dep.Spec.Replicas = &desired.Replicas
		dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{endpoint.SelectorLabel: vcp.Name}}
		// One extra replica is created before an old one is removed, and (by default) none may be missing:
		// the old version keeps serving while a new one starts, and a bad new version never replaces it.
		maxUnavailable := intstr.FromInt32(0)
		if vcp.Spec.Upgrade.MaxUnavailable != nil {
			maxUnavailable = intstr.FromInt32(*vcp.Spec.Upgrade.MaxUnavailable)
		}
		maxSurge := intstr.FromInt32(1)
		dep.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDeployment{MaxUnavailable: &maxUnavailable, MaxSurge: &maxSurge}}
		deadline := int32(ProgressDeadlineSeconds)
		dep.Spec.ProgressDeadlineSeconds = &deadline
		dep.Spec.Template = podTemplate(vcp, desired)
		if b.Shape != nil {
			b.Shape(vcp, &dep.Spec.Template.Spec)
		}
		if dep.Spec.Template.Annotations == nil {
			dep.Spec.Template.Annotations = map[string]string{}
		}
		dep.Spec.Template.Annotations[MaterialHashAnnotation] = hash
		return controllerutil.SetControllerReference(vcp, dep, b.Scheme)
	}); err != nil {
		return backend.WorkloadStatus{}, fmt.Errorf("reconcile Deployment: %w", err)
	}

	pdb := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: workloadName(vcp), Namespace: vcp.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, b.Client, pdb, func() error {
		pdb.Labels = labels(vcp)
		pdb.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{endpoint.SelectorLabel: vcp.Name}}
		// One replica may be disrupted at a time. With a single replica this still lets a node drain
		// proceed (the control plane is briefly down); a stricter budget would block drains forever.
		one := intstr.FromInt32(1)
		pdb.Spec.MaxUnavailable = &one
		return controllerutil.SetControllerReference(vcp, pdb, b.Scheme)
	}); err != nil {
		return backend.WorkloadStatus{}, fmt.Errorf("reconcile PodDisruptionBudget: %w", err)
	}
	return statusOf(dep), nil
}

func statusOf(d *appsv1.Deployment) backend.WorkloadStatus {
	return backend.WorkloadStatus{ReadyReplicas: d.Status.ReadyReplicas, UpdatedReplicas: d.Status.UpdatedReplicas}
}

func podTemplate(vcp *arcologyv1alpha1.VirtualizedControlPlane, spec backend.ControlPlaneSpec) corev1.PodTemplateSpec {
	secretOf := map[string]string{}
	for _, m := range spec.Material {
		secretOf[m.Name] = m.SecretName
	}
	var volumes []corev1.Volume
	seen := map[string]bool{}
	containers := make([]corev1.Container, 0, len(spec.Components))
	for _, c := range spec.Components {
		ctr := corev1.Container{Name: c.Name, Image: c.Image, Command: c.Command, Args: c.Args, Resources: c.Resources}
		for _, e := range c.Env {
			ctr.Env = append(ctr.Env, corev1.EnvVar{Name: e.Name, Value: e.Value})
		}
		for _, p := range c.Ports {
			ctr.Ports = append(ctr.Ports, corev1.ContainerPort{Name: p.Name, ContainerPort: p.Port})
		}
		ctr.StartupProbe = probe(c.Probes.Startup)
		ctr.LivenessProbe = probe(c.Probes.Liveness)
		ctr.ReadinessProbe = probe(c.Probes.Readiness)
		for _, m := range c.Mounts {
			// One volume per (material, key set), so a component that sees only some keys gets only those.
			vol := "m-" + m.Material
			if len(m.Keys) > 0 {
				vol += "-limited"
			}
			if !seen[vol] {
				seen[vol] = true
				v := corev1.Volume{Name: vol, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secretOf[m.Material]}}}
				for _, k := range m.Keys {
					v.Secret.Items = append(v.Secret.Items, corev1.KeyToPath{Key: k, Path: k})
				}
				volumes = append(volumes, v)
			}
			ctr.VolumeMounts = append(ctr.VolumeMounts, corev1.VolumeMount{Name: vol, MountPath: m.Path, ReadOnly: true})
		}
		containers = append(containers, ctr)
	}
	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: labels(vcp)},
		Spec: corev1.PodSpec{
			Containers: containers,
			Volumes:    volumes,
			// A tenant control plane has no business talking to the management cluster's API.
			NodeSelector:                 plainNodeSelector(vcp),
			AutomountServiceAccountToken: new(false),
			EnableServiceLinks:           new(false),
			TopologySpreadConstraints: []corev1.TopologySpreadConstraint{{
				MaxSkew: 1, TopologyKey: "kubernetes.io/hostname", WhenUnsatisfiable: corev1.ScheduleAnyway,
				LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{endpoint.SelectorLabel: vcp.Name}},
			}},
		},
	}
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func probe(p *backend.Probe) *corev1.Probe {
	if p == nil {
		return nil
	}
	return &corev1.Probe{
		ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: p.Path, Port: intstr.FromInt32(p.Port), Scheme: corev1.URISchemeHTTPS}},
		InitialDelaySeconds: p.InitialDelaySeconds, PeriodSeconds: p.PeriodSeconds, FailureThreshold: p.FailureThreshold,
	}
}

// Observe implements backend.Backend: the workload's health from the Deployment and its pods.
// Running means at least one replica is ready, so the API is being served; whether every replica is
// ready and up to date is reported through Replicas and Versions.
func (b *Backend) Observe(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) (backend.WorkloadHealth, error) {
	dep := &appsv1.Deployment{}
	if err := b.Client.Get(ctx, client.ObjectKey{Namespace: vcp.Namespace, Name: workloadName(vcp)}, dep); err != nil {
		if apierrors.IsNotFound(err) {
			return backend.WorkloadHealth{}, nil
		}
		return backend.WorkloadHealth{}, err
	}
	h := backend.WorkloadHealth{Running: dep.Status.ReadyReplicas >= 1, Replicas: dep.Status.ReadyReplicas}
	for _, c := range dep.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded" {
			h.RolloutFailed, h.RolloutMessage = true, c.Message
		}
	}
	pods := &corev1.PodList{}
	if err := b.Client.List(ctx, pods, client.InNamespace(vcp.Namespace), client.MatchingLabels{endpoint.SelectorLabel: vcp.Name}); err != nil {
		return h, err
	}
	seen := map[string]bool{}
	h.VersionReplicas = map[string]int32{}
	for i := range pods.Items {
		p := &pods.Items[i]
		if !p.DeletionTimestamp.IsZero() || !podReady(p) {
			continue // only replicas that are ready count as "running"; a new pod stuck on a bad image is not
		}
		for _, c := range p.Spec.Containers {
			if c.Name == "kube-apiserver" {
				if _, tag, ok := strings.Cut(c.Image, ":"); ok {
					seen[tag] = true
					h.VersionReplicas[tag]++
				}
			}
		}
	}
	for v := range seen {
		h.Versions = append(h.Versions, v)
	}
	slices.SortFunc(h.Versions, func(x, y string) int { // oldest first
		a, errA := version.ParseGeneric(x)
		c, errB := version.ParseGeneric(y)
		if errA != nil || errB != nil {
			return strings.Compare(x, y)
		}
		switch {
		case a.LessThan(c):
			return -1
		case c.LessThan(a):
			return 1
		}
		return 0
	})
	return h, nil
}

// Roll implements backend.Backend. A rolling update replaces pods one at a time (the Deployment
// strategy), so rolling is Reconcile with the new version; this reports when it has finished. The
// version-skew plan and failure pause are M8.
func (b *Backend) Roll(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane, _ backend.RollPlan) (backend.RollProgress, error) {
	dep := &appsv1.Deployment{}
	if err := b.Client.Get(ctx, client.ObjectKey{Namespace: vcp.Namespace, Name: workloadName(vcp)}, dep); err != nil {
		return backend.RollProgress{}, err
	}
	want := int32(1)
	if dep.Spec.Replicas != nil {
		want = *dep.Spec.Replicas
	}
	return backend.RollProgress{Done: dep.Status.UpdatedReplicas >= want && dep.Status.ReadyReplicas >= want && dep.Status.Replicas == want,
		Step: int(dep.Status.UpdatedReplicas)}, nil
}

// Deliver implements backend.Backend: mounted Secrets reach running pods through the kubelet, so
// no restart is needed.
func (b *Backend) Deliver(context.Context, *arcologyv1alpha1.VirtualizedControlPlane, []backend.MaterialRef) (bool, error) {
	return false, nil
}

// Cleanup implements backend.Backend: delete what Reconcile created. Owner references would do it
// too; deleting explicitly makes the finalizer's work visible and testable.
func (b *Backend) Cleanup(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) error {
	for _, obj := range []client.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: workloadName(vcp), Namespace: vcp.Namespace}},
		&policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: workloadName(vcp), Namespace: vcp.Namespace}},
	} {
		if err := b.Client.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// plainNodeSelector is the operator's placement restriction for the control plane pods, if any.
func plainNodeSelector(vcp *arcologyv1alpha1.VirtualizedControlPlane) map[string]string {
	if p := vcp.Spec.Virtualization.Plain; p != nil && len(p.NodeSelector) > 0 {
		return p.NodeSelector
	}
	return nil
}
