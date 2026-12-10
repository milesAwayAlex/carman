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
