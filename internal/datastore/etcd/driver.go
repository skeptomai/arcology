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

// Package etcd is the shared-etcd datastore driver (decision D1). Tenants are separated by a
// client certificate whose CN names an etcd user, whose role is limited to the tenant's key prefix.
// Everything goes through etcd's gRPC client: the JSON gateway ignores certificate authentication
// (experiment 37).
package etcd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/datastore"
	"github.com/skeptomai/arcology/internal/pki"
)

// Keys of the pool credentials Secret named by spec.credentialsSecretRef. The operator creates it:
// the CA is the one etcd trusts for client certificates (the driver issues tenant certificates from
// it) and root is an etcd user with the root role.
const (
	KeyCA      = "ca.crt"
	KeyCAKey   = "ca.key"
	KeyRootCrt = "root.crt"
	KeyRootKey = "root.key"
)

const (
	tenantPrefixRoot = "/tenants/"
	pageSize         = 500
	txnBatch         = 100 // etcd's default --max-txn-ops is 128
)

// TenantName is the certificate CN, etcd user and etcd role of a control plane.
func TenantName(vcp *arcologyv1alpha1.VirtualizedControlPlane) string {
	return "tenant-" + vcp.Namespace + "-" + vcp.Name
}

// TenantPrefix is the key prefix a control plane's apiserver must use as --etcd-prefix (without
// the trailing slash); the role grants readwrite on the prefix plus a slash.
func TenantPrefix(vcp *arcologyv1alpha1.VirtualizedControlPlane) string {
	return tenantPrefixRoot + vcp.Namespace + "/" + vcp.Name
}

// CredentialsSecretName is the Secret, in the control plane's namespace, holding its client
// certificate, key and the pool CA.
func CredentialsSecretName(vcp *arcologyv1alpha1.VirtualizedControlPlane) string {
	return vcp.Name + "-datastore"
}

// Driver implements datastore.Provisioner and datastore.Maintainer for etcd pools.
type Driver struct {
	Client  client.Client
	Scheme  *runtime.Scheme
	Backups datastore.BackupStore
	// Now is the clock for certificate issuance; nil means time.Now.
	Now func() time.Time
	// DialTimeout bounds connecting to the pool; zero means five seconds.
	DialTimeout time.Duration
}

var (
	_ datastore.Provisioner = (*Driver)(nil)
	_ datastore.Maintainer  = (*Driver)(nil)
	_ datastore.Describer   = (*Driver)(nil)
)

func (d *Driver) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// Describe implements datastore.Describer: where the tenant connects, without contacting etcd.
func (d *Driver) Describe(pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore, vcp *arcologyv1alpha1.VirtualizedControlPlane) datastore.Binding {
	return datastore.Binding{Endpoints: pool.Spec.Endpoints, Prefix: TenantPrefix(vcp), SecretName: CredentialsSecretName(vcp)}
}

// Type implements datastore.Provisioner.
func (d *Driver) Type() string { return string(arcologyv1alpha1.DataStoreTypeEtcd) }

// Capabilities implements datastore.Provisioner. Per-tenant restore works on shared etcd
// (measured in experiment 37), so it is reported; per-tenant size quotas do not exist.
func (d *Driver) Capabilities() datastore.StoreCapabilities {
	return datastore.StoreCapabilities{TenantBackup: true, TenantRestore: true, TenantQuota: false}
}

type poolCreds struct {
	ca     *pki.KeyCert
	rootTL *tls.Config
}

