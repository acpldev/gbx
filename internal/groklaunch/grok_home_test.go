package groklaunch

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPrepareGBXGrokHomeLinksSessionsAndSharedConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_GROK_HOME", "")
	t.Setenv("GROK_HOME", "")

	userGrok := filepath.Join(home, ".grok")
	if err := os.MkdirAll(filepath.Join(userGrok, "skills", "my-skill"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(userGrok, "sessions", "sess-external"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"config.toml":          "[mcp_servers.demo]\ncommand = \"echo\"\n",
		"AGENTS.md":            "# user instructions\n",
		"trusted_folders.toml": "trusted = [\"/tmp\"]\n",
		"auth.json":            "{\"token\":\"native\"}\n",
		"active_sessions.json": "[\"sess-external\"]\n",
	} {
		if err := os.WriteFile(filepath.Join(userGrok, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Managed provider (shareAuth=false): GROK_HOME is ~/.gbx/grok, sessions links to ~/.gbx/sessions.
	grokHome, err := ResolveGBXGrokHome(false)
	if err != nil {
		t.Fatalf("ResolveGBXGrokHome: %v", err)
	}
	wantHome := filepath.Join(home, ".gbx", "grok")
	wantSessions := filepath.Join(home, ".gbx", "sessions")
	if grokHome != wantHome {
		t.Fatalf("grokHome = %q, want %q", grokHome, wantHome)
	}
	target, err := os.Readlink(filepath.Join(grokHome, "sessions"))
	if err != nil || filepath.Clean(target) != filepath.Clean(wantSessions) {
		t.Fatalf("grokHome/sessions symlink = (%q, %v), want %q", target, err, wantSessions)
	}
	// External ~/.grok/sessions must NOT appear in ~/.gbx/sessions.
	if _, err := os.Stat(filepath.Join(wantSessions, "sess-external")); !os.IsNotExist(err) {
		t.Fatalf("external ~/.grok/sessions leaked into ~/.gbx/sessions: err=%v", err)
	}
	for _, shared := range []string{"config.toml", "AGENTS.md", "trusted_folders.toml", "skills"} {
		if _, err := os.Stat(filepath.Join(grokHome, shared)); err != nil {
			t.Fatalf("expected shared entry %q in %s: %v", shared, grokHome, err)
		}
	}
	for _, isolated := range []string{"active_sessions.json", "auth.json"} {
		if _, err := os.Lstat(filepath.Join(grokHome, isolated)); !os.IsNotExist(err) {
			t.Fatalf("expected %q isolated (not linked into %s), err=%v", isolated, grokHome, err)
		}
	}

	// 2. Native default login (shareAuth=true) links auth.json; switching back to managed removes symlink.
	if _, err := ResolveGBXGrokHome(true); err != nil {
		t.Fatalf("ResolveGBXGrokHome(true): %v", err)
	}
	if _, err := os.Stat(filepath.Join(grokHome, "auth.json")); err != nil {
		t.Fatalf("expected auth.json linked in native mode: %v", err)
	}
	if _, err := ResolveGBXGrokHome(false); err != nil {
		t.Fatalf("ResolveGBXGrokHome(false): %v", err)
	}
	if _, err := os.Lstat(filepath.Join(grokHome, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("expected auth.json symlink removed when switching to managed provider, err=%v", err)
	}

	// 3. Dangling symlink cleanup & preservation of regular files in ~/.gbx/grok.
	if err := os.Remove(filepath.Join(userGrok, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	customSandbox := filepath.Join(grokHome, "sandbox.toml")
	if err := os.WriteFile(customSandbox, []byte("custom = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userGrok, "sandbox.toml"), []byte("global = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareGBXGrokHome(grokHome, wantSessions, userGrok, false); err != nil {
		t.Fatalf("PrepareGBXGrokHome re-sync: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(grokHome, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("expected dangling AGENTS.md symlink removed, err=%v", err)
	}
	gotSandbox, err := os.ReadFile(customSandbox)
	if err != nil || string(gotSandbox) != "custom = true\n" {
		t.Fatalf("regular user file overwritten: %q, %v", string(gotSandbox), err)
	}

	// 4. Explicit GBX_GROK_HOME environment variable is respected without override.
	t.Setenv("GBX_GROK_HOME", filepath.Join(home, "custom-grok"))
	if got, err := ResolveGBXGrokHome(false); err != nil || got != "" {
		t.Fatalf("expected empty grokHome when GBX_GROK_HOME is set, got (%q, %v)", got, err)
	}
}

func TestWithGrokHomeReplacesExistingEntry(t *testing.T) {
	in := []string{"PATH=/usr/bin", "GROK_HOME=/old/home", "GBX_GROK_HOME=/older/home", "TERM=xterm"}
	out := WithGrokHome(in, "/new/home")
	if !slices.Contains(out, "GBX_GROK_HOME=/new/home") ||
		slices.Contains(out, "GBX_GROK_HOME=/older/home") ||
		slices.Contains(out, "GROK_HOME=/old/home") {
		t.Fatalf("unexpected WithGrokHome result: %v", out)
	}
	if same := WithGrokHome(in, ""); !slices.Equal(same, in) {
		t.Fatalf("WithGrokHome empty should be no-op, got %v", same)
	}
}
