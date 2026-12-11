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
// (28Gi as shipped, as docs/capacity.md gives it while lead sessions have
// volumes of their own), the filesystem it reads (admitOn: image, the
// state disk where sessions' volumes are) and the inodes' own line (20%);
// null gives it none (the watch only tells); with the watch off, nothing;
// a line that is not a size, or is nothing, a filesystem that is not the
// kubelet's and a share that is not one are refused.
func TestDiskAdmission_TheChartGivesTheLineUnderWhichNoSessionStarts(t *testing.T) {
	env := diskEnv(t, "--set", "dispatcher.disk.enabled=true")
	if env["DISPATCHER_DISK_ADMIT_BELOW"] != "28Gi" || env["DISPATCHER_DISK_ADMIT_ON"] != "image" || env["DISPATCHER_DISK_ADMIT_INODES_BELOW"] != "20" {
		t.Errorf("as shipped: %q, on %q, inodes %q", env["DISPATCHER_DISK_ADMIT_BELOW"], env["DISPATCHER_DISK_ADMIT_ON"], env["DISPATCHER_DISK_ADMIT_INODES_BELOW"])
	}
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true", "--set", "dispatcher.disk.admitOn=node", "--set", "dispatcher.disk.admitInodesBelow=null"); env["DISPATCHER_DISK_ADMIT_ON"] != "node" || env["DISPATCHER_DISK_ADMIT_INODES_BELOW"] != "" {
		t.Errorf("one disk, inodes as a share: on %q, inodes %q", env["DISPATCHER_DISK_ADMIT_ON"], env["DISPATCHER_DISK_ADMIT_INODES_BELOW"])
	}
	for _, bad := range [][2]string{{"dispatcher.disk.admitOn", "root"}, {"dispatcher.disk.admitOn", ""}, {"dispatcher.disk.admitInodesBelow", "120"}, {"dispatcher.disk.admitInodesBelow", "some"}} {
		if _, err := helmTemplate(t, "--set", "dispatcher.disk.enabled=true", "--set-string", bad[0]+"="+bad[1]); err == nil || !strings.Contains(err.Error(), bad[0]) {
			t.Errorf("%s %q rendered: %v", bad[0], bad[1], err)
		}
	}
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true", "--set", "dispatcher.disk.admitBelow=30Gi"); env["DISPATCHER_DISK_ADMIT_BELOW"] != "30Gi" {
		t.Errorf("set: %q", env["DISPATCHER_DISK_ADMIT_BELOW"])
	}
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true", "--set", "dispatcher.disk.admitBelow=null"); env["DISPATCHER_DISK_ADMIT_BELOW"] != "" || env["DISPATCHER_DISK_ADMIT_ON"] != "" {
		t.Errorf("null: %q on %q", env["DISPATCHER_DISK_ADMIT_BELOW"], env["DISPATCHER_DISK_ADMIT_ON"])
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
// 10Gi and 7Gi; a name that is no filesystem of the kubelet's, a line
// that is not a size, or the admit: false of before (the hold names its
// own filesystem) is refused. An agent's pod that is not interactive has
// its home and /work limited (agent.emptyDirLimits, 12Gi and 8Gi as
// shipped); null for none; a limit that is not a size is refused. A
// standing agent's pod has no limit, and its home is its own volume.
func TestDiskAdmission_EachFilesystemHasItsLinesAndAPodItsLimits(t *testing.T) {
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true"); env["DISPATCHER_DISK_FILESYSTEMS"] != "node:10Gi,7Gi" {
		t.Errorf("as shipped: %q", env["DISPATCHER_DISK_FILESYSTEMS"])
	}
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true", "--set", "dispatcher.disk.filesystems=null"); env["DISPATCHER_DISK_FILESYSTEMS"] != "" {
		t.Errorf("null: %q", env["DISPATCHER_DISK_FILESYSTEMS"])
	}
	if env := diskEnv(t, "--set", "dispatcher.disk.enabled=true", "--set-json", `dispatcher.disk.filesystems={"image":{"below":["30Gi"]},"node":null}`); env["DISPATCHER_DISK_FILESYSTEMS"] != "image:30Gi" {
		t.Errorf("image's own, the hold reading it: %q", env["DISPATCHER_DISK_FILESYSTEMS"])
	}
	for _, bad := range []string{`{"root":{"below":["10Gi"]}}`, `{"node":{"below":["lots"]}}`, `{"node":{"below":[]}}`, `{"node":{"below":["10Gi"],"admit":false}}`} {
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
	// A standing agent (the desk's, the platform's): no limit on its pod,
	// and its home its own volume, which keeps the owner's work trees.
	for _, d := range render(t, "--set-json", `agents=[{"name":"desk","interactive":true}]`) {
		doc := string(d)
		if !strings.Contains(doc, "kind: StatefulSet") || !strings.Contains(doc, "agent-desk") {
			continue
		}
		if strings.Contains(doc, "sizeLimit") || !strings.Contains(doc, "volumeClaimTemplates") {
			t.Errorf("a standing agent's pod is limited, or its home is no volume:\n%s", doc)
		}
		return
	}
	t.Error("no standing agent's StatefulSet rendered")
}