func (d *Driver) credentials(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore) (*poolCreds, error) {
	ref := pool.Spec.CredentialsSecretRef
	if ref == nil {
		return nil, errors.New("pool has no credentialsSecretRef")
	}
	sec := &corev1.Secret{}
	if err := d.Client.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, sec); err != nil {
		return nil, fmt.Errorf("read pool credentials: %w", err)
	}
	ca, err := pki.ParseKeyCert(sec.Data[KeyCA], sec.Data[KeyCAKey])
	if err != nil {
		return nil, fmt.Errorf("pool CA (%s, %s): %w", KeyCA, KeyCAKey, err)
	}
	rootCert, err := tls.X509KeyPair(sec.Data[KeyRootCrt], sec.Data[KeyRootKey])
	if err != nil {
		return nil, fmt.Errorf("pool root credentials (%s, %s): %w", KeyRootCrt, KeyRootKey, err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	return &poolCreds{ca: ca, rootTL: &tls.Config{Certificates: []tls.Certificate{rootCert}, RootCAs: roots, MinVersion: tls.VersionTLS12}}, nil
}

func (d *Driver) connect(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore) (*clientv3.Client, *poolCreds, error) {
	creds, err := d.credentials(ctx, pool)
	if err != nil {
		return nil, nil, err
	}
	if len(pool.Spec.Endpoints) == 0 {
		return nil, nil, errors.New("pool has no endpoints")
	}
	timeout := d.DialTimeout
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	cli, err := clientv3.New(clientv3.Config{Endpoints: pool.Spec.Endpoints, TLS: creds.rootTL, DialTimeout: timeout, Context: ctx})
	if err != nil {
		return nil, nil, fmt.Errorf("connect to pool: %w", err)
	}
	return cli, creds, nil
}

// Bind implements datastore.Provisioner. It is idempotent and safe to call concurrently for
// different control planes: every step either creates or confirms.
func (d *Driver) Bind(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
	vcp *arcologyv1alpha1.VirtualizedControlPlane) (datastore.Binding, error) {
	cli, creds, err := d.connect(ctx, pool)
	if err != nil {
		return datastore.Binding{}, err
	}
	defer func() { _ = cli.Close() }()

	name, prefix := TenantName(vcp), TenantPrefix(vcp)+"/"
	if _, err := cli.UserAddWithOptions(ctx, name, "", &clientv3.UserAddOptions{NoPassword: true}); err != nil && !errors.Is(err, rpctypes.ErrUserAlreadyExist) {
		return datastore.Binding{}, fmt.Errorf("add etcd user: %w", err)
	}
	if _, err := cli.RoleAdd(ctx, name); err != nil && !errors.Is(err, rpctypes.ErrRoleAlreadyExist) {
		return datastore.Binding{}, fmt.Errorf("add etcd role: %w", err)
	}
	if _, err := cli.RoleGrantPermission(ctx, name, prefix, clientv3.GetPrefixRangeEnd(prefix), clientv3.PermissionType(clientv3.PermReadWrite)); err != nil {
		return datastore.Binding{}, fmt.Errorf("grant etcd role permission: %w", err)
	}
	if _, err := cli.UserGrantRole(ctx, name, name); err != nil {
		return datastore.Binding{}, fmt.Errorf("grant etcd role to user: %w", err)
	}

	rotateAt, err := d.ensureCredentials(ctx, creds, vcp)
	if err != nil {
		return datastore.Binding{}, err
	}
	return datastore.Binding{Endpoints: pool.Spec.Endpoints, Prefix: TenantPrefix(vcp), SecretName: CredentialsSecretName(vcp), RotateAt: rotateAt}, nil
}

func (d *Driver) ensureCredentials(ctx context.Context, creds *poolCreds, vcp *arcologyv1alpha1.VirtualizedControlPlane) (time.Time, error) {
	validity, before := pki.Durations(vcp.Spec.PKI)
	now := d.now()
	key := client.ObjectKey{Namespace: vcp.Namespace, Name: CredentialsSecretName(vcp)}
	existing := &corev1.Secret{}
	err := d.Client.Get(ctx, key, existing)
	if err != nil && !apierrors.IsNotFound(err) {
		return time.Time{}, err
	}
	exists := err == nil
	if exists {
		if kc, perr := pki.ParseKeyCert(existing.Data[corev1.TLSCertKey], existing.Data[corev1.TLSPrivateKeyKey]); perr == nil &&
			kc.Cert.Subject.CommonName == TenantName(vcp) && kc.Cert.CheckSignatureFrom(creds.ca.Cert) == nil &&
			!pki.RotationDue(kc.Cert, now, before) {
			return pki.RotationTime(kc.Cert, before), nil
		}
	}
	kc, err := pki.IssueLeaf(creds.ca, pki.LeafSpec{CommonName: TenantName(vcp), Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, now, validity)
	if err != nil {
		return time.Time{}, err
	}
	data := map[string][]byte{KeyCA: creds.ca.CertPEM, corev1.TLSCertKey: kc.CertPEM, corev1.TLSPrivateKeyKey: kc.KeyPEM}
	if !exists {
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "arcology"}}, Type: corev1.SecretTypeTLS, Data: data}
		if err := controllerutil.SetControllerReference(vcp, sec, d.Scheme); err != nil {
			return time.Time{}, err
		}
		if err := d.Client.Create(ctx, sec); err != nil {
			return time.Time{}, err
		}
	} else {
		existing.Data = data
		if err := d.Client.Update(ctx, existing); err != nil {
			return time.Time{}, err
		}
	}
	return pki.RotationTime(kc.Cert, before), nil
}

