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

	// Verify helper-side strict --background-only and sensitive app guardrails.
	if _, err := b.Call(context.Background(), "act", map[string]any{
		"action":          "activate",
		"app":             "explorer",
		"background_only": true,
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "background-only") {
		t.Fatalf("expected helper background-only error on activate, got %v", err)
	}
	if _, err := b.Call(context.Background(), "act", map[string]any{
		"action": "open_app",
		"app":    "consent.exe",
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "blocked") {
		t.Fatalf("expected helper sensitive-app block on consent.exe, got %v", err)
	}
}
