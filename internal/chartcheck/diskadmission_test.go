package chartcheck

import (
	"strings"
	"testing"
)

// diskEnv is the dispatcher's environment as the values render it.
func diskEnv(t *testing.T, args ...string) map[string]string {
	t.Helper()
	docs, err := helmTemplate(t, args...)
	if err != nil {
		t.Fatal(err)
	}
	return dispatcherEnv(t, docs)
}

// TestDiskAdmission_TheChartGivesTheLineUnderWhichNoSessionStarts: with
// the disk watch on, the dispatcher is given dispatcher.disk.admitBelow
// (the 25Gi line as shipped); null gives it none (the watch only tells);
// with the watch off, nothing; a line that is not a size, or is nothing,
// is refused.
func TestDiskAdmission_TheChartGivesTheLineUnderWhichNoSessionStarts(t *testing.T) {
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true"); env["DISPATCHER_DISK_ADMIT_BELOW"] != "25Gi" {
		t.Errorf("as shipped: %q", env["DISPATCHER_DISK_ADMIT_BELOW"])
	}
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true", "--set", "dispatcher.disk.admitBelow=30Gi"); env["DISPATCHER_DISK_ADMIT_BELOW"] != "30Gi" {
		t.Errorf("set: %q", env["DISPATCHER_DISK_ADMIT_BELOW"])
	}
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true", "--set", "dispatcher.disk.admitBelow=null"); env["DISPATCHER_DISK_ADMIT_BELOW"] != "" {
		t.Errorf("null: %q", env["DISPATCHER_DISK_ADMIT_BELOW"])
	}
	if _, ok := diskEnv(t)["DISPATCHER_DISK_ADMIT_BELOW"]; ok {
		t.Error("given with the watch off")
	}
	for _, bad := range []string{"25 GiB", "0Gi", "lots"} {
		if _, err := helmTemplate(t, "--set", "dispatcher.disk.enabled=true", "--set-string", "dispatcher.disk.admitBelow="+bad); err == nil || !strings.Contains(err.Error(), "dispatcher.disk.admitBelow") {
			t.Errorf("admitBelow %q rendered: %v", bad, err)
		}
	}
}

// TestDiskAdmission_EachFilesystemHasItsLinesAndAPodItsLimits: as shipped,
// the kubelet's own filesystem (the root disk) has lines of its own,
// 10Gi and 7Gi, out of the hold; a name that is no filesystem of the
// kubelet's, or a line that is not a size, is refused. An agent's pod
// that is not interactive has its home and /work limited
// (agent.emptyDirLimits, 12Gi and 8Gi as shipped); null for none; a limit
// that is not a size is refused.
func TestDiskAdmission_EachFilesystemHasItsLinesAndAPodItsLimits(t *testing.T) {
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true"); env["DISPATCHER_DISK_FILESYSTEMS"] != "node:10Gi,7Gi:noadmit" {
		t.Errorf("as shipped: %q", env["DISPATCHER_DISK_FILESYSTEMS"])
	}
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true", "--set", "dispatcher.disk.filesystems=null"); env["DISPATCHER_DISK_FILESYSTEMS"] != "" {
		t.Errorf("null: %q", env["DISPATCHER_DISK_FILESYSTEMS"])
	}
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true", "--set-json", `dispatcher.disk.filesystems={"image":{"below":["30Gi"]},"node":null}`); env["DISPATCHER_DISK_FILESYSTEMS"] != "image:30Gi" {
		t.Errorf("image's own, the hold reading it: %q", env["DISPATCHER_DISK_FILESYSTEMS"])
	}
	for _, bad := range []string{`{"root":{"below":["10Gi"]}}`, `{"node":{"below":["lots"]}}`, `{"node":{"below":[]}}`} {
		if _, err := helmTemplate(t, "--set", "dispatcher.disk.enabled=true", "--set-json", "dispatcher.disk.filesystems="+bad); err == nil || !strings.Contains(err.Error(), "dispatcher.disk.filesystems") {
			t.Errorf("%s rendered: %v", bad, err)
		}
	}

	pod := func(args ...string) string {
		var all []string
		for _, d := range render(t, args...) {
			all = append(all, string(d))
		}
		return strings.Join(all, "\n---\n")
	}
	out := pod()
	if !strings.Contains(out, "- name: home\n") || !strings.Contains(out, "emptyDir: {sizeLimit: 12Gi}") || !strings.Contains(out, "emptyDir: {sizeLimit: 8Gi}") {
		t.Errorf("as shipped, no limits on home and work")
	}
	if out := pod("--set", "agent.emptyDirLimits=null"); strings.Contains(out, "sizeLimit: 12Gi") || strings.Contains(out, "sizeLimit: 8Gi") {
		t.Errorf("null: limited")
	}
	if _, err := helmTemplate(t, "--set-json", `agents=[{"name":"w","lifecycle":"sessions"}]`, "--set-string", "agent.emptyDirLimits.home=lots"); err == nil || !strings.Contains(err.Error(), "agent.emptyDirLimits.home") {
		t.Errorf("a limit that is not a size: %v", err)
	}
}
