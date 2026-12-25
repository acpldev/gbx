package mcpbridge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/acpldev/gbx/internal/fsutil"
)

var commonDeveloperBinDirs = []string{
	"/opt/homebrew/bin",
	"/opt/homebrew/sbin",
	"/usr/local/go/bin",
	"/usr/local/bin",
	"/usr/local/sbin",
}

// WorkspaceID computes the stable 12-hex workspace ID from a directory path
// (matching internal/mcpserver's managed worktree layout).
func WorkspaceID(dirPath string) (string, string, error) {
	abs, err := filepath.Abs(strings.TrimSpace(dirPath))
	if err != nil {
		return "", "", fmt.Errorf("resolve workspace %q: %w", dirPath, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", "", fmt.Errorf("workspace %q: %w", abs, err)
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("workspace %q is not a directory", abs)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", fmt.Errorf("resolve workspace symlinks %q: %w", abs, err)
	}
	sum := sha256.Sum256([]byte(real))
	return hex.EncodeToString(sum[:6]), abs, nil
}

// EnrichDeveloperPath appends common macOS/Unix developer toolchain directories
// onto current when missing and present on disk.
func EnrichDeveloperPath(current string) string {
	var extraSysDirs []string
	if runtime.GOOS == "darwin" {
		extraSysDirs = readEtcPathsDirs("/etc/paths", "/etc/paths.d")
	}
	return enrichDeveloperPathWithDirs(current, extraSysDirs)
}

func enrichDeveloperPathWithDirs(current string, extraSysDirs []string) string {
	parts := filepath.SplitList(current)
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		if p != "" {
			seen[filepath.Clean(p)] = true
		}
	}
	var candidates []string
	if runtime.GOOS != "windows" {
		candidates = append(candidates, commonDeveloperBinDirs...)
		candidates = append(candidates, extraSysDirs...)
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates,
				filepath.Join(home, ".local", "share", "mise", "shims"),
				filepath.Join(home, ".asdf", "shims"),
				filepath.Join(home, ".g", "go", "bin"),
				filepath.Join(home, "go", "bin"),
				filepath.Join(home, ".cargo", "bin"),
				filepath.Join(home, ".bun", "bin"),
				filepath.Join(home, ".volta", "bin"),
				filepath.Join(home, ".local", "bin"),
				filepath.Join(home, ".grok", "bin"),
			)
		}
	}
	for _, cand := range candidates {
		clean := filepath.Clean(cand)
		if seen[clean] {
			continue
		}
		if info, err := os.Stat(clean); err == nil && info.IsDir() {
			seen[clean] = true
			parts = append(parts, clean)
		}
	}
	return strings.Join(parts, string(filepath.ListSeparator))
}

func readEtcPathsDirs(pathsFile, pathsDir string) []string {
	var dirs []string
	appendLines := func(filePath string) {
		data, err := fsutil.ReadRegularFileLimited(filePath, 64<<10)
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(data), "\n") {
			if d := strings.TrimSpace(line); d != "" && filepath.IsAbs(d) {
				dirs = append(dirs, d)
			}
		}
	}
	if pathsFile != "" {
		appendLines(pathsFile)
	}
	if pathsDir != "" {
		entries, err := os.ReadDir(pathsDir)
		if err == nil {
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				appendLines(filepath.Join(pathsDir, e.Name()))
			}
		}
	}
	return dirs
}
