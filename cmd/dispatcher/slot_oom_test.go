package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"carman/internal/dispatch/slots"
)

// TestR10_ACommandKilledForMemoryIsSaidByTheWrapper: in mode on, a
// command killed by signal 9 (or ending 137, as a shell says it) while the
// container's oom_kill rose has one line more on stderr that says it was
// killed for memory, at what limit, and what to do; not one killed so
// with no rise, not one that failed otherwise, and not in mode record,
// where the command is run as it is (ADR new-oom-contain).
func TestR10_ACommandKilledForMemoryIsSaidByTheWrapper(t *testing.T) {
	_, svc, url := slotDispatcher(t, 2)
	const rise = `printf 'oom 1\noom_kill 1\noom_group_kill 0\n' > "$CG/memory.events"; `
	for _, tc := range []struct {
		mode, script string
		said         bool
	}{
		{slots.ModeOn, rise + "kill -KILL $$", true},
		{slots.ModeOn, rise + "exit 137", true},
		{slots.ModeOn, "kill -KILL $$", false},
		{slots.ModeOn, rise + "exit 1", false},
		{slots.ModeOn, rise + "kill -TERM $$", false},
		{slots.ModeRecord, rise + "kill -KILL $$", false},
	} {
		svc.SetMode(context.Background(), tc.mode, "owner")
		cg := t.TempDir()
		os.WriteFile(filepath.Join(cg, "memory.events"), []byte("oom 0\noom_kill 0\noom_group_kill 0\n"), 0o644)
		os.WriteFile(filepath.Join(cg, "memory.max"), []byte("268435456\n"), 0o644)
		c := wrapperProcess(t, url, filepath.Join(t.TempDir(), "mode"), "--as", "tsc", "--", "/bin/sh", "-c", tc.script)
		c.Env = append(c.Env, "BUILD_SLOT_CGROUP="+cg, "CG="+cg)
		var stderr bytes.Buffer
		c.Stderr = &stderr
		c.Run()
		got := stderr.String()
		said := strings.Contains(got, "tsc was killed for memory: the pod reached its memory limit of 256 MiB (oom_kill 0 to 1)") &&
			strings.Contains(got, "leave the whole-repository check to CI")
		if said != tc.said || strings.Count(got, "killed for memory") > 1 {
			t.Errorf("%s, %q: said %v, want %v: %q", tc.mode, tc.script, said, tc.said, got)
		}
	}
	// No cgroup to read: nothing said, the command's end as it was.
	svc.SetMode(context.Background(), slots.ModeOn, "owner")
	c := wrapperProcess(t, url, filepath.Join(t.TempDir(), "mode"), "--as", "tsc", "--", "/bin/sh", "-c", "exit 137")
	c.Env = append(c.Env, "BUILD_SLOT_CGROUP="+t.TempDir())
	var stderr bytes.Buffer
	c.Stderr = &stderr
	c.Run()
	if c.ProcessState.ExitCode() != 137 || strings.Contains(stderr.String(), "memory") {
		t.Errorf("no cgroup: exit %d, said %q", c.ProcessState.ExitCode(), stderr.String())
	}
}
