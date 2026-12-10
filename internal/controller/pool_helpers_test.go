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

	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/conditions"
)

// makeReadyPool creates (or reuses) an Etcd pool whose Ready condition is True, as the pool
// controller would leave it, so specs about control planes need not run the pool controller.
func makeReadyPool() {
	name, maxTenants := testReadyPool, int32(1000)
	ctx := context.Background()
	pool := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{}
	err := k8sClient.Get(ctx, client.ObjectKey{Name: name}, pool)
	if apierrors.IsNotFound(err) {
		pool = &arcologyv1alpha1.VirtualizedControlPlaneDataStore{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       arcologyv1alpha1.VirtualizedControlPlaneDataStoreSpec{Type: arcologyv1alpha1.DataStoreTypeEtcd, MaxTenants: maxTenants},
		}
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
	} else {
		Expect(err).NotTo(HaveOccurred())
	}
	setPoolReady(pool, true, false)
}

// setPoolReady writes the pool's Ready and Full conditions directly.
func setPoolReady(pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore, ready, full bool) {
	ctx := context.Background()
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pool), pool)).To(Succeed())
	status := metav1.ConditionFalse
	if ready {
		status = metav1.ConditionTrue
	}
	pool.Status.Conditions = nil
	conditions.Set(&pool.Status.Conditions, arcologyv1alpha1.DataStoreReadyCondition, status, "Test", "", pool.Generation, metav1.Now().Time)
	conditions.SetActive(&pool.Status.Conditions, arcologyv1alpha1.DataStoreFullCondition, full, "Test", "", pool.Generation, metav1.Now().Time)
	Expect(k8sClient.Status().Update(ctx, pool)).To(Succeed())
}
