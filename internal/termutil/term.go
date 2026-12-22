// Package termutil detects interactive terminal file descriptors across Unix
// and Windows (including MSYS2, Cygwin, and Git Bash pseudo-terminals).
package termutil

import "strings"

// isCygwinOrMSYS2PTYName reports whether a Windows named-pipe kernel path
// matches a Cygwin, MSYS2, or Git for Windows (Mintty) pseudo-terminal pipe:
//
//	\(cygwin|msys)-<16-hex>-pty<N>-(from-master|to-master|from-master-nat|to-master-nat)
func isCygwinOrMSYS2PTYName(name string) bool {
	const devPrefix = `\device\namedpipe`
	if len(name) > len(devPrefix) && strings.EqualFold(name[:len(devPrefix)], devPrefix) {
		name = name[len(devPrefix):]
	}
	switch {
	case strings.HasPrefix(name, `\cygwin-`):
		name = name[len(`\cygwin-`):]
	case strings.HasPrefix(name, `\msys-`):
		name = name[len(`\msys-`):]
	default:
		return false
	}
	if len(name) < 16+len("-pty0-to-master") {
		return false
	}
	for i := 0; i < 16; i++ {
		c := name[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	name = name[16:]
	if !strings.HasPrefix(name, "-pty") {
		return false
	}
	name = name[len("-pty"):]
	digits := 0
	for digits < len(name) && name[digits] >= '0' && name[digits] <= '9' {
		digits++
	}
	if digits == 0 {
		return false
	}
	switch name[digits:] {
	case "-from-master", "-to-master", "-from-master-nat", "-to-master-nat":
		return true
	default:
		return false
	}
}
