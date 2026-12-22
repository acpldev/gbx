//go:build darwin || dragonfly || freebsd || netbsd || openbsd

package termutil

import "golang.org/x/sys/unix"

// IsTerminal reports whether the given file descriptor is a terminal.
func IsTerminal(fd uintptr) bool {
	if int(fd) < 0 {
		return false
	}
	_, err := unix.IoctlGetTermios(int(fd), unix.TIOCGETA)
	return err == nil
}
