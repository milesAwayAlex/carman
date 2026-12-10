//go:build !linux

package main

import (
	"os"
	"syscall"
)

// The build slots are kept for agents' pods, which run on Linux: elsewhere
// a heavy command in its slot runs with no guard, and the wrapper ends by
// its command's signal where the Go runtime allows it.

const guarded = false

func deathSignal(syscall.Signal) *syscall.SysProcAttr { return nil }

func subreaper() {}

func defaultSignal(syscall.Signal) {}

func raise(sig syscall.Signal) { _ = syscall.Kill(os.Getpid(), sig) }
