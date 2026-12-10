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

// Package datastore defines the DataStoreProvisioner interface from the design and a fake for
// tests. The real drivers arrive in M4 (etcd first, decision D1).
package datastore

import (
	"context"
	"time"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

// Binding says where a tenant apiserver should connect and with what credentials (by Secret name).
type Binding struct {
	Endpoints  []string
	Prefix     string
	SecretName string
	// RotateAt is when the tenant's credentials become due for rotation (zero if they do not
	// expire). Bind is idempotent and rotates when called after this time.
	RotateAt time.Time
}

// PoolHealth is a pool's member health, size against its limit and tenant count.
type PoolHealth struct {
	Healthy        bool
	Tenants        int
	SizeBytes      int64
	SizeLimitBytes int64
	// Alarms are storage-level alarms (for etcd, NOSPACE or CORRUPT); any alarm makes the pool unhealthy.
	Alarms  []string
	Message string
}

// MaintenanceReport says what a maintenance run did and how long each step took.
type MaintenanceReport struct {
	CompactDuration time.Duration
	DefragDurations map[string]time.Duration // by endpoint
}

// Describer is implemented by drivers that can state a control plane's binding without contacting
// the pool. It lets a control plane that is already bound keep being rendered, probed and reported
// truthfully while the controller temporarily cannot reach the pool (static stability): losing the
// controller's access to a pool must not make a serving control plane look down.
type Describer interface {
	Describe(pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore, vcp *arcologyv1alpha1.VirtualizedControlPlane) Binding
}

// Maintainer is implemented by drivers whose pools need routine central maintenance (for etcd,
// compaction and defragmentation, because tenant apiservers run with compaction off).
type Maintainer interface {
	Maintain(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore) (MaintenanceReport, error)
}

// KV is one key and value of a tenant backup.
type KV struct{ Key, Value []byte }

// Backup is a consistent dump of one tenant's keys at a single revision.
type Backup struct {
	Prefix   string
	Revision int64
	KVs      []KV
}

// BackupStore keeps tenant backups. M4 ships an in-memory store for tests; durable storage
// outside the management cluster arrives with M13.
type BackupStore interface {
	Put(ctx context.Context, id string, b Backup) error
	Get(ctx context.Context, id string) (Backup, error)
}

// BackupRef identifies one tenant backup.
type BackupRef struct{ ID string }

// StoreCapabilities lets the core ask what a pool can do instead of assuming it.
type StoreCapabilities struct {
	TenantBackup  bool
	TenantRestore bool
	TenantQuota   bool
}

// Provisioner is the design's DataStoreProvisioner.
type Provisioner interface {
	Type() string
	Bind(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
		vcp *arcologyv1alpha1.VirtualizedControlPlane) (Binding, error)
	Release(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
		vcp *arcologyv1alpha1.VirtualizedControlPlane, policy string) error
	Health(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore) (PoolHealth, error)
	Backup(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
		vcp *arcologyv1alpha1.VirtualizedControlPlane) (BackupRef, error)
	Restore(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
		vcp *arcologyv1alpha1.VirtualizedControlPlane, from BackupRef) error
	Capabilities() StoreCapabilities
}
