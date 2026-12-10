package toolcache

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// becomeSubreaper makes this process the one a binary under test's
// orphans are handed to, however they left its process group.
// It is also made not dumpable, so that a binary under test, the same
// user, cannot attach to it (ptrace) and add to what passed.
func becomeSubreaper() error {
	const prSetChildSubreaper, prSetDumpable = 36, 4
	for _, op := range [][2]uintptr{{prSetChildSubreaper, 1}, {prSetDumpable, 0}} {
		if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, op[0], op[1], 0); e != 0 {
			return e
		}
	}
	return nil
}

// sweep ends every process this one is the parent of, and those they
// leave to it in turn, until none is left. As the container's first
// process it also ends everything else in the container.
func sweep() {
	if os.Getpid() == 1 {
		syscall.Kill(-1, syscall.SIGKILL)
	}
	for range 1000 {
		kids := children(os.Getpid())
		if len(kids) == 0 {
			return
		}
		for _, pid := range kids {
			syscall.Kill(pid, syscall.SIGKILL)
			var ws syscall.WaitStatus
			syscall.Wait4(pid, &ws, 0, nil)
		}
	}
}

// children lists the processes whose parent is ppid.
func children(ppid int) []int {
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	var out []int
	for _, f := range stats {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: comm may hold anything, so after its last ')'.
		i := strings.LastIndexByte(string(b), ')')
		if i < 0 {
			continue
		}
		fields := strings.Fields(string(b[i+1:]))
		if len(fields) < 2 {
			continue
		}
		if p, _ := strconv.Atoi(fields[1]); p == ppid {
			pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(f)))
			out = append(out, pid)
		}
	}
	return out
}

// exchange swaps two paths in one step (renameat2's RENAME_EXCHANGE).
func exchange(a, b string) error {
	nr := map[string]uintptr{"amd64": 316, "arm64": 276}[runtime.GOARCH]
	if nr == 0 {
		return syscall.ENOSYS
	}
	pa, err := syscall.BytePtrFromString(a)
	if err != nil {
		return err
	}
	pb, err := syscall.BytePtrFromString(b)
	if err != nil {
		return err
	}
	const atFDCWD = ^uintptr(99) // -100
	const renameExchange = 2
	if _, _, e := syscall.Syscall6(nr, atFDCWD, uintptr(unsafe.Pointer(pa)), atFDCWD, uintptr(unsafe.Pointer(pb)), renameExchange, 0); e != 0 {
		return e
	}
	return nil
}
