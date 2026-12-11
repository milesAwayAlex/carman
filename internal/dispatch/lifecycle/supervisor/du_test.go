package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestDiskAdmission_ASessionsVolumeIsMeasuredAsDuCountsIt: what the files
// take on the disk, a file with two links once, a link not followed; a
// walk past its time, or a directory not there, is not known (0).
func TestDiskAdmission_ASessionsVolumeIsMeasuredAsDuCountsIt(t *testing.T) {
	dir := t.TempDir()
	big := make([]byte, 1<<20)
	for i := range big {
		big[i] = byte(i)
	}
	if err := os.MkdirAll(filepath.Join(dir, "work", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "work", "a", "f"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "work", "a", "f"), filepath.Join(dir, "work", "g")); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "h"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	var want int64
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && p != filepath.Join(dir, "work", "g") {
			want += int64(info.Sys().(*syscall.Stat_t).Blocks) * 512
		}
		return nil
	})
	got := diskUsage(context.Background(), dir, time.Minute)
	if got != want || got < 1<<20 || got > 2<<20 {
		t.Errorf("measured %d, want %d (one MiB once, and the directories)", got, want)
	}
	if got := diskUsage(context.Background(), filepath.Join(dir, "none"), time.Minute); got != 0 {
		t.Errorf("a directory not there: %d", got)
	}
	if got := diskUsage(context.Background(), dir, 0); got != 0 {
		t.Errorf("past its time: %d", got)
	}
}
