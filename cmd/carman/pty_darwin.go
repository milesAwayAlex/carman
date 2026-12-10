package main

import (
	"bytes"
	"os"
	"syscall"
	"unsafe"
)

// openPTY opens a new pseudo-terminal: its master, and its terminal end.
func openPTY() (master, term *os.File, err error) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	var name [128]byte
	for _, op := range []struct {
		req uintptr
		arg uintptr
	}{{syscall.TIOCPTYGRANT, 0}, {syscall.TIOCPTYUNLK, 0}, {syscall.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name))}} {
		if err := ioctl(m.Fd(), op.req, op.arg); err != nil {
			m.Close()
			return nil, nil, err
		}
	}
	path := string(name[:max(0, bytes.IndexByte(name[:], 0))])
	t, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		m.Close()
		return nil, nil, err
	}
	return m, t, nil
}
