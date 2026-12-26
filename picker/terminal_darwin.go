package main

import "syscall"

const (
	getTermios        = syscall.TIOCGETA
	setTermios        = syscall.TIOCSETA
	setTermiosDiscard = syscall.TIOCSETAF
)

// selectRead waits until one of set can be read, and leaves those in it.
// (kqueue, which Go uses for files, doesn't take terminals on macOS.)
func selectRead(n int, set *syscall.FdSet, timeout *syscall.Timeval) error {
	return syscall.Select(n, set, nil, nil, timeout)
}
