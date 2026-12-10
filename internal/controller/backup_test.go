package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/datastore"
	"github.com/skeptomai/arcology/internal/endpoint"
)

func backupHarness(t *testing.T, fk *datastore.Fake, objs ...client.Object) (*VirtualizedControlPlaneReconciler, *arcologyv1alpha1.VirtualizedControlPlane) {
	t.Helper()
	sch := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(sch)
	_ = arcologyv1alpha1.AddToScheme(sch)
	pool := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Spec: arcologyv1alpha1.VirtualizedControlPlaneDataStoreSpec{Type: arcologyv1alpha1.DataStoreTypeEtcd}}
	vcp := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Name: "t", Namespace: "ns", Annotations: map[string]string{}}}
	vcp.Spec.DataStoreRef.Name = "p"
	c := fake.NewClientBuilder().WithScheme(sch).WithObjects(append(objs, pool)...).Build()
	return &VirtualizedControlPlaneReconciler{Client: c, Scheme: sch,
		Drivers: map[arcologyv1alpha1.DataStoreType]datastore.Provisioner{arcologyv1alpha1.DataStoreTypeEtcd: fk}}, vcp
}

const backupID = "t-r5-100"

var bound = datastore.Binding{SecretName: "t-datastore"}

func TestBackupNowTakesOneBackupPerRequest(t *testing.T) {
	fk := &datastore.Fake{Caps: datastore.StoreCapabilities{TenantBackup: true, TenantRestore: true}, BackupID: backupID}
	r, vcp := backupHarness(t, fk)
	now := time.Unix(1000, 0)
	if out := r.reconcileBackup(context.Background(), vcp, bound, now); out != (backupOutcome{}) || len(fk.Calls()) != 0 {
		t.Fatalf("nothing asked, nothing done: %+v %v", out, fk.Calls())
	}
	vcp.Annotations[AnnotationBackupNow] = "a"
	r.reconcileBackup(context.Background(), vcp, bound, now)
	if st := vcp.Status.Backup; st == nil || st.LastBackupID != backupID || st.LastRequest != "a" || st.Message != "" {
		t.Fatalf("status after the backup: %+v", st)
	}
	r.reconcileBackup(context.Background(), vcp, bound, now) // same request again: no second backup
	if n := len(fk.Calls()); n != 1 {
		t.Fatalf("one request must give one backup, got %d calls", n)
	}
	vcp.Annotations[AnnotationBackupNow] = "b"
	r.reconcileBackup(context.Background(), vcp, bound, now)
	if n := len(fk.Calls()); n != 2 {
		t.Fatalf("a new request gives a new backup, got %d calls", n)
	}
}

func TestBackupFailureIsReportedAndRetried(t *testing.T) {
	fk := &datastore.Fake{Caps: datastore.StoreCapabilities{TenantBackup: true}, Err: errors.New("store down")}
	r, vcp := backupHarness(t, fk)
	vcp.Annotations[AnnotationBackupNow] = "a"
	out := r.reconcileBackup(context.Background(), vcp, bound, time.Unix(1, 0))
	if out.requeue == 0 || vcp.Status.Backup == nil || vcp.Status.Backup.Message != "store down" || vcp.Status.Backup.LastRequest == "a" {
		t.Fatalf("a failed backup is reported and not marked done: %+v %+v", out, vcp.Status.Backup)
	}
}

func TestBackupUnsupportedPoolSaysSo(t *testing.T) {
	r, vcp := backupHarness(t, &datastore.Fake{})
	vcp.Annotations[AnnotationBackupNow] = "a"
	r.reconcileBackup(context.Background(), vcp, bound, time.Unix(1, 0))
	if vcp.Status.Backup == nil || vcp.Status.Backup.Message == "" {
		t.Fatal("expected a message")
	}
}

