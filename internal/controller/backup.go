package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/datastore"
	"github.com/skeptomai/arcology/internal/endpoint"
	"github.com/skeptomai/arcology/internal/observability"
)

// Per-tenant backup and restore, driven by two annotations on the control plane (the API is alpha; a request object may replace this):
//
//	arcology.skeptomai.com/backup-now: <any new value>   take a backup of this tenant's data; status.backup.lastBackupID names it
//	arcology.skeptomai.com/restore-from: <backup id>     replace this tenant's data with that backup
//
// A restore stops the workload (replicas forced to zero for the pass), waits until no replica runs, replaces the tenant's key range, and lets the
// normal reconcile start the workload again. Other tenants are never touched: the driver works only under this tenant's prefix. A failed restore
// leaves the workload stopped and the control plane Stalled (the data may be half replaced); fix the cause and set the annotation to the id again after
// removing it. To restore the same backup a second time, remove the annotation first (that clears status.restore), then set it again.
const (
	AnnotationBackupNow   = "arcology.skeptomai.com/backup-now"
	AnnotationRestoreFrom = "arcology.skeptomai.com/restore-from"

	// restoreSettle is the least time the workload is given to stop before the data is touched.
	restoreSettle = 20 * time.Second
)

// backupOutcome is what the backup and restore stage tells the rest of the pass.
type backupOutcome struct {
	stopWorkload bool          // force replicas to zero for this pass
	stallReason  string        // set when the control plane needs an operator
	stallMsg     string        //
	inFlight     string        // why the control plane has not converged
	requeue      time.Duration // when to look again
}

func (r *VirtualizedControlPlaneReconciler) reconcileBackup(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	binding datastore.Binding, now time.Time) backupOutcome {
	var out backupOutcome
	restoreID := vcp.Annotations[AnnotationRestoreFrom]
	if restoreID == "" && vcp.Status.Restore != nil {
		vcp.Status.Restore = nil // the request was withdrawn: the next restore starts fresh
	}
	backupReq := vcp.Annotations[AnnotationBackupNow]
	if binding.SecretName == "" || (restoreID == "" && (backupReq == "" || (vcp.Status.Backup != nil && vcp.Status.Backup.LastRequest == backupReq))) {
		return out // not bound yet, or nothing is asked
	}
	pool := &arcologyv1alpha1.VirtualizedControlPlaneDataStore{}
	if err := r.Get(ctx, client.ObjectKey{Name: vcp.Spec.DataStoreRef.Name}, pool); err != nil {
		out.requeue = 15 * time.Second
		return out
	}
	driver := r.Drivers[pool.Spec.Type]
	if driver == nil {
		return out
	}
	caps := driver.Capabilities()
	if restoreID != "" {
		if !caps.TenantRestore {
			out.stallReason, out.stallMsg = "RestoreUnsupported", "pool type "+string(pool.Spec.Type)+" cannot restore a single tenant"
			return out
		}
		return r.restore(ctx, vcp, pool, driver, restoreID, now)
	}
	if !caps.TenantBackup {
		r.setBackupStatus(vcp, backupReq, "", nil, "pool type "+string(pool.Spec.Type)+" cannot back up a single tenant")
		return out
	}
	ref, err := driver.Backup(ctx, pool, vcp)
	if err != nil {
		r.setBackupStatus(vcp, lastBackupRequest(vcp), "", nil, err.Error())
		if r.Recorder != nil {
			r.Recorder.Warning(vcp, observability.ReasonBackupFailed, err.Error())
		}
		out.requeue = 30 * time.Second
		return out
	}
	t := metav1.NewTime(now)
	r.setBackupStatus(vcp, backupReq, ref.ID, &t, "")
	r.event(vcp, observability.ReasonBackupTaken, "Backed up the tenant's data as "+ref.ID)
	return out
}

