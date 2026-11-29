//go:build darwin

package mcpserver

import (
	"context"
	"os/exec"
	"testing"
)

func TestDarwinCUAHelperCompiles(t *testing.T) {
	if _, err := exec.LookPath("swiftc"); err != nil {
		t.Skip("swiftc not installed")
	}
	b := &darwinCUABackend{cacheDir: t.TempDir()}
	defer b.Close()
	binPath, err := b.ensureBinary(context.Background())
	if err != nil {
		t.Fatalf("failed to compile embedded cua_helper_darwin.swift: %v", err)
	}
	if binPath == "" {
		t.Fatal("expected non-empty compiled binary path")
	}
}
