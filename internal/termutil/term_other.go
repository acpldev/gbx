//go:build !darwin && !dragonfly && !freebsd && !netbsd && !openbsd && !aix && !linux && !solaris && !zos && !windows

package termutil

// IsTerminal reports whether the given file descriptor is a terminal.
func IsTerminal(uintptr) bool {
	return false
}