// Release implements datastore.Provisioner: it revokes the tenant's access (deleting its etcd user
// and role) and removes the credentials Secret; it deletes the tenant's data only when policy is
// Delete. A certificate already issued stops working because its user no longer exists.
func (d *Driver) Release(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
	vcp *arcologyv1alpha1.VirtualizedControlPlane, policy string) error {
	cli, _, err := d.connect(ctx, pool)
	if err != nil {
		return err
	}
	defer func() { _ = cli.Close() }()
	name := TenantName(vcp)
	if policy == string(arcologyv1alpha1.DeletePolicyDelete) {
		prefix := TenantPrefix(vcp) + "/"
		if _, err := cli.Delete(ctx, prefix, clientv3.WithPrefix()); err != nil {
			return fmt.Errorf("delete tenant data: %w", err)
		}
	}
	if _, err := cli.UserDelete(ctx, name); err != nil && !errors.Is(err, rpctypes.ErrUserNotFound) {
		return fmt.Errorf("delete etcd user: %w", err)
	}
	if _, err := cli.RoleDelete(ctx, name); err != nil && !errors.Is(err, rpctypes.ErrRoleNotFound) {
		return fmt.Errorf("delete etcd role: %w", err)
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: CredentialsSecretName(vcp), Namespace: vcp.Namespace}}
	if err := d.Client.Delete(ctx, sec); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// Health implements datastore.Provisioner: member reachability, alarms and database size.
func (d *Driver) Health(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore) (datastore.PoolHealth, error) {
	cli, _, err := d.connect(ctx, pool)
	if err != nil {
		return datastore.PoolHealth{}, err
	}
	defer func() { _ = cli.Close() }()
	h := datastore.PoolHealth{Healthy: true}
	if pool.Spec.SizeLimitBytes != nil {
		h.SizeLimitBytes = *pool.Spec.SizeLimitBytes
	}
	var down []string
	for _, ep := range pool.Spec.Endpoints {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		st, err := cli.Status(sctx, ep)
		cancel()
		if err != nil {
			down = append(down, ep)
			continue
		}
		h.SizeBytes = max(h.SizeBytes, st.DbSize)
	}
	if len(down) > 0 {
		h.Healthy = false
		h.Message = "unreachable members: " + strings.Join(down, ", ")
	}
	if al, err := cli.AlarmList(ctx); err == nil {
		for _, a := range al.Alarms {
			h.Alarms = append(h.Alarms, a.Alarm.String())
		}
		if len(h.Alarms) > 0 {
			h.Healthy = false
			h.Message = strings.TrimSpace(h.Message + " alarms: " + strings.Join(h.Alarms, ", "))
		}
	} else {
		h.Healthy = false
		h.Message = strings.TrimSpace(h.Message + " alarm list failed: " + err.Error())
	}
	if ul, err := cli.UserList(ctx); err == nil {
		for _, u := range ul.Users {
			if strings.HasPrefix(u, "tenant-") {
				h.Tenants++
			}
		}
	}
	return h, nil
}

