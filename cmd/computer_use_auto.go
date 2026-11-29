package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/grokbuildx/gbx/internal/fsutil"
)

const (
	grokComputerUseServerName = "gbx-computer-use"
	envNoComputerUse          = "GBX_NO_COMPUTER_USE"
)

// computerUseAutoBinary is overridden in unit tests so tests do not skip
// registration on *.test binaries.
var computerUseAutoBinary func() string

func computerUseDisabledByEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envNoComputerUse))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func resolveGrokConfigPath() (string, error) {
	if grokHome := strings.TrimSpace(os.Getenv("GROK_HOME")); grokHome != "" {
		return filepath.Join(grokHome, "config.toml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".grok", "config.toml"), nil
}

func resolveComputerUseBinary() string {
	if computerUseAutoBinary != nil {
		return strings.TrimSpace(computerUseAutoBinary())
	}
	exe := strings.TrimSpace(selfBinary())
	if exe == "" {
		return ""
	}
	base := strings.ToLower(filepath.Base(exe))
	if strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe") {
		return ""
	}
	// Prefer a stable PATH symlink (e.g. /opt/homebrew/bin/gbx from npm) when it
	// resolves to the same executable so config.toml survives package upgrades.
	if onPath, err := exec.LookPath("gbx"); err == nil && onPath != "" {
		if absPath, err := filepath.Abs(onPath); err == nil {
			fi1, err1 := os.Stat(absPath)
			fi2, err2 := os.Stat(exe)
			if err1 == nil && err2 == nil && os.SameFile(fi1, fi2) {
				return absPath
			}
		}
	}
	return exe
}

func isComputerUseHeader(line string) bool {
	trimmed := strings.TrimSpace(line)
	return trimmed == "[mcp_servers."+grokComputerUseServerName+"]" ||
		trimmed == `[mcp_servers."`+grokComputerUseServerName+`"]` ||
		trimmed == `[mcp_servers.'`+grokComputerUseServerName+`']`
}

func formatComputerUseTOMLBlock(bin string) string {
	return fmt.Sprintf(
		"[mcp_servers.%s]\ncommand = %s\nargs = [\n    \"mcp-server\",\n    \"--computer-use-only\",\n    \"--lock-workspaces\",\n]\nenabled = true\n",
		grokComputerUseServerName,
		strconv.Quote(bin),
	)
}

// ensureGrokComputerUseConfig registers gbx's built-in computer-use MCP server
// in ~/.grok/config.toml on first terminal launch so users get desktop and
// mobile Computer Use immediately after installing gbx with zero setup commands.
// Existing entries (including user-disabled `enabled = false` or custom flags)
// are preserved; only a broken/missing binary path is refreshed.
func ensureGrokComputerUseConfig() error {
	if computerUseDisabledByEnv() {
		return nil
	}
	bin := resolveComputerUseBinary()
	if bin == "" {
		return nil
	}
	cfgPath, err := resolveGrokConfigPath()
	if err != nil {
		return err
	}
	rawBytes, err := os.ReadFile(cfgPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	content := string(rawBytes)
	updated, changed := upsertGrokComputerUseTOML(content, bin)
	if !changed {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(cfgPath, []byte(updated), 0o600)
}

func upsertGrokComputerUseTOML(existing, bin string) (string, bool) {
	lines := strings.Split(existing, "\n")
	headerIdx := -1
	for i, line := range lines {
		if isComputerUseHeader(line) {
			headerIdx = i
			break
		}
	}
	if headerIdx < 0 {
		block := formatComputerUseTOMLBlock(bin)
		trimmed := strings.TrimRight(existing, " \t\r\n")
		if trimmed == "" {
			return block, true
		}
		return trimmed + "\n\n" + block, true
	}

	// Section already exists: preserve user settings (enabled = false, custom
	// --allow-app flags, etc.), healing only a stale absolute command path that
	// no longer exists on disk.
	endIdx := len(lines)
	for i := headerIdx + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "[") && !strings.HasPrefix(t, "[[") || strings.HasPrefix(t, "[[") {
			endIdx = i
			break
		}
	}
	for i := headerIdx + 1; i < endIdx; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(trimmed, "command") {
			continue
		}
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok || strings.TrimSpace(key) != "command" {
			continue
		}
		unquoted, err := strconv.Unquote(strings.TrimSpace(val))
		if err != nil || !filepath.IsAbs(unquoted) || unquoted == bin {
			return existing, false
		}
		if _, statErr := os.Stat(unquoted); !os.IsNotExist(statErr) {
			return existing, false
		}
		lines[i] = "command = " + strconv.Quote(bin)
		return strings.Join(lines, "\n"), true
	}
	return existing, false
}
