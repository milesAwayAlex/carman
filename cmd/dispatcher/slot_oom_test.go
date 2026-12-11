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
// command that failed while the container's oom_kill rose has one line
// more on stderr: killed for memory where it ended by signal 9 (or 137, as
// a shell says it), failed while the kernel killed in the pod where it
// ended otherwise (a package manager that says its child's kill with a
// code of its own), with the cause (the pod's limit, or the node, from the
// peak) and what to do; not one that ended well, not one killed with no
// rise, and not in mode record, where the command is run as it is (ADR
// new-oom-contain).
func TestR10_ACommandKilledForMemoryIsSaidByTheWrapper(t *testing.T) {
	_, svc, url := slotDispatcher(t, 2)
	const rise = `printf 'oom 1\noom_kill 1\noom_group_kill 0\n' > "$CG/memory.events"; `
	const killed = "tsc was killed for memory: "
	const failed = "tsc failed while the kernel killed a process of this pod for memory: "
	const atLimit = "the pod reached its memory limit of 256 MiB (its peak so far 256 MiB); oom_kill 0 to 1"
	const said, maybe = ". Do not run it again as it was", "; the pod's supervisor says which. If it was one of this command's, do not run it again as it was"
	for _, tc := range []struct {
		mode, script, peak string
		said               string
	}{
		{slots.ModeOn, rise + "kill -KILL $$", "268435456", killed + atLimit + said},
		{slots.ModeOn, rise + "exit 137", "268435456", killed + atLimit + said},
		// A package manager's child killed, the manager ending 1: said as
		// a possibility (oom_kill counts every process of the pod).
		{slots.ModeOn, rise + `sh -c 'kill -KILL $$'; exit 1`, "268435456", failed + atLimit + maybe},
		{slots.ModeOn, rise + "exit 1", "268435456", failed + atLimit + maybe},
		{slots.ModeOn, rise + "kill -TERM $$", "268435456", failed + atLimit + maybe},
		// The node out of memory, the pod far below its limit.
		{slots.ModeOn, rise + "kill -KILL $$", "52428800", killed + "the node ran out of memory, not the pod: its peak so far 50 MiB is below its limit of 256 MiB; oom_kill 0 to 1" + said},
		{slots.ModeOn, "kill -KILL $$", "268435456", ""},
		{slots.ModeOn, rise + "exit 0", "268435456", ""},
		{slots.ModeRecord, rise + "kill -KILL $$", "268435456", ""},
	} {
		svc.SetMode(context.Background(), tc.mode, "owner")
		cg := t.TempDir()
		os.WriteFile(filepath.Join(cg, "memory.events"), []byte("oom 0\noom_kill 0\noom_group_kill 0\n"), 0o644)
		os.WriteFile(filepath.Join(cg, "memory.max"), []byte("268435456\n"), 0o644)
		os.WriteFile(filepath.Join(cg, "memory.peak"), []byte(tc.peak+"\n"), 0o644)
		c := wrapperProcess(t, url, filepath.Join(t.TempDir(), "mode"), "--as", "tsc", "--", "/bin/sh", "-c", tc.script)
		c.Env = append(c.Env, "BUILD_SLOT_CGROUP="+cg, "CG="+cg)
		var stderr bytes.Buffer
		c.Stderr = &stderr
		c.Run()
		got := stderr.String()
		if tc.said == "" {
			if strings.Contains(got, "for memory") {
				t.Errorf("%s, %q: said %q", tc.mode, tc.script, got)
			}
			continue
		}
		if !strings.Contains(got, "build slot: "+tc.said) ||
			!strings.Contains(got, "leave the whole-repository check to CI") || strings.Count(got, "for memory") != 1 {
			t.Errorf("%s, %q: want %q in %q", tc.mode, tc.script, tc.said, got)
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
