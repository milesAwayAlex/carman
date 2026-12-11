//go:build unix

package sharedtree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// lockWait takes an exclusive lock on file (made if missing), trying until
// wait has passed or ctx ends. The lock is the open file's, so two pods,
// or two callers in one process, exclude each other, and it goes with the
// process that held it.
func lockWait(ctx context.Context, file string, wait time.Duration) (func(), error) {
	deadline := time.Now().Add(wait)
	for {
		unlock, ok, err := tryLock(file)
		if err != nil || ok {
			return unlock, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s is held by another pod's git (waited %s)", file, wait)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// tryLock takes an exclusive lock on file if nobody holds it.
func tryLock(file string) (func(), bool, error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, true, nil
}
