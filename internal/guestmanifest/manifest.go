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

// Package guestmanifest is the contract between the KubeVirt backend (which renders it) and the guest agent (which reads it).
// It has no dependencies, so the agent binary stays small.
package guestmanifest

// MaterialRoot is where the guest agent mounts each virtiofs share, one directory per material.
const MaterialRoot = "/run/arcology/material"

// ViewRoot is where the agent builds each component's view of the material, one directory per component. A unit bind-mounts its own
// view over the path it expects (BindReadOnlyPaths), so two components can see different keys at the same path, as two containers can.
const ViewRoot = "/run/arcology/views"

// ConfigShare is the share that carries the manifest and the unit files.
const ConfigShare = "guest-config"

// DebugPrefix starts the keys an operator may add to the guest's ConfigMap to debug a guest nobody can log into. The backend keeps
// them when it rewrites the ConfigMap, and the agent acts on them.
const DebugPrefix = "debug-"

// DebugStopFile names the key whose value is a list of components (separated by white space) the agent keeps stopped, to reproduce a
// component failing inside a running VM. Remove the key and the agent starts them again.
const DebugStopFile = DebugPrefix + "stop"

// ManifestFile is the manifest's file name inside the config share.
const ManifestFile = "manifest.json"

// Manifest is what the guest agent reads. It lists the material views to build and the units to
// run, with the material that makes a component restart when it changes.
type Manifest struct {
	Version string `json:"version"`
	// DNSSearch is the search list the guest resolves names with: the same as a pod in the control plane's namespace has, so the
	// datastore's Service names (which end in .svc) resolve.
	DNSSearch  []string    `json:"dnsSearch,omitempty"`
	Mounts     []Mount     `json:"mounts"`
	Components []Component `json:"components"`
}

// Mount says which material appears at which path, limited to some keys when Keys is set. The agent
// builds each path as a directory of symlinks into MaterialRoot/<Material>, so only the listed keys
// are visible and updates to the share show through.
type Mount struct {
	Component string   `json:"component"`
	Material  string   `json:"material"`
	Path      string   `json:"path"`
	Keys      []string `json:"keys,omitempty"`
}

// Component is a unit and the facts the agent needs about it.
type Component struct {
	Name      string   `json:"name"`
	Unit      string   `json:"unit"`
	RestartOn []string `json:"restartOn,omitempty"` // material names whose change restarts this component
	Probes    []Probe  `json:"probes,omitempty"`
}

// Probe is an advisory local HTTPS probe; the controller's endpoint probe stays the source of truth.
type Probe struct {
	Kind                string `json:"kind"` // startup, liveness or readiness
	Path                string `json:"path"`
	Port                int32  `json:"port"`
	PeriodSeconds       int32  `json:"periodSeconds,omitempty"`
	FailureThreshold    int32  `json:"failureThreshold,omitempty"`
	InitialDelaySeconds int32  `json:"initialDelaySeconds,omitempty"`
}
