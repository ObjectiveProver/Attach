package main

import "syscall"

const (
	getTermios        = syscall.TCGETS
	setTermios        = syscall.TCSETS
	setTermiosDiscard = syscall.TCSETS + 2 // TCSETSF, not in package syscall
)

// selectRead waits until one of set can be read, and leaves those in it.
func selectRead(n int, set *syscall.FdSet, timeout *syscall.Timeval) error {
	_, err := syscall.Select(n, set, nil, nil, timeout)
	return err
}
