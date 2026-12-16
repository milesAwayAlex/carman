package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestR6_CachesTrimCommand: `dispatcher caches trim` reads its bound from
// the pod's environment (the chart's agent.caches), does nothing without
// one, refuses a bound that is not a size, and trims the pod's Go cache
// over it, saying what it did.
func TestR6_CachesTrimCommand(t *testing.T) {
	home := t.TempDir()
	gocache := filepath.Join(home, ".cache", "go-build")
	old := time.Now().Add(-10 * time.Hour)
	var entries []string
	for _, sub := range []string{"00", "01", "02", "ff"} {
		p := filepath.Join(gocache, sub, "e-d")
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, bytes.Repeat([]byte("x"), 256<<10), 0o644)
		os.Chtimes(p, old, old)
		entries = append(entries, p)
	}
	env := map[string]string{"HOME": home}
	getenv := func(k string) string { return env[k] }
	var out bytes.Buffer
	if err := cachesCmd(context.Background(), getenv, []string{"trim"}, nil, &out); err != nil || !strings.Contains(out.String(), "no bound") {
		t.Fatalf("without a bound: %v %q", err, out.String())
	}
	env["AGENT_CACHE_BOUND"] = "lots"
	if err := cachesCmd(context.Background(), getenv, []string{"trim"}, nil, &out); err == nil {
		t.Fatal("a bound that is not a size is taken")
	}
	env["AGENT_CACHE_BOUND"], env["AGENT_CACHE_KEEP"] = "512Ki", "30m"
	out.Reset()
	if err := cachesCmd(context.Background(), getenv, []string{"trim"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	left := 0
	for _, p := range entries {
		if _, err := os.Stat(p); err == nil {
			left++
		}
	}
	if left == 0 || left == len(entries) || !strings.Contains(out.String(), "caches: go "+gocache) || !strings.Contains(out.String(), "over the bound of 512 KiB; removed") {
		t.Fatalf("%d of %d entries left; said %q", left, len(entries), out.String())
	}
}

// TestR10_DiskWatchSettings: the watch takes its lines and how often it
// reads from the dispatcher's environment (dispatcher.disk), highest line
// first, and refuses what is not a size or a duration; out of a cluster it
// reads nothing, which it tells as unread.
func TestR10_DiskWatchSettings(t *testing.T) {
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	w, err := diskWatch(env("DISPATCHER_DISK_BELOW", "15Gi,25Gi", "DISPATCHER_DISK_EVERY", "2m"), nil, nil)
	if err != nil || len(w.Below) != 2 || w.Below[0] != 25<<30 || w.Every != 2*time.Minute || w.AdmitBelow != 0 || w.Gate != nil {
		t.Fatalf("%+v %v", w, err)
	}
	if _, err := w.Reader.Read(context.Background()); err == nil {
		t.Error("out of a cluster, the watch reads something")
	}
	for _, bad := range [][2]string{{"25 GiB", ""}, {"25Gi", "often"}, {"", ""}} {
		if _, err := diskWatch(env("DISPATCHER_DISK_BELOW", bad[0], "DISPATCHER_DISK_EVERY", bad[1]), nil, nil); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
	// The first line told after DISPATCHER_DISK_AFTER (ADR 0124).
	if w, err := diskWatch(env("DISPATCHER_DISK_BELOW", "25Gi", "DISPATCHER_DISK_AFTER", "1h"), nil, nil); err != nil || w.After != time.Hour {
		t.Errorf("after 1h: %+v %v", w, err)
	}
	for _, bad := range []string{"an hour", "-1h"} {
		if _, err := diskWatch(env("DISPATCHER_DISK_BELOW", "25Gi", "DISPATCHER_DISK_AFTER", bad), nil, nil); err == nil {
			t.Errorf("after %q taken", bad)
		}
	}
}

// TestDiskAdmission_TheHoldNamesTheFilesystemItReads: the line under
// which no new session starts (ADR 0141) is read with the
// filesystem it reads (DISPATCHER_DISK_ADMIT_ON, required with it) and
// the inodes' line in percent; a gate that holds until the first pass
// comes with it; what is not a size, a filesystem or a share is refused.
func TestDiskAdmission_TheHoldNamesTheFilesystemItReads(t *testing.T) {
	env := func(kv ...string) func(string) string {
		m := map[string]string{"DISPATCHER_DISK_BELOW": "25Gi"}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	w, err := diskWatch(env("DISPATCHER_DISK_ADMIT_BELOW", "28Gi", "DISPATCHER_DISK_ADMIT_ON", "image", "DISPATCHER_DISK_ADMIT_INODES_BELOW", "20"), nil, nil)
	if err != nil || w.AdmitBelow != 28<<30 || w.AdmitOn != "image" || w.AdmitInodes != 20 || w.Gate == nil {
		t.Fatalf("admitBelow: %+v %v", w, err)
	}
	if h, held := w.Gate.Held(); !held || !h.Pending {
		t.Errorf("the gate before the first pass: %v %+v", held, h)
	}
	for _, bad := range [][]string{
		{"DISPATCHER_DISK_ADMIT_BELOW", "lots", "DISPATCHER_DISK_ADMIT_ON", "image"},
		{"DISPATCHER_DISK_ADMIT_BELOW", "28Gi"},
		{"DISPATCHER_DISK_ADMIT_BELOW", "28Gi", "DISPATCHER_DISK_ADMIT_ON", "root"},
		{"DISPATCHER_DISK_ADMIT_BELOW", "28Gi", "DISPATCHER_DISK_ADMIT_ON", "image", "DISPATCHER_DISK_ADMIT_INODES_BELOW", "120"},
		{"DISPATCHER_DISK_ADMIT_BELOW", "28Gi", "DISPATCHER_DISK_ADMIT_ON", "image", "DISPATCHER_DISK_ADMIT_INODES_BELOW", "some"},
		{"DISPATCHER_DISK_ADMIT_BELOW", "28Gi", "DISPATCHER_DISK_ADMIT_ON", "image", "DISPATCHER_DISK_FILESYSTEMS", "node:10Gi:noadmit"},
	} {
		if _, err := diskWatch(env(bad...), nil, nil); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
}
