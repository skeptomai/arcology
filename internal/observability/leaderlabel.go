package observability

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// LeaderLabel is set to "true" on the controller pod that holds the leader lease. A Service selecting it gives an external
// Prometheus one stable scrape target that is always the leader, the only replica with real series (the others never reconcile).
const LeaderLabel = "arcology.skeptomai.com/leader"

// LeaderLabeler labels its own pod while it is the leader. Register it with the manager as a plain Runnable: the manager starts it only
// after the lease is won, and its context ends when leadership is lost or the manager stops, which removes the label again.
type LeaderLabeler struct {
	Client    client.Client
	Namespace string
	Pod       string
}

func (l *LeaderLabeler) Start(ctx context.Context) error {
	if l.Pod == "" || l.Namespace == "" {
		<-ctx.Done() // not running in a pod (tests, a laptop): nothing to label
		return nil
	}
	if err := l.set(ctx, "true"); err != nil {
		return fmt.Errorf("label the leader pod: %w", err)
	}
	<-ctx.Done()
	// Best effort with a fresh context: the pod is about to stop, and a stale label would send the scrape to a dead pod.
	_ = l.set(context.WithoutCancel(ctx), "")
	return nil
}

func (l *LeaderLabeler) set(ctx context.Context, value string) error {
	pod := &corev1.Pod{}
	pod.Name, pod.Namespace = l.Pod, l.Namespace
	var patch string
	if value == "" {
		patch = fmt.Sprintf(`{"metadata":{"labels":{%q:null}}}`, LeaderLabel)
	} else {
		patch = fmt.Sprintf(`{"metadata":{"labels":{%q:%q}}}`, LeaderLabel, value)
	}
	return l.Client.Patch(ctx, pod, client.RawPatch(types.MergePatchType, []byte(patch)))
}
