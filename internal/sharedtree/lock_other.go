//go:build !unix

package sharedtree

import (
	"context"
	"time"
)

// No file locks here: one process at a time is assumed.
func lockWait(context.Context, string, time.Duration) (func(), error) { return func() {}, nil }

func tryLock(string) (func(), bool, error) { return func() {}, true, nil }
