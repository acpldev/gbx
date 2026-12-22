//go:build !windows

package termutil

import (
	"testing"

	"github.com/creack/pty"
)

func TestIsTerminalDetectsUnixPTY(t *testing.T) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("pty.Open unavailable in current environment: %v", err)
	}
	defer ptmx.Close()
	defer tty.Close()

	if !IsTerminal(tty.Fd()) {
		t.Fatal("expected slave PTY descriptor to be detected as terminal")
	}
	if !IsTerminal(ptmx.Fd()) {
		t.Fatal("expected master PTY descriptor to be detected as terminal")
	}
}
