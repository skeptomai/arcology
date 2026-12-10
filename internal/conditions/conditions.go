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

// Package conditions holds the helpers every reconciler uses to read and write status
// conditions, so the rules live in one place.
//
// K8s convention: each condition carries its own observedGeneration, and lastTransitionTime
// changes only when the status changes. kstatus: Reconciling and Stalled have negative polarity
// and exist only while true; every other state condition is positive.
package conditions

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

// Reasons for conditions the helpers set themselves.
const (
	ReasonPending          = "Pending"
	ReasonAllConditionsMet = "AllConditionsMet"
	ReasonConditionFalse   = "ConditionsNotMet"
	ReasonConditionUnknown = "ConditionsUnknown"
	ReasonChangeInFlight   = "ChangeInFlight"
	ReasonStalled          = "Stalled"
)

// ReadyInputs are the positive conditions that must all be True for Ready to be True.
var ReadyInputs = []string{
	arcologyv1alpha1.AvailableCondition,
	arcologyv1alpha1.DataStoreBoundCondition,
	arcologyv1alpha1.CertificatesValidCondition,
	arcologyv1alpha1.WorkloadAvailableCondition,
	arcologyv1alpha1.AddonsInstalledCondition,
}

// Get returns the condition of the given type, or nil.
func Get(conds []metav1.Condition, t string) *metav1.Condition {
	for i := range conds {
		if conds[i].Type == t {
			return &conds[i]
		}
	}
	return nil
}

// IsTrue reports whether the condition exists and is True.
func IsTrue(conds []metav1.Condition, t string) bool {
	c := Get(conds, t)
	return c != nil && c.Status == metav1.ConditionTrue
}

// Set writes a condition. It stamps the object generation on the condition, keeps
// lastTransitionTime unless the status changed, and reports whether anything changed.
func Set(conds *[]metav1.Condition, t string, status metav1.ConditionStatus, reason, message string,
	generation int64, now time.Time) bool {
	next := metav1.Condition{
		Type: t, Status: status, Reason: reason, Message: message, ObservedGeneration: generation,
		LastTransitionTime: metav1.NewTime(now),
	}
	if cur := Get(*conds, t); cur != nil {
		if cur.Status == status {
			next.LastTransitionTime = cur.LastTransitionTime
		}
		if *cur == next {
			return false
		}
		*cur = next
		return true
	}
	*conds = append(*conds, next)
	return true
}

// Delete removes a condition and reports whether it was present.
func Delete(conds *[]metav1.Condition, t string) bool {
	for i := range *conds {
		if (*conds)[i].Type == t {
			*conds = append((*conds)[:i], (*conds)[i+1:]...)
			return true
		}
	}
	return false
}

// SetActive writes a negative-polarity condition (Reconciling, Stalled): present and True while
// active, absent otherwise. It reports whether anything changed.
func SetActive(conds *[]metav1.Condition, t string, active bool, reason, message string,
	generation int64, now time.Time) bool {
	if !active {
		return Delete(conds, t)
	}
	return Set(conds, t, metav1.ConditionTrue, reason, message, generation, now)
}

// InitUnknown adds every state condition that is not yet present as Unknown, so the first
// reconcile makes the whole set visible. Reconciling and Stalled are not added (they exist only
// while true). It reports whether anything was added.
func InitUnknown(conds *[]metav1.Condition, generation int64, now time.Time) bool {
	changed := false
	for _, t := range append([]string{arcologyv1alpha1.ReadyCondition}, ReadyInputs...) {
		if Get(*conds, t) == nil {
			changed = Set(conds, t, metav1.ConditionUnknown, ReasonPending, "Not yet evaluated", generation, now) || changed
		}
	}
	return changed
}

// Aggregate computes Ready. Rule (kstatus): False if Reconciling or Stalled is True, or any input
// is False; otherwise Unknown if any input is missing or Unknown; otherwise True. Paused does not
// change Ready, because a paused object has not stopped being healthy.
func Aggregate(conds []metav1.Condition) (metav1.ConditionStatus, string) {
	if IsTrue(conds, arcologyv1alpha1.StalledCondition) {
		return metav1.ConditionFalse, ReasonStalled
	}
	if IsTrue(conds, arcologyv1alpha1.ReconcilingCondition) {
		return metav1.ConditionFalse, ReasonChangeInFlight
	}
	unknown := false
	for _, t := range ReadyInputs {
		c := Get(conds, t)
		switch {
		case c != nil && c.Status == metav1.ConditionFalse:
			return metav1.ConditionFalse, ReasonConditionFalse
		case c == nil || c.Status != metav1.ConditionTrue:
			unknown = true
		}
	}
	if unknown {
		return metav1.ConditionUnknown, ReasonConditionUnknown
	}
	return metav1.ConditionTrue, ReasonAllConditionsMet
}

// SetReady recomputes and writes Ready from the other conditions.
func SetReady(conds *[]metav1.Condition, generation int64, now time.Time) bool {
	status, reason := Aggregate(*conds)
	return Set(conds, arcologyv1alpha1.ReadyCondition, status, reason, "", generation, now)
}