func (r *VirtualizedControlPlaneReconciler) setBackupStatus(vcp *arcologyv1alpha1.VirtualizedControlPlane, req, id string, t *metav1.Time, msg string) {
	st := vcp.Status.Backup
	if st == nil {
		st = &arcologyv1alpha1.BackupStatus{}
	} else {
		st = st.DeepCopy()
	}
	st.LastRequest = req
	if id != "" {
		st.LastBackupID, st.LastBackupTime = id, t
	}
	st.Message = trim(msg, 1000)
	vcp.Status.Backup = st
}

func (r *VirtualizedControlPlaneReconciler) restore(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane,
	pool *arcologyv1alpha1.VirtualizedControlPlaneDataStore, driver datastore.Provisioner, id string, now time.Time) backupOutcome {
	var out backupOutcome
	st := vcp.Status.Restore
	if st == nil || st.ID != id {
		t := metav1.NewTime(now)
		st = &arcologyv1alpha1.RestoreStatus{ID: id, Phase: arcologyv1alpha1.RestorePhaseStopping, StartedTime: &t}
		vcp.Status.Restore = st
		r.event(vcp, observability.ReasonRestoreStarted, "Restoring the tenant's data from "+id+": stopping the control plane first")
	}
	switch st.Phase {
	case arcologyv1alpha1.RestorePhaseCompleted:
		return out
	case arcologyv1alpha1.RestorePhaseFailed:
		out.stopWorkload = true
		out.stallReason, out.stallMsg = "RestoreFailed", st.Message
		return out
	}
	out.stopWorkload = true
	out.inFlight = fmt.Sprintf("restoring %s: %s", id, strings.ToLower(string(st.Phase)))
	if st.Phase == arcologyv1alpha1.RestorePhaseStopping {
		if st.StartedTime != nil && now.Sub(st.StartedTime.Time) < restoreSettle {
			out.requeue = 5 * time.Second
			return out
		}
		if stopped, why := r.workloadStopped(ctx, vcp); !stopped {
			out.inFlight = fmt.Sprintf("restoring %s: waiting for the control plane to stop (%s)", id, why)
			out.requeue = 5 * time.Second
			return out
		}
		st.Phase = arcologyv1alpha1.RestorePhaseRestoring
	}
	if err := driver.Restore(ctx, pool, vcp, datastore.BackupRef{ID: id}); err != nil {
		st.Phase, st.Message = arcologyv1alpha1.RestorePhaseFailed, trim(err.Error(), 1000)
		if r.Recorder != nil {
			r.Recorder.Warning(vcp, observability.ReasonRestoreFailed, err.Error())
		}
		out.stallReason, out.stallMsg, out.inFlight = "RestoreFailed", st.Message, ""
		return out
	}
	st.Phase, st.Message = arcologyv1alpha1.RestorePhaseCompleted, ""
	r.event(vcp, observability.ReasonRestoreCompleted, "Restored the tenant's data from "+id+"; the control plane starts again")
	out.stopWorkload, out.inFlight = false, ""
	return out
}

// workloadStopped is true when no pod of this control plane exists any more and the backend reports no ready replica.
func (r *VirtualizedControlPlaneReconciler) workloadStopped(ctx context.Context, vcp *arcologyv1alpha1.VirtualizedControlPlane) (bool, string) {
	pods := &corev1.PodList{}
	if err := r.reader().List(ctx, pods, client.InNamespace(vcp.Namespace), client.MatchingLabels{endpoint.SelectorLabel: vcp.Name}); err != nil {
		return false, "listing pods: " + err.Error()
	}
	if len(pods.Items) > 0 {
		return false, fmt.Sprintf("%d pod(s) still exist", len(pods.Items))
	}
	if b := r.backendFor(vcp); b != nil {
		if h, err := b.Observe(ctx, vcp); err == nil && h.Replicas > 0 {
			return false, fmt.Sprintf("%d replica(s) still ready", h.Replicas)
		}
	}
	return true, ""
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func lastBackupRequest(vcp *arcologyv1alpha1.VirtualizedControlPlane) string {
	if vcp.Status.Backup == nil {
		return ""
	}
	return vcp.Status.Backup.LastRequest
}
