//go:build !linux

package toolcache

import "syscall"

// The job runs on Linux; elsewhere (a test on a Mac) a binary's orphans
// are not followed and a version is replaced in two steps.
func becomeSubreaper() error     { return nil }
func sweep()                     {}
func exchange(a, b string) error { return syscall.ENOSYS }
