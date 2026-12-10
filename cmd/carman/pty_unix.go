//go:build linux || darwin

package main

import (
	"os"
	"syscall"
	"unsafe"
)

func ioctl(fd, req, arg uintptr) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg); e != 0 {
		return e
	}
	return nil
}

// copySize gives the terminal of to the size of the terminal of from.
func copySize(from, to *os.File) {
	var ws struct{ Row, Col, X, Y uint16 }
	if ioctl(from.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))) == nil && ws.Row > 0 && ws.Col > 0 {
		ioctl(to.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	}
}
