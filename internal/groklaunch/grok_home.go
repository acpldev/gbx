package groklaunch

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/acpldev/gbx/internal/paths"
)

// sharedUserGrokEntries lists user-level configuration and extension entries
// mirrored from ~/.grok into ~/.gbx/grok so GBX CLI, ACP, and Serve inherit
// MCP servers, global instructions, skills, hooks, plugins, and trusted
// folders while keeping Grok sessions under ~/.gbx/sessions and runtime files
// (active_sessions.json, leader.sock, logs, worktrees.db) isolated from
// standalone `grok` and IDE built-in Grok ACP agents.
var sharedUserGrokEntries = []string{
	"config.toml",
	"AGENTS.md",
	"trusted_folders.toml",
	"sandbox.toml",
	"skills",
	"agents",
	"commands",
	"hooks",
	"installed-plugins",
}

// ResolveGBXGrokHome prepares ~/.gbx/grok with its `sessions` entry linked to
// ~/.gbx/sessions and shared user config/skills linked from ~/.grok. When the
// caller already set GBX_GROK_HOME in the environment, it returns "" so the
// explicit override is respected untouched.
func ResolveGBXGrokHome(shareAuth bool) (string, error) {
	if strings.TrimSpace(os.Getenv("GBX_GROK_HOME")) != "" {
		return "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	grokHomeDir, err := paths.GrokHomeDir()
	if err != nil {
		return "", err
	}
	sessionsDir, err := paths.SessionsDir()
	if err != nil {
		return "", err
	}
	userGrokDir := filepath.Join(home, ".grok")
	if err := PrepareGBXGrokHome(grokHomeDir, sessionsDir, userGrokDir, shareAuth); err != nil {
		return "", err
	}
	return grokHomeDir, nil
}

// PrepareGBXGrokHome initializes grokHomeDir so that:
//   - grokHomeDir/sessions points to sessionsDir (~/.gbx/sessions)
//   - user config/skills/instructions from userGrokDir (~/.grok) are symlinked
//   - auth.json is symlinked only when shareAuth is true (native default login)
//   - Grok runtime state (active_sessions.json, leader.sock, logs, etc.) stays isolated
func PrepareGBXGrokHome(grokHomeDir, sessionsDir, userGrokDir string, shareAuth bool) error {
	if err := os.MkdirAll(grokHomeDir, 0o700); err != nil {
		return fmt.Errorf("create gbx grok home: %w", err)
	}
	if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
		return fmt.Errorf("create gbx sessions dir: %w", err)
	}
	if err := ensureSessionsLink(grokHomeDir, sessionsDir); err != nil {
		return err
	}

	cleanUserDir := filepath.Clean(userGrokDir)
	for _, name := range sharedUserGrokEntries {
		syncGrokEntryLink(grokHomeDir, cleanUserDir, name, true)
	}
	syncGrokEntryLink(grokHomeDir, cleanUserDir, "auth.json", shareAuth)
	return nil
}

// WithGrokHome returns env with GBX_GROK_HOME set to grokHome (and strips any
// legacy GROK_HOME so official grok never interferes). No-op if empty.
func WithGrokHome(env []string, grokHome string) []string {
	grokHome = strings.TrimSpace(grokHome)
	if grokHome == "" {
		return env
	}
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if k, _, ok := strings.Cut(entry, "="); ok &&
			(strings.EqualFold(k, "GBX_GROK_HOME") || strings.EqualFold(k, "GROK_HOME")) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "GBX_GROK_HOME="+grokHome)
}

func ensureSessionsLink(grokHomeDir, sessionsDir string) error {
	dst := filepath.Join(grokHomeDir, "sessions")
	cleanTarget := filepath.Clean(sessionsDir)

	if info, err := os.Lstat(dst); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if target, rerr := os.Readlink(dst); rerr == nil && filepath.Clean(target) == cleanTarget {
				return nil
			}
			_ = os.Remove(dst)
		} else {
			// Preserve an existing real directory/file created directly in grokHomeDir.
			return nil
		}
	}

	if err := os.Symlink(cleanTarget, dst); err != nil {
		if runtime.GOOS == "windows" {
			// NTFS directory junctions work without Administrator or Developer Mode on Windows.
			if jerr := exec.Command("cmd", "/c", "mklink", "/J", dst, cleanTarget).Run(); jerr == nil {
				return nil
			}
		}
		return fmt.Errorf("link gbx grok sessions %s -> %s: %w", dst, cleanTarget, err)
	}
	return nil
}

func syncGrokEntryLink(dstDir, srcDir, name string, wantLink bool) {
	src := filepath.Join(srcDir, name)
	dst := filepath.Join(dstDir, name)

	dstInfo, dstErr := os.Lstat(dst)
	dstIsSymlink := dstErr == nil && dstInfo.Mode()&os.ModeSymlink != 0

	if !wantLink {
		if dstIsSymlink && symlinkPointsInto(dst, srcDir) {
			_ = os.Remove(dst)
		}
		return
	}

	srcInfo, srcErr := os.Stat(src)
	if srcErr != nil {
		if dstIsSymlink && symlinkPointsInto(dst, srcDir) {
			_ = os.Remove(dst)
		}
		return
	}

	if dstErr == nil {
		if !dstIsSymlink {
			// Preserve any regular file or directory created directly inside dstDir.
			return
		}
		if target, err := os.Readlink(dst); err == nil && filepath.Clean(target) == filepath.Clean(src) {
			return
		}
		_ = os.Remove(dst)
	}

	if err := os.Symlink(src, dst); err != nil && srcInfo.Mode().IsRegular() {
		// Windows without symlink privileges: copy regular config file once.
		if data, rerr := os.ReadFile(src); rerr == nil {
			_ = os.WriteFile(dst, data, 0o600)
		}
	}
}

func symlinkPointsInto(linkPath, dir string) bool {
	target, err := os.Readlink(linkPath)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(linkPath), target)
	}
	cleanTarget := filepath.Clean(target)
	cleanDir := filepath.Clean(dir)
	if cleanTarget == cleanDir {
		return true
	}
	rel, err := filepath.Rel(cleanDir, cleanTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
