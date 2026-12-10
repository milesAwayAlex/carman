package main

import (
	"os"
	"syscall"
	"unsafe"
)

// guarded: a heavy command in its slot runs under the guard.
const guarded = true

// deathSignal has the kernel send sig to a child when the thread that
// started it ends.
func deathSignal(sig syscall.Signal) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: sig}
}

// subreaper makes this process the reaper of the orphans under it.
func subreaper() {
	const prSetChildSubreaper = 36
	syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0)
}

// defaultSignal sets sig's action to the default (the Go runtime's own
// handler would not end the process by it) and unblocks it in this
// thread.
func defaultSignal(sig syscall.Signal) {
	// struct sigaction as the kernel reads it: handler, flags, restorer,
	// mask; all zero is SIG_DFL.
	var sa [4]uint64
	syscall.RawSyscall6(syscall.SYS_RT_SIGACTION, uintptr(sig), uintptr(unsafe.Pointer(&sa)), 0, 8, 0, 0)
	set := uint64(1) << (uint(sig) - 1)
	const sigUnblock = 1
	syscall.RawSyscall6(syscall.SYS_RT_SIGPROCMASK, sigUnblock, uintptr(unsafe.Pointer(&set)), 0, 8, 0, 0)
}

// raise sends sig to this thread.
func raise(sig syscall.Signal) {
	_ = syscall.Tgkill(os.Getpid(), syscall.Gettid(), sig)
}
