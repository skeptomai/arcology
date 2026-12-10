package guestagent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skeptomai/arcology/internal/guestmanifest"
)

type fakeRunner struct {
	calls   []string
	mounted bool              // what the fake mountpoint check reports
	outputs map[string]string // canned output by command line
}

func (f *fakeRunner) Output(name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, line)
	return f.outputs[line], nil
}

func (f *fakeRunner) Run(name string, args ...string) error {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if name == "mountpoint" && !f.mounted {
		return errors.New("not a mountpoint")
	}
	return nil
}

const (
	schedulerName = "kube-scheduler"
	apiserverName = "kube-apiserver"
	apiserverUnit = "kube-apiserver.service"
	schedulerUnit = "kube-scheduler.service"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newAgent(t *testing.T) (*Agent, *fakeRunner, string) {
	t.Helper()
	dir := t.TempDir()
	fr := &fakeRunner{}
	return &Agent{Root: filepath.Join(dir, "material"), ViewRoot: filepath.Join(dir, "views"), UnitDir: filepath.Join(dir, "units"), NetworkDir: filepath.Join(dir, "network"), DiskDir: filepath.Join(dir, "disks"), Runner: fr}, fr, dir
}

func TestBuildViewsLimitsKeysAndFollowsUpdates(t *testing.T) {
	a, _, _ := newAgent(t)
	write(t, filepath.Join(a.Root, "ca", "tls.crt"), "CERT")
	write(t, filepath.Join(a.Root, "ca", "tls.key"), "SECRET-KEY")
	write(t, filepath.Join(a.Root, "ca", "..data", "ignored"), "x")
	limited := guestmanifest.Mount{Component: apiserverName, Material: "ca", Path: "/pki/ca", Keys: []string{"tls.crt"}}
	all := guestmanifest.Mount{Component: "kube-controller-manager", Material: "ca", Path: "/pki/ca-all"}
	if err := a.BuildViews(guestmanifest.Manifest{Mounts: []guestmanifest.Mount{limited, all}}); err != nil {
		t.Fatal(err)
	}
	lv, av := a.ViewPath(limited), a.ViewPath(all)
	if b, err := os.ReadFile(filepath.Join(lv, "tls.crt")); err != nil || string(b) != "CERT" {
		t.Fatalf("limited view: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(lv, "tls.key")); err == nil {
		t.Error("the CA key is visible in a view limited to tls.crt")
	}
	if _, err := os.Stat(filepath.Join(av, "tls.key")); err != nil {
		t.Errorf("an unlimited view lost a key: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(av, "..data")); err == nil {
		t.Error("bookkeeping entry leaked into a view")
	}
	// An update to the share shows through the symlink with no rebuild.
	write(t, filepath.Join(a.Root, "ca", "tls.crt"), "NEW-CERT")
	if b, _ := os.ReadFile(filepath.Join(lv, "tls.crt")); string(b) != "NEW-CERT" {
		t.Errorf("view did not follow the update: %q", b)
	}
}

// Two components mount the same path with different keys (the apiserver needs the service account public key, the controller
// manager only the private key). In one file system the second view used to overwrite the first, so the apiserver lost its key.
func TestComponentsMountingTheSamePathKeepTheirOwnViews(t *testing.T) {
	a, _, _ := newAgent(t)
	write(t, filepath.Join(a.Root, "sa", "tls.crt"), "PUB")
	write(t, filepath.Join(a.Root, "sa", "tls.key"), "PRIV")
	api := guestmanifest.Mount{Component: apiserverName, Material: "sa", Path: "/etc/kubernetes/pki/sa"}
	cm := guestmanifest.Mount{Component: "kube-controller-manager", Material: "sa", Path: "/etc/kubernetes/pki/sa", Keys: []string{"tls.key"}}
	if err := a.BuildViews(guestmanifest.Manifest{Mounts: []guestmanifest.Mount{api, cm}}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"tls.crt", "tls.key"} {
		if _, err := os.Stat(filepath.Join(a.ViewPath(api), f)); err != nil {
			t.Errorf("the apiserver lost %s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(a.ViewPath(cm), "tls.crt")); err == nil {
		t.Error("the controller manager can see the public key it was not given")
	}
	if a.ViewPath(api) == a.ViewPath(cm) {
		t.Error("two components share a view directory")
	}
}

func TestBuildViewsRejectsUnsafeKeys(t *testing.T) {
	a, _, dir := newAgent(t)
	write(t, filepath.Join(a.Root, "ca", "tls.crt"), "x")
	for _, k := range []string{"../etc/passwd", "a/b", ".."} {
		m := guestmanifest.Manifest{Mounts: []guestmanifest.Mount{{Component: "c", Material: "ca", Path: filepath.Join(dir, "p"), Keys: []string{k}}}}
		if err := a.BuildViews(m); err == nil {
			t.Errorf("unsafe key %q accepted", k)
		}
	}
}

func TestSyncRestartsOnlyWhenStartOnlyMaterialChanges(t *testing.T) {
	a, fr, _ := newAgent(t)
	write(t, filepath.Join(a.Root, "cert", "tls.crt"), "v1")
	write(t, filepath.Join(a.Root, "ca", "tls.crt"), "ca1")
	m := guestmanifest.Manifest{Components: []guestmanifest.Component{
		{Name: apiserverName, Unit: apiserverUnit, RestartOn: []string{"cert"}},
		{Name: schedulerName, Unit: schedulerUnit},
	}}
	last, err := a.Digests(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, restarted, err := a.Sync(m, last); err != nil || len(restarted) != 0 {
		t.Fatalf("nothing changed but restarted %v (%v)", restarted, err)
	}
	write(t, filepath.Join(a.Root, "ca", "tls.crt"), "ca2") // live material: no restart
	if _, restarted, _ := a.Sync(m, last); len(restarted) != 0 {
		t.Errorf("live material change restarted %v", restarted)
	}
	write(t, filepath.Join(a.Root, "cert", "tls.crt"), "v2") // start-only material: restart that component only
	now, restarted, err := a.Sync(m, last)
	if err != nil || len(restarted) != 1 || restarted[0] != apiserverName {
		t.Fatalf("restarted = %v (%v), want only kube-apiserver", restarted, err)
	}
	if got := fr.calls[len(fr.calls)-1]; got != "systemctl restart kube-apiserver.service" {
		t.Errorf("last command = %q", got)
	}
	if _, restarted, _ := a.Sync(m, now); len(restarted) != 0 {
		t.Errorf("restarted again with no further change: %v", restarted)
	}
}

func TestInstallUnitsAndStart(t *testing.T) {
	a, fr, _ := newAgent(t)
	write(t, filepath.Join(a.Root, guestmanifest.ConfigShare, apiserverUnit), "[Unit]\n")
	m := guestmanifest.Manifest{Components: []guestmanifest.Component{{Name: apiserverName, Unit: apiserverUnit}}}
	if err := a.InstallUnits(m); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(a.UnitDir, apiserverUnit)); err != nil || string(b) != "[Unit]\n" {
		t.Fatalf("unit not installed: %q %v", b, err)
	}
	if err := a.Start(m); err != nil {
		t.Fatal(err)
	}
	want := []string{"systemctl daemon-reload", "systemctl enable --now kube-apiserver.service"}
	if len(fr.calls) != 2 || fr.calls[0] != want[0] || fr.calls[1] != want[1] {
		t.Errorf("commands = %v, want %v", fr.calls, want)
	}
	if err := a.InstallUnits(guestmanifest.Manifest{Components: []guestmanifest.Component{{Unit: "missing.service"}}}); err == nil {
		t.Error("a missing unit file was not reported")
	}
}

func TestLoadManifestAndMountSharesByName(t *testing.T) {
	a, fr, _ := newAgent(t)
	write(t, filepath.Join(a.Root, guestmanifest.ConfigShare, guestmanifest.ManifestFile), `{"version":"v1.35.5","components":[{"name":"x","unit":"x.service"}],"mounts":[{"component":"x","material":"ca","path":"/p"},{"component":"x","material":"ca","path":"/q"},{"component":"x","material":"sa","path":"/r"}]}`)
	if err := a.MountShare(guestmanifest.ConfigShare); err != nil {
		t.Fatal(err)
	}
	m, err := a.LoadManifest()
	if err != nil || m.Version != "v1.35.5" || len(m.Components) != 1 {
		t.Fatalf("manifest = %+v, %v", m, err)
	}
	if err := a.MountMaterial(m); err != nil {
		t.Fatal(err)
	}
	var mounts []string
	for _, c := range fr.calls {
		if strings.HasPrefix(c, "mount -t virtiofs") {
			mounts = append(mounts, strings.Fields(c)[3])
		}
	}
	if strings.Join(mounts, ",") != "guest-config,ca,sa" { // each share once, config first
		t.Errorf("mounted %v, want guest-config, ca, sa (each once)", mounts)
	}
	fr.calls, fr.mounted = nil, true // already mounted: nothing is mounted again
	if err := a.MountMaterial(m); err != nil {
		t.Fatal(err)
	}
	for _, c := range fr.calls {
		if strings.HasPrefix(c, "mount -t virtiofs") {
			t.Errorf("remounted a share that is already mounted: %s", c)
		}
	}
}

func TestReportExplainsAComponentThatIsNotRunning(t *testing.T) {
	a, fr, _ := newAgent(t)
	fr.outputs = map[string]string{
		"systemctl is-active kube-apiserver.service":                   "failed",
		"systemctl is-active " + schedulerUnit:                         "active",
		"journalctl -u kube-apiserver.service -n 12 --no-pager -o cat": "command failed err=open tls.crt: no such file",
	}
	m := guestmanifest.Manifest{Components: []guestmanifest.Component{
		{Name: apiserverName, Unit: apiserverUnit}, {Name: schedulerName, Unit: schedulerUnit}}}
	got := a.Report(m)
	for _, want := range []string{"kube-apiserver: failed", "command failed err=open tls.crt", "kube-scheduler: active"} {
		if !strings.Contains(got, want) {
			t.Errorf("report missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "kube-scheduler: active\n---") {
		t.Error("an active component got a failure dump")
	}
}

func TestNetworkFactsListsTheResolverAndRoutes(t *testing.T) {
	a, fr, _ := newAgent(t)
	fr.outputs = map[string]string{"cat /etc/resolv.conf": "nameserver 10.43.0.10", "ip route": "default via 10.0.2.1"}
	got := a.NetworkFacts()
	for _, want := range []string{"$ cat /etc/resolv.conf", "nameserver 10.43.0.10", "$ resolvectl status --no-pager", "default via 10.0.2.1"} {
		if !strings.Contains(got, want) {
			t.Errorf("network facts missing %q:\n%s", want, got)
		}
	}
}

func TestConfigureDNSWritesTheSearchDomainsAndReloads(t *testing.T) {
	a, fr, dir := newAgent(t)
	m := guestmanifest.Manifest{DNSSearch: []string{"ns.svc.cluster.local", "svc.cluster.local", "cluster.local"}}
	if err := a.ConfigureDNS(m); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "network", "10-dhcp.network.d", "10-search.conf"))
	if err != nil || !strings.Contains(string(b), "Domains=ns.svc.cluster.local svc.cluster.local cluster.local") {
		t.Fatalf("drop-in = %q, %v", b, err)
	}
	if len(fr.calls) != 1 || fr.calls[0] != "networkctl reload" {
		t.Errorf("commands = %v, want a networkctl reload", fr.calls)
	}
	fr.calls = nil
	if err := a.ConfigureDNS(guestmanifest.Manifest{}); err != nil || len(fr.calls) != 0 {
		t.Errorf("no search domains should do nothing: %v %v", err, fr.calls)
	}
}

// With CloudInit delivery a share is a read-only disk whose serial is its name (cut to 20 characters); with virtiofs it is a device
// mounted by tag. The agent picks by what is present.
func TestMountShareUsesTheDiskWhenThereIsOneAndVirtiofsOtherwise(t *testing.T) {
	a, fr, dir := newAgent(t)
	write(t, filepath.Join(dir, "disks", "virtio-ca"), "") // a stand-in for the disk's by-id link
	if err := a.MountShare("ca"); err != nil {
		t.Fatal(err)
	}
	long := "controller-manager-kubeconfig"
	write(t, filepath.Join(dir, "disks", "virtio-controller-manager-k"), "") // the serial is cut to 20 characters
	if err := a.MountShare(long); err != nil {
		t.Fatal(err)
	}
	if err := a.MountShare("sa"); err != nil { // no disk: virtiofs
		t.Fatal(err)
	}
	var mounts []string
	for _, c := range fr.calls {
		if strings.HasPrefix(c, "mount ") {
			mounts = append(mounts, c)
		}
	}
	want := []string{
		"mount -o ro " + filepath.Join(dir, "disks", "virtio-ca") + " " + filepath.Join(a.Root, "ca"),
		"mount -o ro " + filepath.Join(dir, "disks", "virtio-controller-manager-k") + " " + filepath.Join(a.Root, long),
		"mount -t virtiofs sa " + filepath.Join(a.Root, "sa"),
	}
	if strings.Join(mounts, "\n") != strings.Join(want, "\n") {
		t.Errorf("mounts:\n%s\nwant:\n%s", strings.Join(mounts, "\n"), strings.Join(want, "\n"))
	}
}

func TestDebugStopStopsAndRestartsNamedComponents(t *testing.T) {
	a, fr, _ := newAgent(t)
	m := guestmanifest.Manifest{Components: []guestmanifest.Component{
		{Name: apiserverName, Unit: apiserverUnit}, {Name: schedulerName, Unit: schedulerUnit}}}
	cfg := filepath.Join(a.Root, guestmanifest.ConfigShare)
	if changed, err := a.ApplyDebugStop(m); err != nil || len(changed) != 0 {
		t.Fatalf("with no debug key nothing should change: %v %v", changed, err)
	}
	write(t, filepath.Join(cfg, guestmanifest.DebugStopFile), "kube-apiserver\n")
	changed, err := a.ApplyDebugStop(m)
	if err != nil || len(changed) != 1 || changed[0] != "stopped kube-apiserver" {
		t.Fatalf("changed = %v (%v), want only kube-apiserver stopped", changed, err)
	}
	if got := fr.calls[len(fr.calls)-1]; got != "systemctl stop "+apiserverUnit {
		t.Errorf("last command = %q", got)
	}
	if changed, _ := a.ApplyDebugStop(m); len(changed) != 0 {
		t.Errorf("stopped again with no change: %v", changed)
	}
	if err := os.Remove(filepath.Join(cfg, guestmanifest.DebugStopFile)); err != nil {
		t.Fatal(err)
	}
	changed, _ = a.ApplyDebugStop(m)
	if len(changed) != 1 || changed[0] != "started kube-apiserver" {
		t.Errorf("changed = %v, want kube-apiserver started again", changed)
	}
}
