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

package conditions

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

var t0 = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

func TestSetKeepsTransitionTimeWhenStatusUnchanged(t *testing.T) {
	var cs []metav1.Condition
	Set(&cs, "Available", metav1.ConditionTrue, "Up", "", 1, t0)
	if Set(&cs, "Available", metav1.ConditionTrue, "Up", "", 1, t0.Add(time.Hour)) {
		t.Fatal("identical write reported a change")
	}
	Set(&cs, "Available", metav1.ConditionTrue, "StillUp", "", 2, t0.Add(time.Hour))
	c := Get(cs, "Available")
	if !c.LastTransitionTime.Time.Equal(t0) {
		t.Fatalf("transition time moved without a status change: %v", c.LastTransitionTime)
	}
	if c.ObservedGeneration != 2 || c.Reason != "StillUp" {
		t.Fatalf("generation and reason not updated: %+v", c)
	}
	Set(&cs, "Available", metav1.ConditionFalse, "Down", "", 2, t0.Add(2*time.Hour))
	if got := Get(cs, "Available").LastTransitionTime.Time; !got.Equal(t0.Add(2 * time.Hour)) {
		t.Fatalf("transition time not updated on a status change: %v", got)
	}
}

func TestSetActiveIsPresentOnlyWhileTrue(t *testing.T) {
	var cs []metav1.Condition
	if SetActive(&cs, arcologyv1alpha1.StalledCondition, false, "", "", 1, t0) {
		t.Fatal("clearing an absent condition reported a change")
	}
	SetActive(&cs, arcologyv1alpha1.StalledCondition, true, "NoPool", "pool missing", 1, t0)
	if !IsTrue(cs, arcologyv1alpha1.StalledCondition) {
		t.Fatal("Stalled not set")
	}
	SetActive(&cs, arcologyv1alpha1.StalledCondition, false, "", "", 1, t0)
	if Get(cs, arcologyv1alpha1.StalledCondition) != nil {
		t.Fatal("Stalled not removed")
	}
}

func TestInitUnknownAddsEveryStateConditionButNotNegativeOnes(t *testing.T) {
	var cs []metav1.Condition
	if !InitUnknown(&cs, 3, t0) {
		t.Fatal("nothing added")
	}
	want := append([]string{arcologyv1alpha1.ReadyCondition}, ReadyInputs...)
	for _, ty := range want {
		c := Get(cs, ty)
		if c == nil || c.Status != metav1.ConditionUnknown || c.ObservedGeneration != 3 {
			t.Fatalf("%s not initialized as Unknown at generation 3: %+v", ty, c)
		}
	}
	for _, ty := range []string{arcologyv1alpha1.ReconcilingCondition, arcologyv1alpha1.StalledCondition} {
		if Get(cs, ty) != nil {
			t.Fatalf("negative condition %s must not be initialized", ty)
		}
	}
	if InitUnknown(&cs, 3, t0) {
		t.Fatal("second init reported a change")
	}
}

// TestReadyTruthTable checks Ready over every combination of the five inputs (True, False,
// Unknown, or missing) with Reconciling and Stalled each present or absent: 4^5 x 2 x 2 cases.
func TestReadyTruthTable(t *testing.T) {
	states := []*metav1.ConditionStatus{nil, new(metav1.ConditionTrue), new(metav1.ConditionFalse), new(metav1.ConditionUnknown)}
	n := len(ReadyInputs)
	total := 1
	for range n {
		total *= len(states)
	}
	cases := 0
	for combo := 0; combo < total; combo++ {
		for _, reconciling := range []bool{false, true} {
			for _, stalled := range []bool{false, true} {
				var cs []metav1.Condition
				anyFalse, anyNotTrue := false, false
				x := combo
				for _, in := range ReadyInputs {
					s := states[x%len(states)]
					x /= len(states)
					if s != nil {
						Set(&cs, in, *s, "R", "", 1, t0)
					}
					if s != nil && *s == metav1.ConditionFalse {
						anyFalse = true
					}
					if s == nil || *s != metav1.ConditionTrue {
						anyNotTrue = true
					}
				}
				SetActive(&cs, arcologyv1alpha1.ReconcilingCondition, reconciling, "R", "", 1, t0)
				SetActive(&cs, arcologyv1alpha1.StalledCondition, stalled, "R", "", 1, t0)

				want := metav1.ConditionTrue
				switch {
				case stalled || reconciling || anyFalse:
					want = metav1.ConditionFalse
				case anyNotTrue:
					want = metav1.ConditionUnknown
				}
				if got, _ := Aggregate(cs); got != want {
					t.Fatalf("combo %d reconciling=%v stalled=%v: got %s want %s", combo, reconciling, stalled, got, want)
				}
				cases++
			}
		}
	}
	if cases != 4096 {
		t.Fatalf("expected 4096 cases, ran %d", cases)
	}
}

func TestPausedDoesNotChangeReady(t *testing.T) {
	var cs []metav1.Condition
	for _, in := range ReadyInputs {
		Set(&cs, in, metav1.ConditionTrue, "R", "", 1, t0)
	}
	Set(&cs, arcologyv1alpha1.PausedCondition, metav1.ConditionTrue, "AnnotationPaused", "", 1, t0)
	if got, _ := Aggregate(cs); got != metav1.ConditionTrue {
		t.Fatalf("Paused changed Ready: %s", got)
	}
}
