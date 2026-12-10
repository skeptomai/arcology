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

// Package kubevirt is the KubeVirt backend (decision D5): one VirtualMachine per replica whose
// guest runs the control plane components as systemd units, started by a small guest agent from
// a rendering of the same ControlPlaneSpec every backend gets. This file is the renderer: it
// turns the spec into unit files and a manifest for the agent. It is pure and deterministic, so
// the same spec always gives the same bytes (and so the same hash, which the backend uses to
// decide whether a VM must be replaced).
package kubevirt

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/guestmanifest"
)

// MaterialRoot is where the guest agent mounts each virtiofs share, one directory per material.
const MaterialRoot = guestmanifest.MaterialRoot

// Rendered is what the backend hands to the guest: unit files by file name and the agent manifest.
type Rendered struct {
	Units    map[string]string // for example "kube-apiserver.service"
	Manifest []byte            // JSON, see Manifest
}

// Manifest, Mount, Component and Probe are the guest agent's input; they live in a small package of their own so the agent
// binary does not depend on the controller.
type (
	Manifest  = guestmanifest.Manifest
	Mount     = guestmanifest.Mount
	Component = guestmanifest.Component
	Probe     = guestmanifest.Probe
)

// Render renders spec into unit files and the agent manifest. dnsSearch is the guest's DNS search list.
func Render(spec backend.ControlPlaneSpec, dnsSearch ...string) (Rendered, error) {
	known := map[string]bool{}
	for _, m := range spec.Material {
		known[m.Name] = true
	}
	out := Rendered{Units: map[string]string{}}
	man := Manifest{Version: spec.Version, DNSSearch: dnsSearch}
	for _, c := range spec.Components {
		if len(c.Command) == 0 {
			return Rendered{}, fmt.Errorf("component %s has no command", c.Name)
		}
		unit := c.Name + ".service"
		out.Units[unit] = renderUnit(c)
		comp := Component{Name: c.Name, Unit: unit}
		for _, mt := range c.Mounts {
			if !known[mt.Material] {
				return Rendered{}, fmt.Errorf("component %s mounts unknown material %q", c.Name, mt.Material)
			}
			man.Mounts = append(man.Mounts, Mount{Component: c.Name, Material: mt.Material, Path: mt.Path, Keys: append([]string(nil), mt.Keys...)})
			// Start-only material is not restarted by the agent: the backend replaces the VMs one at a time when it changes
			// (Backend.materialHash), which keeps the control plane available. Component.RestartOn is therefore left empty.
		}
		for _, p := range []struct {
			kind string
			p    *backend.Probe
		}{{"startup", c.Probes.Startup}, {"liveness", c.Probes.Liveness}, {"readiness", c.Probes.Readiness}} {
			if p.p != nil {
				comp.Probes = append(comp.Probes, Probe{Kind: p.kind, Path: p.p.Path, Port: p.p.Port, PeriodSeconds: p.p.PeriodSeconds,
					FailureThreshold: p.p.FailureThreshold, InitialDelaySeconds: p.p.InitialDelaySeconds})
			}
		}
		man.Components = append(man.Components, comp)
	}
	b, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return Rendered{}, err
	}
	out.Manifest = append(b, '\n')
	return out, nil
}

// renderUnit writes one systemd unit. The agent starts it only after the material views exist, so
// the unit itself only orders after the agent and restarts the process whenever it exits.
func renderUnit(c backend.ComponentSpec) string {
	// Each component sees its own view of the material at the paths it expects, as a container would: the agent builds the view
	// under ViewRoot/<component>/<path> and the unit bind-mounts it over <path> in the unit's own mount namespace.
	binds := make([]string, 0, len(c.Mounts))
	for _, m := range c.Mounts {
		// Source and destination are separated by a colon and must not be quoted together; the paths have no spaces, and % is doubled
		// so systemd does not read it as a specifier.
		binds = append(binds, strings.ReplaceAll(filepath.Join(guestmanifest.ViewRoot, c.Name, m.Path)+":"+m.Path, "%", "%%"))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Unit]\nDescription=Arcology control plane component %s\nAfter=arcology-agent.service\nRequires=arcology-agent.service\n\n", c.Name)
	b.WriteString("[Service]\nType=simple\n")
	for _, bind := range binds {
		fmt.Fprintf(&b, "BindReadOnlyPaths=%s\n", bind)
	}
	env := append([]backend.EnvVar(nil), c.Env...)
	slices.SortFunc(env, func(a, b backend.EnvVar) int { return strings.Compare(a.Name, b.Name) })
	for _, e := range env {
		fmt.Fprintf(&b, "Environment=%s\n", quote(e.Name+"="+e.Value))
	}
	args := append(append([]string(nil), c.Command...), c.Args...)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = quote(a)
	}
	fmt.Fprintf(&b, "ExecStart=%s\n", strings.Join(quoted, " "))
	b.WriteString("Restart=always\nRestartSec=2\nLimitNOFILE=1048576\n")
	// Output goes to the journal and to the serial console, which KubeVirt exposes as the guest-console-log container, so
	// kubectl logs on the virt-launcher pod shows what the components print.
	b.WriteString("StandardOutput=journal+console\nStandardError=journal+console\n\n[Install]\nWantedBy=multi-user.target\n")
	return b.String()
}

// quote quotes one word for a systemd unit file: it is double-quoted, with backslash and double
// quote escaped, and the specifier and variable characters doubled so systemd does not expand them.
func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`)
	return `"` + r.Replace(s) + `"`
}
