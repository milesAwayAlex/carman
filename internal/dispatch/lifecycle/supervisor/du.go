package supervisor

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"syscall"
	"time"
)

// measureWithin bounds the measure of a session's volume as its pod ends,
// while its session is still on record as on the pod: a volume too large
// to walk in it is said not measured.
const measureWithin = 20 * time.Second

// diskUsage is what the files under dir take on their disk, as du counts
// it: each file's blocks, a file with more than one link once, links not
// followed. It walks the tree once, which is cheap beside what a session
// did in it; past within, or failing to read the top, it gives 0 (not
// known). What it cannot read below the top it leaves out.
func diskUsage(ctx context.Context, dir string, within time.Duration) int64 {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	type key struct{ dev, ino uint64 }
	seen := map[key]bool{}
	var total int64
	errLate := errors.New("late")
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return errLate
		}
		if err != nil {
			if path == dir {
				return err
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			total += info.Size()
			return nil
		}
		if st.Nlink > 1 && !d.IsDir() {
			k := key{uint64(st.Dev), uint64(st.Ino)}
			if seen[k] {
				return nil
			}
			seen[k] = true
		}
		total += int64(st.Blocks) * 512
		return nil
	})
	if err != nil {
		return 0
	}
	return total
}

// measureStopping bounds it in a pod being stopped, whose end has a
// grace of its own.
const measureStopping = 5 * time.Second

// volumeBytes is the session's volume's size as its pod ends.
func (s *Supervisor) volumeBytes(ctx context.Context) int64 {
	if s.Dir == "" {
		return 0
	}
	if ctx.Err() != nil {
		return diskUsage(context.WithoutCancel(ctx), s.Dir, measureStopping)
	}
	// A pod stopped during the walk ends it: its report goes first.
	return diskUsage(ctx, s.Dir, measureWithin)
}
