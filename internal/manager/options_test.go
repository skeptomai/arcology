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

package manager

import (
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestControllerOptionsDefaultsAndBackoff(t *testing.T) {
	if o := ControllerOptions(0); o.MaxConcurrentReconciles != DefaultMaxConcurrentReconciles {
		t.Fatalf("default concurrency = %d", o.MaxConcurrentReconciles)
	}
	o := ControllerOptions(2)
	if o.MaxConcurrentReconciles != 2 {
		t.Fatalf("concurrency = %d", o.MaxConcurrentReconciles)
	}
	rl := o.RateLimiter
	req := reconcile.Request{}
	var last time.Duration
	for i := range 6 {
		d := rl.When(req)
		if i > 0 && d < last {
			t.Fatalf("back-off went down: %v then %v", last, d)
		}
		last = d
	}
	if last < 16*time.Second {
		t.Fatalf("after 6 failures delay is %v, want at least 16s", last)
	}
	for range 30 {
		last = rl.When(req)
	}
	if last > DefaultMaxDelay {
		t.Fatalf("delay %v exceeds the cap %v", last, DefaultMaxDelay)
	}
	rl.Forget(req)
	if d := rl.When(req); d > 2*time.Second {
		t.Fatalf("delay after Forget = %v, want back at the base", d)
	}
}
