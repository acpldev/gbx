package skills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCatalogAndBundledSkillsValid(t *testing.T) {
	cat, err := Catalog()
	if err != nil {
		t.Fatalf("Catalog() failed: %v", err)
	}
	wantNames := []string{
		"gbx-android",
		"gbx-ios",
		"gbx-macos",
		"gbx-windows",
		"gbx-chrome",
		"gbx-local-coding",
	}
	if len(cat) != len(wantNames) {
		t.Fatalf("Catalog() len = %d, want %d (%+v)", len(cat), len(wantNames), cat)
	}
	for i, want := range wantNames {
		s := cat[i]
		if s.Name != want {
			t.Fatalf("cat[%d].Name = %q, want %q", i, s.Name, want)
		}
		if strings.TrimSpace(s.Description) == "" {
			t.Fatalf("skill %q has empty description", s.Name)
		}
		if len(s.Files) == 0 || s.Files[0] != "SKILL.md" {
			t.Fatalf("skill %q missing SKILL.md in Files=%v", s.Name, s.Files)
		}
		md, err := ReadSkillMarkdown(s.Name)
		if err != nil || !strings.Contains(md, "name: "+s.Name) {
			t.Fatalf("ReadSkillMarkdown(%q) invalid: err=%v", s.Name, err)
		}
	}

	// Verify gbx-android and gbx-ios include the bundled visual box detector script.
	for _, name := range []string{"gbx-android", "gbx-ios"} {
		s, ok, err := Lookup(name)
		if err != nil || !ok {
			t.Fatalf("Lookup(%q) failed: ok=%v err=%v", name, ok, err)
		}
		found := false
		for _, f := range s.Files {
			if f == "scripts/detect_ui_boxes.py" {
				found = true
			}
		}
		if !found {
			t.Fatalf("skill %q missing scripts/detect_ui_boxes.py in %v", name, s.Files)
		}
	}

	// Verify bundled gbx-local-coding stays in sync with docs/skills/gbx-local-coding/SKILL.md.
	docPath := filepath.Join("..", "..", "docs", "skills", "gbx-local-coding", "SKILL.md")
	if docBytes, err := os.ReadFile(docPath); err == nil {
		bundledMD, err := ReadSkillMarkdown("gbx-local-coding")
		if err != nil {
			t.Fatalf("ReadSkillMarkdown(gbx-local-coding): %v", err)
		}
		if string(docBytes) != bundledMD {
			t.Fatalf("bundled gbx-local-coding/SKILL.md drifted from docs/skills/gbx-local-coding/SKILL.md")
		}
	}
}

func TestResolveSelectionAndAliases(t *testing.T) {
	selected, err := ResolveSelection([]string{"android,mac", "gbx-chrome", "android"})
	if err != nil {
		t.Fatalf("ResolveSelection failed: %v", err)
	}
	if len(selected) != 3 || selected[0].Name != "gbx-android" || selected[1].Name != "gbx-macos" || selected[2].Name != "gbx-chrome" {
		t.Fatalf("unexpected selection: %+v", selected)
	}

	all, err := ResolveSelection(nil)
	if err != nil || len(all) != 6 {
		t.Fatalf("empty ResolveSelection should return all 6 skills, got %d err=%v", len(all), err)
	}

	if _, err := ResolveSelection([]string{"does-not-exist"}); err == nil {
		t.Fatal("expected error for unknown skill")
	}
}

func TestResolveTargets(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("GROK_HOME", "")
	t.Setenv("CODEX_HOME", "")

	defaults, err := ResolveTargets(nil, false, "", "")
	if err != nil {
		t.Fatalf("default ResolveTargets failed: %v", err)
	}
	if len(defaults) != 2 || defaults[0].Name != "grok" || defaults[1].Name != "agents" {
		t.Fatalf("unexpected default targets: %+v", defaults)
	}
	if defaults[0].Dir != filepath.Join(tmpHome, ".grok", "skills") || defaults[1].Dir != filepath.Join(tmpHome, ".agents", "skills") {
		t.Fatalf("unexpected default target dirs: %+v", defaults)
	}

	customGrokHome := filepath.Join(tmpHome, "custom-grok")
	t.Setenv("GROK_HOME", customGrokHome)
	allTargets, err := ResolveTargets([]string{"all"}, false, "", "")
	if err != nil || len(allTargets) != 4 {
		t.Fatalf("all targets failed: %+v err=%v", allTargets, err)
	}
	if allTargets[0].Dir != filepath.Join(customGrokHome, "skills") {
		t.Fatalf("GROK_HOME not respected: %+v", allTargets[0])
	}

	projDir := filepath.Join(tmpHome, "repo")
	projTargets, err := ResolveTargets([]string{"grok,codex"}, true, "", projDir)
	if err != nil || len(projTargets) != 2 {
		t.Fatalf("project targets failed: %+v err=%v", projTargets, err)
	}
	if projTargets[0].Dir != filepath.Join(projDir, ".grok", "skills") || projTargets[1].Dir != filepath.Join(projDir, ".codex", "skills") {
		t.Fatalf("unexpected project target dirs: %+v", projTargets)
	}

	if _, err := ResolveTargets([]string{"grok"}, false, filepath.Join(tmpHome, "custom"), ""); err == nil {
		t.Fatal("expected error combining --dir with --target")
	}
	if _, err := ResolveTargets([]string{"unknown"}, false, "", ""); err == nil {
		t.Fatal("expected error for unknown target")
	}
}

