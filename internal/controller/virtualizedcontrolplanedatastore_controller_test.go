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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

var _ = Describe("VirtualizedControlPlaneDataStore Controller", Label("envtest"), func() {
	Context("When reconciling a resource", func() {
		const (
			resourceName = "test-resource"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name: resourceName,
		}
		virtualizedcontrolplanedatastore := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{}

		BeforeEach(func() {
			By("creating the custom resource for the Kind VirtualizedControlPlaneDataStore")
			err := k8sClient.Get(ctx, typeNamespacedName, virtualizedcontrolplanedatastore)
			if err != nil && errors.IsNotFound(err) {
				resource := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{
					ObjectMeta: metav1.ObjectMeta{
						Name: resourceName,
					},
					Spec: arcologyv1alpha1.VirtualizedControlPlaneDataStoreSpec{
						Type:       arcologyv1alpha1.DataStoreTypeEtcd,
						MaxTenants: 10,
					},
				}
				Expect(k8sClient.Create(ctx, resource)).To(Succeed())
			}
		})

		AfterEach(func() {
			// TODO(user): Cleanup logic after each test, like removing the resource instance.
			resource := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())

			By("Cleanup the specific resource instance VirtualizedControlPlaneDataStore")
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		})
		It("should successfully reconcile the resource", func() {
			By("Reconciling the created resource")
			controllerReconciler := &VirtualizedControlPlaneDataStoreReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			// TODO(user): Add more specific assertions depending on your controller's reconciliation logic.
			// Example: If you expect a certain status condition after reconciliation, verify it here.
		})
	})
})
