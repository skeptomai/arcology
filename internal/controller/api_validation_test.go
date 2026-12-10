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

package controller

import (
	"context"
	"fmt"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

// These tests run against a real API server (envtest). They check the API conventions the
// design promises: enum values, bounds, immutability, the union rules and cluster scoping.

func validControlPlane(name string) *arcologyv1alpha1.VirtualizedControlPlane {
	return &arcologyv1alpha1.VirtualizedControlPlane{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec: arcologyv1alpha1.VirtualizedControlPlaneSpec{
			Version:        testVersion,
			Virtualization: arcologyv1alpha1.VirtualizationSpec{Backend: arcologyv1alpha1.BackendPlain},
			DataStoreRef:   arcologyv1alpha1.DataStoreRef{Name: testPool},
			Network: arcologyv1alpha1.NetworkSpec{
				PodCIDR:     testPodCIDR,
				ServiceCIDR: testServiceCIDR,
			},
		},
	}
}

var _ = Describe("API validation", Label("envtest"), func() {
	ctx := context.Background()
	n := 0
	next := func(prefix string) string { n++; return fmt.Sprintf("%s-%d", prefix, n) }

	Describe("VirtualizedControlPlane", func() {
		It("accepts a valid object and applies the documented defaults", func() {
			vcp := validControlPlane(next("valid"))
			Expect(k8sClient.Create(ctx, vcp)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, vcp) })
			Expect(vcp.Spec.Network.ServiceType).To(Equal(arcologyv1alpha1.ServiceType("LoadBalancer")))
			Expect(vcp.Spec.Network.NodeConnectivity).To(Equal(arcologyv1alpha1.NodeConnectivityDirect))
			Expect(vcp.Spec.DataStoreRef.DeletePolicy).To(Equal(arcologyv1alpha1.DeletePolicyRetain))
			Expect(vcp.Spec.PKI.Mode).To(Equal(arcologyv1alpha1.PKIModeBuiltIn))
			Expect(vcp.Spec.Upgrade.OnFailure).To(Equal(arcologyv1alpha1.UpgradeFailurePolicy("Pause")))
			Expect(vcp.Spec.Addons.CoreDNS).To(Equal(arcologyv1alpha1.AddonMode("Enabled")))
		})

		DescribeTable("rejects invalid objects",
			func(mutate func(*arcologyv1alpha1.VirtualizedControlPlane), wantSubstring string) {
				vcp := validControlPlane(next("invalid"))
				mutate(vcp)
				err := k8sClient.Create(ctx, vcp)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring(wantSubstring))
			},
			Entry("a lowercase enum value (enums are CamelCase)",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) { v.Spec.Virtualization.Backend = "kata" }, "Unsupported value"),
			Entry("an unknown backend",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) { v.Spec.Virtualization.Backend = "Docker" }, "Unsupported value"),
			Entry("an empty version",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) { v.Spec.Version = "" }, "spec.version"),
			Entry("zero replicas",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) { v.Spec.Replicas = ptr.To[int32](0) }, "spec.replicas"),
			Entry("too many replicas",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) { v.Spec.Replicas = ptr.To[int32](10) }, "spec.replicas"),
			Entry("KubeVirt backend without a kubeVirt block",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) {
					v.Spec.Virtualization.Backend = arcologyv1alpha1.BackendKubeVirt
				}, "kubeVirt is required when backend is KubeVirt"),
			Entry("a plain block on the Kata backend",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) {
					v.Spec.Virtualization.Backend = arcologyv1alpha1.BackendKata
					v.Spec.Virtualization.Plain = &arcologyv1alpha1.PlainSpec{NodeSelector: map[string]string{"a": "b"}}
				}, "plain may only be set when backend is Plain"),
			Entry("a kata block on the Plain backend",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) {
					v.Spec.Virtualization.Kata = &arcologyv1alpha1.KataSpec{}
				}, "kata may only be set when backend is Kata"),
			Entry("a kubeVirt block on the Kata backend",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) {
					v.Spec.Virtualization.Backend = arcologyv1alpha1.BackendKata
					v.Spec.Virtualization.KubeVirt = &arcologyv1alpha1.KubeVirtSpec{Image: "x"}
				}, "kubeVirt may only be set when backend is KubeVirt"),
			Entry("an invalid pod CIDR",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) { v.Spec.Network.PodCIDR = "not-a-cidr" }, "podCIDR must be a valid CIDR"),
			Entry("an invalid endpoint address",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) { v.Spec.Network.Address = "not-an-ip" }, "address must be a valid IP address"),
			Entry("a missing datastore reference",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) { v.Spec.DataStoreRef.Name = "" }, "spec.dataStoreRef.name"),
			Entry("a certificate validity below the minimum",
				func(v *arcologyv1alpha1.VirtualizedControlPlane) {
					v.Spec.PKI.CertificateValiditySeconds = ptr.To[int32](60)
				}, "certificateValiditySeconds"),
		)

		It("makes the backend immutable", func() {
			vcp := validControlPlane(next("immutable-backend"))
			Expect(k8sClient.Create(ctx, vcp)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, vcp) })
			vcp.Spec.Virtualization.Backend = arcologyv1alpha1.BackendKata
			err := k8sClient.Update(ctx, vcp)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("backend is immutable"))
		})

		It("makes the datastore reference immutable", func() {
			vcp := validControlPlane(next("immutable-ds"))
			Expect(k8sClient.Create(ctx, vcp)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, vcp) })
			vcp.Spec.DataStoreRef.Name = "pool-b"
			err := k8sClient.Update(ctx, vcp)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("name is immutable"))
		})
	})

	Describe("VirtualizedControlPlaneDataStore", func() {
		valid := func(name string) *arcologyv1alpha1.VirtualizedControlPlaneDataStore {
			return &arcologyv1alpha1.VirtualizedControlPlaneDataStore{
				ObjectMeta: metav1.ObjectMeta{Name: name},
				Spec: arcologyv1alpha1.VirtualizedControlPlaneDataStoreSpec{
					Type:       arcologyv1alpha1.DataStoreTypeEtcd,
					MaxTenants: 10,
				},
			}
		}

		It("is cluster-scoped and accepts a valid pool", func() {
			ds := valid(next("pool"))
			Expect(k8sClient.Create(ctx, ds)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, ds) })
			Expect(ds.Namespace).To(BeEmpty())
		})

		It("accepts a dedicated pool (maxTenants of 1)", func() {
			ds := valid(next("dedicated"))
			ds.Spec.MaxTenants = 1
			Expect(k8sClient.Create(ctx, ds)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, ds) })
		})

		It("rejects a maxTenants below 1", func() {
			ds := valid(next("zero"))
			ds.Spec.MaxTenants = 0
			Expect(k8sClient.Create(ctx, ds)).ToNot(Succeed())
		})

		It("rejects a dashed or lowercase type", func() {
			ds := valid(next("badtype"))
			ds.Spec.Type = "kine-postgres"
			Expect(k8sClient.Create(ctx, ds)).ToNot(Succeed())
		})

		It("makes the type immutable", func() {
			ds := valid(next("immutable-type"))
			Expect(k8sClient.Create(ctx, ds)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, ds) })
			ds.Spec.Type = arcologyv1alpha1.DataStoreTypeKinePostgres
			err := k8sClient.Update(ctx, ds)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("type is immutable"))
		})
	})

	Describe("sample manifests", func() {
		It("are valid and can be created", func() {
			ds := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{}
			raw, err := os.ReadFile("../../config/samples/arcology_v1alpha1_virtualizedcontrolplanedatastore.yaml")
			Expect(err).NotTo(HaveOccurred())
			Expect(yaml.UnmarshalStrict(raw, ds)).To(Succeed())
			Expect(k8sClient.Create(ctx, ds)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, ds) })

			vcp := &arcologyv1alpha1.VirtualizedControlPlane{}
			raw, err = os.ReadFile("../../config/samples/arcology_v1alpha1_virtualizedcontrolplane.yaml")
			Expect(err).NotTo(HaveOccurred())
			Expect(yaml.UnmarshalStrict(raw, vcp)).To(Succeed())
			Expect(k8sClient.Create(ctx, vcp)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, vcp) })
		})
	})
})