func TestRestoreStopsWaitsRestoresAndStartsAgain(t *testing.T) {
	fk := &datastore.Fake{Caps: datastore.StoreCapabilities{TenantRestore: true}}
	straggler := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "t-cp-0", Namespace: "ns", Labels: map[string]string{endpoint.SelectorLabel: "t"}}}
	r, vcp := backupHarness(t, fk, straggler)
	vcp.Annotations[AnnotationRestoreFrom] = backupID
	t0 := time.Unix(1000, 0)

	out := r.reconcileBackup(context.Background(), vcp, bound, t0) // starts: workload must stop, data untouched
	if !out.stopWorkload || vcp.Status.Restore == nil || vcp.Status.Restore.Phase != arcologyv1alpha1.RestorePhaseStopping || len(fk.Restored()) != 0 {
		t.Fatalf("first pass: %+v %+v", out, vcp.Status.Restore)
	}
	out = r.reconcileBackup(context.Background(), vcp, bound, t0.Add(restoreSettle+time.Second)) // a pod still exists
	if !out.stopWorkload || len(fk.Restored()) != 0 || out.requeue == 0 {
		t.Fatalf("must wait for the pod to go: %+v restored=%v", out, fk.Restored())
	}
	if err := r.Delete(context.Background(), straggler); err != nil {
		t.Fatal(err)
	}
	out = r.reconcileBackup(context.Background(), vcp, bound, t0.Add(restoreSettle+10*time.Second))
	if got := fk.Restored(); len(got) != 1 || got[0] != backupID {
		t.Fatalf("restore should have run once from the named backup: %v", got)
	}
	if out.stopWorkload || vcp.Status.Restore.Phase != arcologyv1alpha1.RestorePhaseCompleted {
		t.Fatalf("workload must start again after a completed restore: %+v %+v", out, vcp.Status.Restore)
	}
	r.reconcileBackup(context.Background(), vcp, bound, t0.Add(time.Minute)) // still annotated: not restored again
	if len(fk.Restored()) != 1 {
		t.Fatal("a completed restore must not repeat while the annotation stays")
	}
	delete(vcp.Annotations, AnnotationRestoreFrom)
	r.reconcileBackup(context.Background(), vcp, bound, t0.Add(2*time.Minute))
	if vcp.Status.Restore != nil {
		t.Fatal("withdrawing the annotation clears the restore status")
	}
}

func TestRestoreWaitsTheSettleTimeBeforeTouchingData(t *testing.T) {
	fk := &datastore.Fake{Caps: datastore.StoreCapabilities{TenantRestore: true}}
	r, vcp := backupHarness(t, fk)
	vcp.Annotations[AnnotationRestoreFrom] = "x"
	t0 := time.Unix(1000, 0)
	r.reconcileBackup(context.Background(), vcp, bound, t0)
	r.reconcileBackup(context.Background(), vcp, bound, t0.Add(restoreSettle/2))
	if len(fk.Restored()) != 0 {
		t.Fatal("data was touched before the settle time")
	}
}

func TestFailedRestoreKeepsTheWorkloadStoppedAndStalls(t *testing.T) {
	fk := &datastore.Fake{Caps: datastore.StoreCapabilities{TenantRestore: true}, Err: errors.New("backup x not found")}
	r, vcp := backupHarness(t, fk)
	vcp.Annotations[AnnotationRestoreFrom] = "x"
	t0 := time.Unix(1000, 0)
	r.reconcileBackup(context.Background(), vcp, bound, t0)
	out := r.reconcileBackup(context.Background(), vcp, bound, t0.Add(restoreSettle+time.Second))
	if vcp.Status.Restore.Phase != arcologyv1alpha1.RestorePhaseFailed || out.stallReason != "RestoreFailed" {
		t.Fatalf("expected a failed restore that stalls: %+v %+v", out, vcp.Status.Restore)
	}
	out = r.reconcileBackup(context.Background(), vcp, bound, t0.Add(time.Minute))
	if !out.stopWorkload || out.stallReason != "RestoreFailed" {
		t.Fatalf("a failed restore keeps the workload stopped: %+v", out)
	}
}

func TestRestoreRefusedWhenThePoolCannotRestoreOneTenant(t *testing.T) {
	r, vcp := backupHarness(t, &datastore.Fake{})
	vcp.Annotations[AnnotationRestoreFrom] = "x"
	out := r.reconcileBackup(context.Background(), vcp, bound, time.Unix(1, 0))
	if out.stallReason != "RestoreUnsupported" || out.stopWorkload {
		t.Fatalf("%+v", out)
	}
}
