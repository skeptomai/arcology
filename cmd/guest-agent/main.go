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

// Command guest-agent runs inside a KubeVirt guest: it mounts the shares, builds the component views, installs and
// starts the units, and then watches the start-only material, restarting a component when it changes (decision D5).
package main

import (
	"log"
	"os"
	"time"

	"github.com/skeptomai/arcology/internal/guestagent"
	"github.com/skeptomai/arcology/internal/guestmanifest"
)

func main() {
	a := guestagent.New()
	// The VM may boot before its shares appear; keep trying for a while before giving up (systemd restarts the agent).
	var man guestmanifest.Manifest
	var err error
	for i := range 60 {
		if err = a.MountShare(guestmanifest.ConfigShare); err == nil {
			if man, err = a.LoadManifest(); err == nil {
				if err = a.MountMaterial(man); err == nil {
					break
				}
			}
		}
		if i%10 == 9 {
			log.Printf("waiting for shares and manifest (%d s): %v", i+1, err)
			log.Print(a.Diagnose("/sys/fs/virtiofs"))
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		log.Fatalf("shares and manifest: %v", err)
	}
	if err := a.InstallUnits(man); err != nil {
		log.Fatalf("install units: %v", err)
	}
	if err := a.ConfigureDNS(man); err != nil {
		log.Fatalf("configure DNS: %v", err)
	}
	if err := a.BuildViews(man); err != nil {
		log.Fatalf("build views: %v", err)
	}
	if err := a.Start(man); err != nil {
		log.Fatalf("start components: %v", err)
	}
	last, err := a.Digests(man)
	if err != nil {
		log.Fatalf("digest material: %v", err)
	}
	log.Printf("guest agent running version %s with %d components", man.Version, len(man.Components))
	period := 5 * time.Second
	if v := os.Getenv("ARCOLOGY_SYNC_SECONDS"); v != "" {
		if d, err := time.ParseDuration(v + "s"); err == nil {
			period = d
		}
	}
	started := time.Now()
	go func() {
		time.Sleep(15 * time.Second) // by now the network is configured
		log.Print("network facts:\n", a.NetworkFacts())
	}()
	for range time.Tick(period) {
		// For the first minutes after start, say what the components are doing: nobody can log into the guest.
		if time.Since(started) < 5*time.Minute {
			log.Print("components: ", a.Report(man))
		}
		if _, err := a.ApplyDebugStop(man); err != nil {
			log.Printf("debug stop: %v", err)
		}
		next, restarted, err := a.Sync(man, last)
		if err != nil {
			log.Printf("sync: %v", err)
			continue
		}
		last = next
		_ = restarted
	}
}
