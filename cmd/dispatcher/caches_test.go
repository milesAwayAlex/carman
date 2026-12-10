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
	w, err := diskWatch("15Gi,25Gi", "2m", "", nil, nil, nil, nil)
	if err != nil || len(w.Below) != 2 || w.Below[0] != 25<<30 || w.Every != 2*time.Minute || w.AdmitBelow != 0 {
		t.Fatalf("%+v %v", w, err)
	}
	// The line under which no new session starts (ADR new-disk-admission).
	if w, err := diskWatch("25Gi", "", "25Gi", nil, nil, nil, nil); err != nil || w.AdmitBelow != 25<<30 {
		t.Fatalf("admitBelow: %+v %v", w, err)
	}
	if _, err := diskWatch("25Gi", "", "lots", nil, nil, nil, nil); err == nil {
		t.Error("an admitBelow that is not a size taken")
	}
	if _, err := w.Reader.Read(context.Background()); err == nil {
		t.Error("out of a cluster, the watch reads something")
	}
	for _, bad := range [][2]string{{"25 GiB", ""}, {"25Gi", "often"}, {"", ""}} {
		if _, err := diskWatch(bad[0], bad[1], "", nil, nil, nil, nil); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
}
