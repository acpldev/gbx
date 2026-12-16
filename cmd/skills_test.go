package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acpldev/gbx/internal/locale"
)

func TestSkillsCLIInstallListShowRemoveFlow(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("GROK_HOME", "")
	t.Setenv("CODEX_HOME", "")
	prevLang := locale.Current()
	locale.SetLanguage("en-US")
	t.Cleanup(func() { locale.SetLanguage(prevLang) })

	// 1. Install a targeted subset using short aliases into default targets (grok + agents).
	var buf bytes.Buffer
	if err := runSkillsInstall(&buf, []string{"android", "chrome"}, skillsFlagState{asJSON: true}); err != nil {
		t.Fatalf("runSkillsInstall failed: %v", err)
	}
	var instOut struct {
		Targets []struct {
			Name string `json:"name"`
			Dir  string `json:"dir"`
		} `json:"targets"`
		Results []struct {
			Skill   string `json:"skill"`
			Outcome string `json:"outcome"`
			Path    string `json:"path"`
		} `json:"results"`
	}
	if err := json.Unmarshal(buf.Bytes(), &instOut); err != nil {
		t.Fatalf("decode install JSON failed: %v\n%s", err, buf.String())
	}
	if len(instOut.Targets) != 2 || len(instOut.Results) != 4 {
		t.Fatalf("expected 2 targets x 2 skills = 4 results, got %+v", instOut)
	}
	for _, r := range instOut.Results {
		if r.Outcome != "installed" {
			t.Fatalf("expected installed outcome, got %+v", r)
		}
	}

	// Verify script file was installed into both grok and agents targets.
	for _, rel := range []string{
		filepath.Join(".grok", "skills", "gbx-android", "scripts", "detect_ui_boxes.py"),
		filepath.Join(".agents", "skills", "gbx-chrome", "SKILL.md"),
	} {
		if _, err := os.Stat(filepath.Join(tmpHome, rel)); err != nil {
			t.Fatalf("expected installed file %s: %v", rel, err)
		}
	}

	// 2. List shows installed vs missing states accurately.
	buf.Reset()
	if err := runSkillsList(&buf, skillsFlagState{asJSON: true}); err != nil {
		t.Fatalf("runSkillsList failed: %v", err)
	}
	var listOut struct {
		Bundled []struct {
			Name   string            `json:"name"`
			States map[string]string `json:"states"`
		} `json:"bundled"`
	}
	if err := json.Unmarshal(buf.Bytes(), &listOut); err != nil {
		t.Fatalf("decode list JSON failed: %v", err)
	}
	foundAndroid := false
	for _, item := range listOut.Bundled {
		if item.Name == "gbx-android" {
			foundAndroid = true
			if item.States["grok"] != "installed" || item.States["agents"] != "installed" {
				t.Fatalf("expected gbx-android installed in grok & agents, got %+v", item.States)
			}
		}
		if item.Name == "gbx-ios" && item.States["grok"] != "not_installed" {
			t.Fatalf("expected gbx-ios not_installed, got %+v", item.States)
		}
	}
	if !foundAndroid {
		t.Fatal("gbx-android missing from skills list")
	}

	// 3. Edit gbx-android locally and confirm re-install protects it unless --force.
	grokAndroidMD := filepath.Join(tmpHome, ".grok", "skills", "gbx-android", "SKILL.md")
	if err := os.WriteFile(grokAndroidMD, []byte("# custom user edits\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := runSkillsInstall(&buf, []string{"android"}, skillsFlagState{targets: []string{"grok"}}); err != nil {
		t.Fatalf("re-install modified skill failed: %v", err)
	}
	if !strings.Contains(buf.String(), "skipped") {
		t.Fatalf("expected modified skip notice, got:\n%s", buf.String())
	}

	// 4. Bare remove without names or --all errors cleanly.
	buf.Reset()
	if err := runSkillsRemove(&buf, nil, skillsFlagState{}); err == nil {
		t.Fatal("expected error on bare remove without args or --all")
	}

	// 5. Remove --all --force cleans up everything in default targets.
	buf.Reset()
	if err := runSkillsRemove(&buf, nil, skillsFlagState{all: true, force: true, asJSON: true}); err != nil {
		t.Fatalf("runSkillsRemove --all --force failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpHome, ".grok", "skills", "gbx-android")); !os.IsNotExist(err) {
		t.Fatal("expected gbx-android removed after --all --force")
	}

	// 6. Path subcommand outputs all four targets when --target all.
	buf.Reset()
	if err := runSkillsPath(&buf, skillsFlagState{targets: []string{"all"}}); err != nil {
		t.Fatalf("runSkillsPath failed: %v", err)
	}
	for _, want := range []string{"grok", "agents", "codex", "claude"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("expected %q in path output:\n%s", want, buf.String())
		}
	}
}
