//go:build !linux

package supervisor

// BecomeSubreaper does nothing where there is no such thing.
func BecomeSubreaper() error { return nil }

// Reap does nothing where processes are not read from /proc.
func Reap(tracked func(pid int) bool) {}