func TestInstallUpdateEditProtectionAndRemove(t *testing.T) {
	targetDir := filepath.Join(t.TempDir(), "skills")
	target := Target{Name: "custom", Scope: "custom", Dir: targetDir}
	androidSkill, ok, err := Lookup("android")
	if err != nil || !ok {
		t.Fatalf("Lookup(android) failed: ok=%v err=%v", ok, err)
	}

	// 1. Fresh install.
	if st, err := Inspect(androidSkill, target); err != nil || st != StateNotInstalled {
		t.Fatalf("initial Inspect = %q err=%v, want not_installed", st, err)
	}
	res, err := Install(androidSkill, target, false)
	if err != nil || res.Outcome != "installed" || res.FilesWritten != len(androidSkill.Files) {
		t.Fatalf("initial Install failed: %+v err=%v", res, err)
	}
	if st, err := Inspect(androidSkill, target); err != nil || st != StateInstalled {
		t.Fatalf("post-install Inspect = %q err=%v, want installed", st, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(targetDir, "gbx-android", "scripts", "detect_ui_boxes.py"))
		if err != nil || info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("expected executable script permissions, got info=%v err=%v", info, err)
		}
	}

	// 2. Re-install when up to date is a no-op.
	res2, err := Install(androidSkill, target, false)
	if err != nil || res2.Outcome != "up_to_date" {
		t.Fatalf("re-install should be up_to_date, got %+v err=%v", res2, err)
	}

	// 3. Simulate an outdated managed install (stale file + older bundle checksum matching disk).
	skillDir := filepath.Join(targetDir, "gbx-android")
	staleFile := filepath.Join(skillDir, "OLD_NOTE.md")
	userExtraFile := filepath.Join(skillDir, "MY_NOTES.md")
	if err := os.WriteFile(staleFile, []byte("old managed file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userExtraFile, []byte("user extra note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	staleSum, err := sha256File(staleFile)
	if err != nil {
		t.Fatal(err)
	}
	oldSums, _, err := bundledFileChecksums(androidSkill)
	if err != nil {
		t.Fatal(err)
	}
	oldSums["OLD_NOTE.md"] = staleSum
	oldManifestBytes, _ := json.Marshal(skillManifest{ManagedBy: managedByGBX, Name: androidSkill.Name, Files: oldSums})
	if err := os.WriteFile(filepath.Join(skillDir, manifestFilename), oldManifestBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if st, err := Inspect(androidSkill, target); err != nil || st != StateOutdated {
		t.Fatalf("outdated Inspect = %q err=%v, want outdated", st, err)
	}
	updRes, err := Install(androidSkill, target, false)
	if err != nil || updRes.Outcome != "updated" {
		t.Fatalf("expected updated, got %+v err=%v", updRes, err)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatal("stale managed file should have been removed on update")
	}
	if _, err := os.Stat(userExtraFile); err != nil {
		t.Fatalf("user-added extra file must be preserved on update: %v", err)
	}

	// 4. Local edit protection on both Install and Remove unless --force is passed.
	mdPath := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(mdPath, []byte("# user customized skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st, err := Inspect(androidSkill, target); err != nil || st != StateModified {
		t.Fatalf("modified Inspect = %q err=%v, want modified", st, err)
	}
	skipRes, err := Install(androidSkill, target, false)
	if err != nil || skipRes.Outcome != "skipped_modified" {
		t.Fatalf("expected skipped_modified without --force, got %+v err=%v", skipRes, err)
	}
	skipRm, err := Remove(androidSkill.Name, target, false)
	if err != nil || skipRm.Outcome != "skipped_modified" {
		t.Fatalf("expected remove skipped_modified without --force, got %+v err=%v", skipRm, err)
	}

	// Force overwrite restores bundled files and clears modified state.
	forceRes, err := Install(androidSkill, target, true)
	if err != nil || forceRes.Outcome != "updated" {
		t.Fatalf("force Install failed: %+v err=%v", forceRes, err)
	}
	rmRes, err := Remove(androidSkill.Name, target, false)
	if err != nil || rmRes.Outcome != "removed" {
		t.Fatalf("clean Remove failed: %+v err=%v", rmRes, err)
	}

	// 5. Unmanaged custom skill is discovered and protected from accidental Remove.
	customDir := filepath.Join(targetDir, "my-custom-skill")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "SKILL.md"), []byte("---\nname: my-custom-skill\ndescription: Custom workflow\n---\nHello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	customs, err := DiscoverCustomSkills(target)
	if err != nil || len(customs) != 1 || customs[0].Name != "my-custom-skill" || customs[0].Description != "Custom workflow" {
		t.Fatalf("DiscoverCustomSkills unexpected: %+v err=%v", customs, err)
	}
	unmanagedRm, err := Remove("my-custom-skill", target, false)
	if err != nil || unmanagedRm.Outcome != "skipped_unmanaged" {
		t.Fatalf("expected skipped_unmanaged on custom skill, got %+v err=%v", unmanagedRm, err)
	}

	// 6. Symlink rejection on Install / Remove (Unix).
	if runtime.GOOS != "windows" {
		outside := t.TempDir()
		symSkill := filepath.Join(targetDir, "gbx-ios")
		if err := os.Symlink(outside, symSkill); err != nil {
			t.Fatalf("create symlink: %v", err)
		}
		iosSkill, _, _ := Lookup("ios")
		if _, err := Install(iosSkill, target, true); err == nil {
			t.Fatal("expected symlink rejection on force Install")
		}
		if _, err := Remove("gbx-ios", target, true); err == nil {
			t.Fatal("expected symlink rejection on force Remove")
		}
	}
}
