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

// Package manager holds the controller-runtime wiring shared by every controller: work-queue
// back-off, rate limits and concurrency. Leader election is configured in cmd/main.go.
package manager

import (
	"time"

	"golang.org/x/time/rate"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// Tunables, with the values used when no flag is given.
const (
	DefaultMaxConcurrentReconciles = 4
	DefaultBaseDelay               = 1 * time.Second
	DefaultMaxDelay                = 5 * time.Minute
	DefaultOverallQPS              = 10
	DefaultOverallBurst            = 100
)

// ControllerOptions returns the per-controller options. A failing object backs off exponentially
// (1 s, 2 s, 4 s ... up to 5 min) so one broken control plane cannot hot-loop, and an overall
// token bucket caps total requeue rate. MaxConcurrentReconciles bounds parallel reconciles; the
// per-object work-queue still guarantees one reconcile per object at a time.
func ControllerOptions(maxConcurrent int) controller.Options {
	if maxConcurrent <= 0 {
		maxConcurrent = DefaultMaxConcurrentReconciles
	}
	return controller.Options{
		MaxConcurrentReconciles: maxConcurrent,
		RateLimiter: workqueue.NewTypedMaxOfRateLimiter[reconcile.Request](
			workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](DefaultBaseDelay, DefaultMaxDelay),
			&workqueue.TypedBucketRateLimiter[reconcile.Request]{Limiter: rate.NewLimiter(rate.Limit(DefaultOverallQPS), DefaultOverallBurst)},
		),
	}
}
