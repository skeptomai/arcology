package observability

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	testNS  = "arcology-system"
	testPod = "m-0"
)

func TestLeaderLabelerSetsAndRemovesTheLabel(t *testing.T) {
	sch := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(sch)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: testPod, Namespace: testNS}}
	c := fake.NewClientBuilder().WithScheme(sch).WithObjects(pod).Build()
	l := &LeaderLabeler{Client: c, Namespace: testNS, Pod: testPod}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Start(ctx) }()
	get := func() map[string]string {
		got := &corev1.Pod{}
		if err := c.Get(context.Background(), types.NamespacedName{Namespace: testNS, Name: testPod}, got); err != nil {
			t.Fatal(err)
		}
		return got.Labels
	}
	deadline := time.Now().Add(5 * time.Second)
	for get()[LeaderLabel] != "true" {
		if time.Now().After(deadline) {
			t.Fatalf("label never set: %v", get())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if v, ok := get()[LeaderLabel]; ok {
		t.Errorf("label still present after leadership ended: %q", v)
	}
}

func TestLeaderLabelerOutsideAPodIsANoop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&LeaderLabeler{}).Start(ctx); err != nil {
		t.Fatal(err)
	}
}
