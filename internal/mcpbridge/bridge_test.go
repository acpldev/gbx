package mcpbridge

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestValidateLoopbackServeURL(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:8080",
		"http://localhost:19456/",
		"http://[::1]:9000",
	}
	for _, raw := range valid {
		got, err := ValidateLoopbackServeURL(raw)
		if err != nil {
			t.Fatalf("expected %q to be valid, got err: %v", raw, err)
		}
		if strings.HasSuffix(got, "/") {
			t.Fatalf("expected trailing slash trimmed for %q, got %q", raw, got)
		}
	}

	invalid := []string{
		"",
		"https://127.0.0.1:8080",
		"http://example.com:8080",
		"http://192.168.1.10:8080",
		"http://127.0.0.1",
		"http://user:pass@127.0.0.1:8080",
		"http://127.0.0.1:8080?token=abc",
		"http://127.0.0.1:8080#frag",
	}
	for _, raw := range invalid {
		if got, err := ValidateLoopbackServeURL(raw); err == nil {
			t.Fatalf("expected %q to be rejected, got %q", raw, got)
		}
	}
}

func TestWorkspaceIDStableAcrossSymlinks(t *testing.T) {
	dir := t.TempDir()
	id1, abs1, err := WorkspaceID(dir)
	if err != nil {
		t.Fatalf("WorkspaceID: %v", err)
	}
	if len(id1) != 12 || abs1 == "" {
		t.Fatalf("unexpected WorkspaceID(%q) = (%q, %q)", dir, id1, abs1)
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), "ws-link")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		id2, _, err := WorkspaceID(link)
		if err != nil {
			t.Fatalf("WorkspaceID(link): %v", err)
		}
		if id1 != id2 {
			t.Fatalf("expected identical workspace ID across symlink, got %q vs %q", id1, id2)
		}
	}
}

func TestEnrichDeveloperPathAppendsExtraDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix PATH enrichment")
	}
	extraDir := t.TempDir()
	pathsFile := filepath.Join(t.TempDir(), "paths")
	if err := os.WriteFile(pathsFile, []byte(extraDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirs := readEtcPathsDirs(pathsFile, "")
	got := enrichDeveloperPathWithDirs("/usr/bin", dirs)
	if !strings.Contains(got, extraDir) {
		t.Fatalf("expected enriched PATH to contain %q, got %q", extraDir, got)
	}
}
