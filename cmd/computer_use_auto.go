package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/acpldev/gbx/internal/fsutil"
	"github.com/acpldev/gbx/internal/mcpserver"
	toml "github.com/pelletier/go-toml/v2"
)

const (
	grokComputerUseServerName = "gbx-computer-use"
	envNoComputerUse          = "GBX_NO_COMPUTER_USE"
	envCUABackgroundOnly      = "GBX_CUA_BACKGROUND_ONLY"
	envMCPServeURL            = "GBX_MCP_SERVE_URL"
	envMCPServeToken          = "GBX_MCP_SERVE_TOKEN"
	envMCPServeSocket         = "GBX_MCP_SERVE_SOCKET"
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

func computerUseBackgroundOnlyByEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envCUABackgroundOnly))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// newBuiltinComputerUseMCPServer constructs an in-process Computer-Use-only
// MCP server for mounting on ControlGateway (/gbx/mcp), avoiding ~/.grok/config.toml
// mutation and per-session stdio subprocess spawning for managed launches.
// Returns (nil, nil) when GBX_NO_COMPUTER_USE is enabled.
func newBuiltinComputerUseMCPServer() (*mcpserver.Server, error) {
	if computerUseDisabledByEnv() {
		return nil, nil
	}
	bgOnly := computerUseBackgroundOnlyByEnv()
	return mcpserver.New(mcpserver.Config{
		LockWorkspaces:       true,
		ComputerUseOnly:      true,
		ComputerUseOnlySet:   true,
		EnableComputerUse:    true,
		EnableComputerUseSet: true,
		BackgroundOnly:       bgOnly,
		BackgroundOnlySet:    true,
		ServeURL:             strings.TrimSpace(os.Getenv(envMCPServeURL)),
		ServeToken:           strings.TrimSpace(os.Getenv(envMCPServeToken)),
		ServeSocket:          strings.TrimSpace(os.Getenv(envMCPServeSocket)),
		Version:              Version,
		Quiet:                true,
	})
}

func resolveGrokConfigPath() (string, error) {
	if grokHome := strings.TrimSpace(os.Getenv("GBX_GROK_HOME")); grokHome != "" {
		return filepath.Join(grokHome, "config.toml"), nil
	}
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

func stripTOMLComment(line string) string {
	inDouble := false
	inSingle := false
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return strings.TrimSpace(line[:i])
		}
	}
	return strings.TrimSpace(line)
}

func isComputerUseHeader(line string) bool {
	trimmed := stripTOMLComment(line)
	return trimmed == "[mcp_servers."+grokComputerUseServerName+"]" ||
		trimmed == `[mcp_servers."`+grokComputerUseServerName+`"]` ||
		trimmed == `[mcp_servers.'`+grokComputerUseServerName+`']`
}

func isAbsBinaryPath(p string) bool {
	if filepath.IsAbs(p) {
		return true
	}
	return len(p) >= 3 &&
		((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) &&
		p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func formatComputerUseTOMLBlock(bin string) string {
	return fmt.Sprintf(
		"[mcp_servers.%s]\ncommand = %s\nargs = [\n    \"mcp-server\",\n    \"--computer-use-only\",\n    \"--lock-workspaces\",\n]\nenabled = true\n",
		grokComputerUseServerName,
		strconv.Quote(bin),
	)
}

func isValidComputerUseTOML(doc, expectedBin string) bool {
	var parsed map[string]any
	if err := toml.Unmarshal([]byte(doc), &parsed); err != nil {
		return false
	}
	servers, ok := parsed["mcp_servers"].(map[string]any)
	if !ok {
		return false
	}
	entry, ok := servers[grokComputerUseServerName].(map[string]any)
	if !ok {
		return false
	}
	if expectedBin != "" {
		cmdStr, _ := entry["command"].(string)
		return cmdStr == expectedBin
	}
	return true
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
	trimmed := strings.TrimRight(existing, " \t\r\n")
	if trimmed == "" {
		block := formatComputerUseTOMLBlock(bin)
		if !isValidComputerUseTOML(block, bin) {
			return existing, false
		}
		return block, true
	}

	var parsed map[string]any
	if err := toml.Unmarshal([]byte(existing), &parsed); err != nil {
		// Never touch a user config.toml that has syntax errors.
		return existing, false
	}

	var existingEntry any
	hasEntry := false
	if servers, ok := parsed["mcp_servers"].(map[string]any); ok {
		existingEntry, hasEntry = servers[grokComputerUseServerName]
	}

	if !hasEntry {
		candidate := trimmed + "\n\n" + formatComputerUseTOMLBlock(bin)
		if !isValidComputerUseTOML(candidate, bin) {
			return existing, false
		}
		return candidate, true
	}

	// Entry already exists (table, commented header, or inline table): preserve
	// user settings (enabled = false, custom --allow-app flags, etc.), healing
	// only a stale absolute command path that no longer exists on disk.
	entryMap, ok := existingEntry.(map[string]any)
	if !ok {
		return existing, false
	}
	cmdStr, ok := entryMap["command"].(string)
	if !ok || !isAbsBinaryPath(cmdStr) || cmdStr == bin {
		return existing, false
	}
	if _, statErr := os.Stat(cmdStr); !os.IsNotExist(statErr) {
		return existing, false
	}

	lines := strings.Split(existing, "\n")
	headerIdx := -1
	for i, line := range lines {
		if isComputerUseHeader(line) {
			headerIdx = i
			break
		}
	}
	if headerIdx < 0 {
		// Defined via inline table (e.g. mcp_servers = { "gbx-computer-use" = ... }); leave untouched.
		return existing, false
	}

	endIdx := len(lines)
	for i := headerIdx + 1; i < len(lines); i++ {
		t := stripTOMLComment(lines[i])
		if strings.HasPrefix(t, "[") {
			endIdx = i
			break
		}
	}
	for i := headerIdx + 1; i < endIdx; i++ {
		noComment := stripTOMLComment(lines[i])
		if !strings.HasPrefix(noComment, "command") {
			continue
		}
		key, _, ok := strings.Cut(noComment, "=")
		if !ok || strings.TrimSpace(key) != "command" {
			continue
		}
		lines[i] = "command = " + strconv.Quote(bin)
		candidate := strings.Join(lines, "\n")
		if !isValidComputerUseTOML(candidate, bin) {
			return existing, false
		}
		return candidate, true
	}
	return existing, false
}
