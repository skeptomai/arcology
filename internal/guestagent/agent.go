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

// Package guestagent is the program that runs inside a KubeVirt guest (decision D5). It does what the kubelet does for the
// other backends: it mounts the shares that carry the material, gives each component a view of only the keys it may see,
// installs and starts the component units, and restarts a component whose start-only material changed. It uses only the
// standard library and shells out to mount and systemctl, so it stays small and testable (the Runner is replaceable).
package guestagent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/skeptomai/arcology/internal/guestmanifest"
)

// Runner runs a command. The agent uses it for mount and systemctl.
type Runner interface {
	Run(name string, args ...string) error
	// Output runs a command and returns what it printed (standard output and error together), even when it fails.
	Output(name string, args ...string) (string, error)
}

// ExecRunner runs real commands.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Output implements Runner.
func (ExecRunner) Output(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Agent holds the agent's paths and collaborators.
type Agent struct {
	DiskDir      string          // where virtio disks appear by serial (default /dev/disk/by-id); used when material is delivered as disks
	debugStopped map[string]bool // components the debug-stop key currently keeps stopped
	NetworkDir   string          // where systemd-networkd drop-ins are written (default /etc/systemd/network)
	Root         string          // where the shares are mounted, one directory per material
	ViewRoot     string          // where each component's views are built, ViewRoot/<component>/<path>
	UnitDir      string          // where unit files are installed
	Runner       Runner
	Logf         func(format string, args ...any)
}

// New returns an agent with the production paths.
func New() *Agent {
	return &Agent{Root: guestmanifest.MaterialRoot, ViewRoot: guestmanifest.ViewRoot, UnitDir: "/etc/systemd/system", NetworkDir: "/etc/systemd/network", DiskDir: "/dev/disk/by-id", Runner: ExecRunner{}, Logf: log.Printf}
}

func (a *Agent) logf(format string, args ...any) {
	if a.Logf != nil {
		a.Logf(format, args...)
	}
}

// diskSerial is the serial a share's disk carries: its name, cut to the 20 characters a virtio serial can hold.
func diskSerial(tag string) string {
	if len(tag) > 20 {
		return tag[:20]
	}
	return tag
}

// MountShare mounts the share with this tag at Root/<tag>. A share that is already mounted is left alone. Shares are mounted by
// name, not discovered through sysfs: the config share has a fixed name, and the manifest names the material shares. With virtiofs
// delivery the share is a virtiofs device; with CloudInit delivery it is a read-only disk with the tag as its serial, which never
// updates after boot.
func (a *Agent) MountShare(tag string) error {
	dir := filepath.Join(a.Root, tag)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := a.Runner.Run("mountpoint", "-q", dir); err == nil {
		return nil
	}
	if disk := filepath.Join(a.DiskDir, "virtio-"+diskSerial(tag)); fileExists(disk) {
		if err := a.Runner.Run("mount", "-o", "ro", disk, dir); err != nil {
			return fmt.Errorf("mount disk for %s: %w", tag, err)
		}
		a.logf("mounted disk %s at %s", disk, dir)
		return nil
	}
	if err := a.Runner.Run("mount", "-t", "virtiofs", tag, dir); err != nil {
		return fmt.Errorf("mount share %s: %w", tag, err)
	}
	a.logf("mounted share %s at %s", tag, dir)
	return nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ApplyDebugStop keeps stopped the components named in the debug-stop key of the config share, and starts a component again
// once it is no longer named. It exists to reproduce a component dying inside a VM that is still running (the paper's silent
// failure), which cannot be done from outside a guest nobody can log into. It returns the components it stopped or started.
func (a *Agent) ApplyDebugStop(m guestmanifest.Manifest) ([]string, error) {
	want := map[string]bool{}
	if b, err := os.ReadFile(filepath.Join(a.Root, guestmanifest.ConfigShare, guestmanifest.DebugStopFile)); err == nil {
		for n := range strings.FieldsSeq(string(b)) {
			want[n] = true
		}
	}
	if a.debugStopped == nil {
		a.debugStopped = map[string]bool{}
	}
	var changed []string
	for _, c := range m.Components {
		switch {
		case want[c.Name] && !a.debugStopped[c.Name]:
			if err := a.Runner.Run("systemctl", "stop", c.Unit); err != nil {
				return changed, err
			}
			a.debugStopped[c.Name] = true
			changed = append(changed, "stopped "+c.Name)
			a.logf("debug: stopped %s", c.Name)
		case !want[c.Name] && a.debugStopped[c.Name]:
			if err := a.Runner.Run("systemctl", "start", c.Unit); err != nil {
				return changed, err
			}
			delete(a.debugStopped, c.Name)
			changed = append(changed, "started "+c.Name)
			a.logf("debug: started %s", c.Name)
		}
	}
	return changed, nil
}

// MountMaterial mounts the share of every material the manifest uses.
func (a *Agent) MountMaterial(m guestmanifest.Manifest) error {
	done := map[string]bool{}
	for _, mt := range m.Mounts {
		if done[mt.Material] {
			continue
		}
		done[mt.Material] = true
		if err := a.MountShare(mt.Material); err != nil {
			return err
		}
	}
	return nil
}

// Diagnose describes what the agent can see of the shares: sysfs, the mounts, and the material directory.
// It is printed when starting fails, so a guest that cannot be logged into still explains itself on the serial console.
func (a *Agent) Diagnose(sysVirtiofs string) string {
	var b strings.Builder
	tags, _ := filepath.Glob(filepath.Join(sysVirtiofs, "*", "tag"))
	fmt.Fprintf(&b, "sysfs %s: %d tag files", sysVirtiofs, len(tags))
	for _, t := range tags {
		v, _ := os.ReadFile(t)
		fmt.Fprintf(&b, " [%s=%s]", t, strings.TrimSpace(string(v)))
	}
	if m, err := os.ReadFile("/proc/mounts"); err == nil {
		var vf []string
		for l := range strings.SplitSeq(string(m), "\n") {
			if strings.Contains(l, "virtiofs") {
				vf = append(vf, l)
			}
		}
		fmt.Fprintf(&b, "; virtiofs mounts: %d %v", len(vf), vf)
	}
	if ents, err := os.ReadDir(a.Root); err == nil {
		for _, e := range ents {
			sub, _ := os.ReadDir(filepath.Join(a.Root, e.Name()))
			names := make([]string, 0, len(sub))
			for _, x := range sub {
				names = append(names, x.Name())
			}
			fmt.Fprintf(&b, "; %s/%s: %v", a.Root, e.Name(), names)
		}
	} else {
		fmt.Fprintf(&b, "; %s: %v", a.Root, err)
	}
	return b.String()
}

// LoadManifest reads the manifest from the config share.
func (a *Agent) LoadManifest() (guestmanifest.Manifest, error) {
	var m guestmanifest.Manifest
	b, err := os.ReadFile(filepath.Join(a.Root, guestmanifest.ConfigShare, guestmanifest.ManifestFile))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("parse manifest: %w", err)
	}
	return m, nil
}

// ConfigureDNS gives the guest's network the manifest's search domains: a drop-in for the DHCP network, then a reload, so the
// setting survives a lease renewal. The datastore's Service names end in .svc and only resolve with these domains.
func (a *Agent) ConfigureDNS(m guestmanifest.Manifest) error {
	if len(m.DNSSearch) == 0 {
		return nil
	}
	dir := filepath.Join(a.NetworkDir, "10-dhcp.network.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	conf := "[Network]\nDomains=" + strings.Join(m.DNSSearch, " ") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "10-search.conf"), []byte(conf), 0o644); err != nil {
		return err
	}
	return a.Runner.Run("networkctl", "reload")
}

// InstallUnits copies each component's unit file from the config share into the unit directory.
func (a *Agent) InstallUnits(m guestmanifest.Manifest) error {
	if err := os.MkdirAll(a.UnitDir, 0o755); err != nil {
		return err
	}
	for _, c := range m.Components {
		b, err := os.ReadFile(filepath.Join(a.Root, guestmanifest.ConfigShare, c.Unit))
		if err != nil {
			return fmt.Errorf("read unit %s: %w", c.Unit, err)
		}
		if err := os.WriteFile(filepath.Join(a.UnitDir, c.Unit), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// ViewPath is where the view for a mount is built. Each component has its own, so components that mount the same path with
// different keys do not overwrite each other; the component's unit bind-mounts it over the path the component expects.
func (a *Agent) ViewPath(mt guestmanifest.Mount) string {
	return filepath.Join(a.ViewRoot, mt.Component, mt.Path)
}

// BuildViews builds, for each mount, a view: a directory of symlinks into the share, one per visible key. With Keys set only those
// keys are linked, so a component sees (for example) the CA certificate and not the CA key; without Keys every key is linked.
// Because the links point into the share, a Secret update shows through without rebuilding anything.
func (a *Agent) BuildViews(m guestmanifest.Manifest) error {
	for _, mt := range m.Mounts {
		src := filepath.Join(a.Root, mt.Material)
		keys := mt.Keys
		if len(keys) == 0 {
			var err error
			if keys, err = visibleKeys(src); err != nil {
				return fmt.Errorf("list material %s: %w", mt.Material, err)
			}
		}
		view := a.ViewPath(mt)
		if err := os.RemoveAll(view); err != nil {
			return err
		}
		if err := os.MkdirAll(view, 0o755); err != nil {
			return err
		}
		for _, k := range keys {
			if k == "" || strings.ContainsAny(k, "/\\") || strings.HasPrefix(k, "..") {
				return fmt.Errorf("material %s: unsafe key %q", mt.Material, k)
			}
			if err := os.Symlink(filepath.Join(src, k), filepath.Join(view, k)); err != nil {
				return err
			}
		}
	}
	return nil
}

// visibleKeys lists the keys of a share: its entries, without the kubelet-style bookkeeping entries that start with "..".
func visibleKeys(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "..") {
			keys = append(keys, e.Name())
		}
	}
	slices.Sort(keys)
	return keys, nil
}

// Digest is a hash of a material's visible keys and their contents (following symlinks).
func (a *Agent) Digest(material string) (string, error) {
	dir := filepath.Join(a.Root, material)
	keys, err := visibleKeys(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, k := range keys {
		b, err := os.ReadFile(filepath.Join(dir, k))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EISDIR) {
				continue // a key that vanished mid-scan, or a bookkeeping directory
			}
			return "", err
		}
		_, _ = h.Write([]byte(k))
		_, _ = h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Digests returns the digest of every material the manifest says restarts a component.
func (a *Agent) Digests(m guestmanifest.Manifest) (map[string]string, error) {
	out := map[string]string{}
	for _, c := range m.Components {
		for _, mat := range c.RestartOn {
			if _, ok := out[mat]; ok {
				continue
			}
			d, err := a.Digest(mat)
			if err != nil {
				return nil, err
			}
			out[mat] = d
		}
	}
	return out, nil
}

// Start reloads systemd and enables and starts every component.
func (a *Agent) Start(m guestmanifest.Manifest) error {
	if err := a.Runner.Run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	for _, c := range m.Components {
		if err := a.Runner.Run("systemctl", "enable", "--now", c.Unit); err != nil {
			return err
		}
	}
	return nil
}

// Sync restarts each component whose start-only material changed since last (a map of material to digest) and returns the
// new digests. A component restarts at most once per pass, however many of its materials changed.
func (a *Agent) Sync(m guestmanifest.Manifest, last map[string]string) (map[string]string, []string, error) {
	now, err := a.Digests(m)
	if err != nil {
		return last, nil, err
	}
	var restarted []string
	for _, c := range m.Components {
		for _, mat := range c.RestartOn {
			if old, ok := last[mat]; ok && old != now[mat] {
				if err := a.Runner.Run("systemctl", "restart", c.Unit); err != nil {
					return last, restarted, err
				}
				a.logf("restarted %s: material %s changed", c.Name, mat)
				restarted = append(restarted, c.Name)
				break
			}
		}
	}
	return now, restarted, nil
}

// Report describes each component's state: whether its unit is active, and for a unit that is not, the last lines of its journal and its
// status. The agent prints it to the serial console, so a guest nobody can log into still says why a component is not running.
func (a *Agent) Report(m guestmanifest.Manifest) string {
	var b strings.Builder
	for _, c := range m.Components {
		state, _ := a.Runner.Output("systemctl", "is-active", c.Unit)
		fmt.Fprintf(&b, "%s: %s", c.Name, state)
		if state != "active" {
			st, _ := a.Runner.Output("systemctl", "status", "--no-pager", "-n", "0", c.Unit)
			jl, _ := a.Runner.Output("journalctl", "-u", c.Unit, "-n", "12", "--no-pager", "-o", "cat")
			fmt.Fprintf(&b, "\n--- status ---\n%s\n--- journal ---\n%s\n", st, jl)
		} else {
			b.WriteString("; ")
		}
	}
	return strings.TrimSpace(b.String())
}

// NetworkFacts describes the guest's network as it sees it: the resolver configuration, the addresses and the routes. It is printed
// once after start so a guest nobody can log into says which DNS servers and search domains it was given.
func (a *Agent) NetworkFacts() string {
	var b strings.Builder
	for _, c := range [][]string{
		{"cat", "/etc/resolv.conf"},
		{"resolvectl", "status", "--no-pager"},
		{"ip", "-4", "addr", "show"},
		{"ip", "route"},
	} {
		out, err := a.Runner.Output(c[0], c[1:]...)
		fmt.Fprintf(&b, "$ %s\n%s\n", strings.Join(c, " "), out)
		if err != nil {
			fmt.Fprintf(&b, "(error: %v)\n", err)
		}
	}
	return strings.TrimSpace(b.String())
}