// Maintain implements datastore.Maintainer: compact all history up to the current revision, then
// defragment each member one at a time. Tenant apiservers run with compaction off
// (--etcd-compaction-interval=0), so this is the only compaction the pool gets.
func (d *Driver) Maintain(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore) (datastore.MaintenanceReport, error) {
	rep := datastore.MaintenanceReport{DefragDurations: map[string]time.Duration{}}
	cli, _, err := d.connect(ctx, pool)
	if err != nil {
		return rep, err
	}
	defer func() { _ = cli.Close() }()
	start := time.Now()
	cur, err := cli.Get(ctx, "/", clientv3.WithLimit(1), clientv3.WithKeysOnly())
	if err != nil {
		return rep, fmt.Errorf("read current revision: %w", err)
	}
	if _, err := cli.Compact(ctx, cur.Header.Revision, clientv3.WithCompactPhysical()); err != nil && !strings.Contains(err.Error(), "required revision has been compacted") {
		return rep, fmt.Errorf("compact: %w", err)
	}
	rep.CompactDuration = time.Since(start)
	for _, ep := range pool.Spec.Endpoints {
		s := time.Now()
		if _, err := cli.Defragment(ctx, ep); err != nil {
			return rep, fmt.Errorf("defragment %s: %w", ep, err)
		}
		rep.DefragDurations[ep] = time.Since(s)
	}
	return rep, nil
}

// Backup implements datastore.Provisioner: a consistent dump of the tenant's keys at one revision,
// taken through the gRPC client and handed to the BackupStore.
func (d *Driver) Backup(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
	vcp *arcologyv1alpha1.VirtualizedControlPlane) (datastore.BackupRef, error) {
	if d.Backups == nil {
		return datastore.BackupRef{}, errors.New("no backup store configured")
	}
	cli, _, err := d.connect(ctx, pool)
	if err != nil {
		return datastore.BackupRef{}, err
	}
	defer func() { _ = cli.Close() }()
	prefix := TenantPrefix(vcp) + "/"
	end := clientv3.GetPrefixRangeEnd(prefix)
	b := datastore.Backup{Prefix: prefix}
	key := prefix
	for {
		opts := []clientv3.OpOption{clientv3.WithRange(end), clientv3.WithLimit(pageSize)}
		if b.Revision != 0 {
			opts = append(opts, clientv3.WithRev(b.Revision)) // pin later pages to the first page's revision
		}
		resp, err := cli.Get(ctx, key, opts...)
		if err != nil {
			return datastore.BackupRef{}, fmt.Errorf("dump tenant data: %w", err)
		}
		if b.Revision == 0 {
			b.Revision = resp.Header.Revision
		}
		for _, kv := range resp.Kvs {
			b.KVs = append(b.KVs, datastore.KV{Key: kv.Key, Value: kv.Value})
		}
		if !resp.More || len(resp.Kvs) == 0 {
			break
		}
		key = string(resp.Kvs[len(resp.Kvs)-1].Key) + "\x00"
	}
	id := fmt.Sprintf("%s-r%d-%d", TenantName(vcp), b.Revision, d.now().Unix())
	if err := d.Backups.Put(ctx, id, b); err != nil {
		return datastore.BackupRef{}, err
	}
	return datastore.BackupRef{ID: id}, nil
}

// Restore implements datastore.Provisioner: replace the tenant's whole key range with the backup.
// The caller must have stopped the tenant's apiserver first; the replacement is not atomic across
// batches. Leases are not restored, so keys that had a TTL (for example Events) no longer expire.
func (d *Driver) Restore(ctx context.Context, pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore,
	vcp *arcologyv1alpha1.VirtualizedControlPlane, from datastore.BackupRef) error {
	if d.Backups == nil {
		return errors.New("no backup store configured")
	}
	b, err := d.Backups.Get(ctx, from.ID)
	if err != nil {
		return err
	}
	prefix := TenantPrefix(vcp) + "/"
	if b.Prefix != prefix {
		return fmt.Errorf("backup %q is for prefix %q, not %q", from.ID, b.Prefix, prefix)
	}
	cli, _, err := d.connect(ctx, pool)
	if err != nil {
		return err
	}
	defer func() { _ = cli.Close() }()
	if _, err := cli.Delete(ctx, prefix, clientv3.WithPrefix()); err != nil {
		return fmt.Errorf("clear tenant range: %w", err)
	}
	for i := 0; i < len(b.KVs); i += txnBatch {
		var ops []clientv3.Op
		for _, kv := range b.KVs[i:min(i+txnBatch, len(b.KVs))] {
			ops = append(ops, clientv3.OpPut(string(kv.Key), string(kv.Value)))
		}
		if _, err := cli.Txn(ctx).Then(ops...).Commit(); err != nil {
			return fmt.Errorf("restore batch: %w", err)
		}
	}
	return nil
}
