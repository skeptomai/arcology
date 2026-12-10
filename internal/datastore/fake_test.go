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

package datastore

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
)

func TestFakeBindIsIdempotentAndReleaseUnbinds(t *testing.T) {
	f := &Fake{}
	vcp := &arcologyv1alpha1.VirtualizedControlPlane{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "a"}}
	for range 2 {
		if _, err := f.Bind(context.Background(), nil, vcp); err != nil {
			t.Fatal(err)
		}
	}
	if !f.Bound("ns/a") {
		t.Fatal("not bound")
	}
	_ = f.Release(context.Background(), nil, vcp, "Retain")
	if f.Bound("ns/a") {
		t.Fatal("still bound after release")
	}
	f.Err = errors.New("boom")
	if _, err := f.Bind(context.Background(), nil, vcp); err == nil {
		t.Fatal("Err not returned")
	}
	if got := f.Calls(); len(got) != 4 || got[0] != "Bind" {
		t.Fatalf("calls = %v", got)
	}
}
