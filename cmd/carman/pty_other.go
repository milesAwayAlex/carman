//go:build !linux && !darwin

package main

import (
	"errors"
	"os"
)

func openPTY() (master, term *os.File, err error) {
	return nil, nil, errors.New("a terminal of its own for kubectl is opened only on Linux and macOS")
}

func ioctl(fd, req, arg uintptr) error { return errors.New("no ioctl here") }

func copySize(from, to *os.File) {}
