//go:build windows

package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestWindowsCUAHelperCompilesAndListsWindows(t *testing.T) {
	if _, _, err := findDotNetCSC(); err != nil {
		t.Skipf("dotnet csc.exe not available: %v", err)
	}
	b := &windowsCUABackend{cacheDir: t.TempDir()}
	defer b.Close()

	binPath, err := b.ensureBinary(context.Background())
	if err != nil {
		t.Fatalf("failed to compile embedded cua_helper_windows.cs: %v", err)
	}
	if binPath == "" {
		t.Fatal("expected non-empty compiled Windows helper binary path")
	}

	// Execute C# helper pure-function selftest on Windows CI.
	selfRaw, err := b.Call(context.Background(), "selftest", map[string]any{})
	if err != nil {
		t.Fatalf("Windows CUA helper selftest failed: %v", err)
	}
	var selfRes struct {
		OK     bool     `json:"ok"`
		Checks []string `json:"checks"`
	}
	if err := json.Unmarshal(selfRaw, &selfRes); err != nil {
		t.Fatalf("decode selftest result failed: %v (%s)", err, string(selfRaw))
	}
	if !selfRes.OK || len(selfRes.Checks) < 5 {
		t.Fatalf("unexpected Windows selftest output: %+v", selfRes)
	}
	if b.Generation() == 0 {
		t.Fatal("expected helper generation > 0 after Call")
	}

	// Verify status op works on Windows.
	statusRaw, err := b.Call(context.Background(), "status", map[string]any{})
	if err != nil || !strings.Contains(string(statusRaw), `"accessibility"`) {
		t.Fatalf("live Windows status failed: err=%v raw=%s", err, string(statusRaw))
	}

	// Smoke-test live NDJSON protocol on real Windows runner.
	raw, err := b.Call(context.Background(), "list_windows", map[string]any{
		"include_offscreen": true,
		"allowed_apps":      []string{},
		"background_only":   true,
	})
	if err != nil {
		t.Fatalf("live Windows list_windows failed: %v", err)
	}
	var listed struct {
		Accessibility   bool            `json:"accessibility"`
		ScreenRecording bool            `json:"screen_recording"`
		Windows         []cuaWindowInfo `json:"windows"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatalf("decode Windows list_windows response failed: %v (%s)", err, string(raw))
	}
	if !listed.Accessibility || !listed.ScreenRecording {
		t.Fatalf("expected Windows UIA accessibility & screen_recording true, got %+v", listed)
	}

	// Verify fail-closed behavior when allowed_apps policy key is omitted on guarded ops.
	if _, err := b.Call(context.Background(), "act", map[string]any{
		"action": "wait",
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "allowed_apps") {
		t.Fatalf("expected missing allowed_apps error on act, got %v", err)
	}

	// Verify helper-side strict --background-only and sensitive app guardrails.
	if _, err := b.Call(context.Background(), "act", map[string]any{
		"action":          "activate",
		"app":             "explorer",
		"allowed_apps":    []string{},
		"background_only": true,
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "background-only") {
		t.Fatalf("expected helper background-only error on activate, got %v", err)
	}
	if _, err := b.Call(context.Background(), "act", map[string]any{
		"action":       "open_app",
		"app":          "consent.exe",
		"allowed_apps": []string{},
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "blocked") {
		t.Fatalf("expected helper sensitive-app block on consent.exe, got %v", err)
	}
}
