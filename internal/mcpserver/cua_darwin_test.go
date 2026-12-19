//go:build darwin

package mcpserver

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

func TestDarwinCUAHelperCompilesAndSelfTests(t *testing.T) {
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

	// Execute Swift helper pure-function selftest on macOS CI.
	raw, err := b.Call(context.Background(), "selftest", map[string]any{})
	if err != nil {
		t.Fatalf("macOS CUA helper selftest failed: %v", err)
	}
	var selfRes struct {
		OK     bool     `json:"ok"`
		Checks []string `json:"checks"`
	}
	if err := json.Unmarshal(raw, &selfRes); err != nil {
		t.Fatalf("decode selftest result failed: %v (%s)", err, string(raw))
	}
	if !selfRes.OK || len(selfRes.Checks) < 10 {
		t.Fatalf("unexpected selftest output: %+v", selfRes)
	}

	// Verify helper status op works and generation increments on start.
	if b.Generation() == 0 {
		t.Fatal("expected helper generation > 0 after Call")
	}
	statusRaw, err := b.Call(context.Background(), "status", map[string]any{})
	if err != nil {
		t.Fatalf("macOS CUA helper status failed: %v", err)
	}
	if !strings.Contains(string(statusRaw), `"accessibility"`) {
		t.Fatalf("unexpected status response: %s", string(statusRaw))
	}

	// Verify fail-closed behavior when allowed_apps policy key is omitted on guarded ops.
	if _, err := b.Call(context.Background(), "act", map[string]any{
		"action": "wait",
	}); err == nil || (!strings.Contains(strings.ToLower(err.Error()), "allowed_apps") && !strings.Contains(strings.ToLower(err.Error()), "accessibility")) {
		t.Fatalf("expected missing allowed_apps or accessibility error, got %v", err)
	}
}
