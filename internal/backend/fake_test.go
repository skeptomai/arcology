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

package backend

import (
	"context"
	"errors"
	"testing"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

func TestFakeBackendCapabilitiesDriveRestart(t *testing.T) {
	vcp := &arcologyv1alpha1.VirtualizedControlPlane{}
	for _, live := range []bool{false, true} {
		f := &Fake{Caps: Capabilities{LiveMaterialUpdate: live}}
		restart, err := f.Deliver(context.Background(), vcp, []MaterialRef{{Name: "x"}})
		if err != nil || restart == live {
			t.Fatalf("live=%v: restart=%v err=%v", live, restart, err)
		}
	}
	f := &Fake{Err: errors.New("boom")}
	if err := f.Cleanup(context.Background(), vcp); err == nil {
		t.Fatal("Err not returned")
	}
}
