package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPServerSubprocessHelper(t *testing.T) {
	if os.Getenv("GBX_TEST_MCP_HELPER") != "1" {
		return
	}
	os.Args = append([]string{"gbx", "mcp-server"}, strings.Split(os.Getenv("GBX_TEST_MCP_ARGS"), "\n")...)
	Execute()
	os.Exit(0)
}

func TestMCPServerRunsWithoutProviderConfigAndKeepsStdoutPure(t *testing.T) {
	emptyHome := t.TempDir()
	t.Setenv("HOME", emptyHome)
	t.Setenv("USERPROFILE", emptyHome)

	repo := t.TempDir()
	reqLines := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"workspace_list","arguments":{}}}`,
	}, "\n") + "\n"

	// 1. Direct Cobra command test.
	var stdout, stderr syncBuffer
	c := newMCPServerCommand()
	c.SetIn(strings.NewReader(reqLines))
	c.SetOut(&stdout)
	c.SetErr(&stderr)
	c.SetArgs([]string{"--workspace", repo, "--lock-workspaces"})
	if err := c.Execute(); err != nil {
		t.Fatalf("newMCPServerCommand Execute() failed: %v (stderr: %s)", err, stderr.String())
	}
	assertPureJSONRPCLines(t, stdout.String(), repo)

	// 2. Full subprocess Execute() test verifying root.go startup isolation and pure stdout.
	sub := exec.Command(os.Args[0], "-test.run=^TestMCPServerSubprocessHelper$")
	sub.Env = append(os.Environ(),
		"GBX_TEST_MCP_HELPER=1",
		"GBX_TEST_MCP_ARGS="+strings.Join([]string{"--workspace", repo, "--lock-workspaces"}, "\n"),
		"HOME="+emptyHome,
		"USERPROFILE="+emptyHome,
	)
	sub.Stdin = strings.NewReader(reqLines)
	var subOut, subErr bytes.Buffer
	sub.Stdout = &subOut
	sub.Stderr = &subErr
	if err := sub.Run(); err != nil {
		t.Fatalf("subprocess Execute() failed: %v (stderr: %s)", err, subErr.String())
	}
	assertPureJSONRPCLines(t, subOut.String(), repo)

	// ~/.gbx must remain untouched when starting mcp-server without worktrees or --save.
	if _, err := os.Stat(filepath.Join(emptyHome, ".gbx")); !os.IsNotExist(err) {
		t.Fatalf("expected ~/.gbx not to be created by mcp-server startup, stat err = %v", err)
	}

	// 3. Verify --save writes ~/.gbx/mcp.json and subsequent zero-arg mcp-server loads it automatically.
	saveCmd := newMCPServerCommand()
	var saveOut syncBuffer
	saveCmd.SetOut(&saveOut)
	saveCmd.SetErr(&saveOut)
	saveCmd.SetArgs([]string{"--workspace", repo, "--save"})
	if err := saveCmd.Execute(); err != nil {
		t.Fatalf("--save failed: %v (%s)", err, saveOut.String())
	}

	zeroArgCmd := newMCPServerCommand()
	var zeroOut, zeroErr syncBuffer
	zeroArgCmd.SetIn(strings.NewReader(reqLines))
	zeroArgCmd.SetOut(&zeroOut)
	zeroArgCmd.SetErr(&zeroErr)
	zeroArgCmd.SetArgs(nil)
	if err := zeroArgCmd.Execute(); err != nil {
		t.Fatalf("zero-arg mcp-server failed: %v (%s)", err, zeroErr.String())
	}
	assertPureJSONRPCLines(t, zeroOut.String(), repo)

	// 4. Verify --no-file-tools --save persists and can be toggled back off with --no-file-tools=false --save.
	toggleOn := newMCPServerCommand()
	var toggleOut syncBuffer
	toggleOn.SetOut(&toggleOut)
	toggleOn.SetErr(&toggleOut)
	toggleOn.SetArgs([]string{"--no-file-tools", "--save"})
	if err := toggleOn.Execute(); err != nil {
		t.Fatalf("--no-file-tools --save failed: %v (%s)", err, toggleOut.String())
	}
	if !strings.Contains(toggleOut.String(), "no_file_tools: true") {
		t.Fatalf("expected no_file_tools: true in save output, got: %s", toggleOut.String())
	}

	toggleOff := newMCPServerCommand()
	var toggleOffOut syncBuffer
	toggleOff.SetOut(&toggleOffOut)
	toggleOff.SetErr(&toggleOffOut)
	toggleOff.SetArgs([]string{"--no-file-tools=false", "--save"})
	if err := toggleOff.Execute(); err != nil {
		t.Fatalf("--no-file-tools=false --save failed: %v (%s)", err, toggleOffOut.String())
	}
	if !strings.Contains(toggleOffOut.String(), "no_file_tools: false") {
		t.Fatalf("expected no_file_tools: false in save output, got: %s", toggleOffOut.String())
	}

	// 5. Verify --enable-computer-use and --allow-app persist via --save.
	cuaSave := newMCPServerCommand()
	var cuaOut syncBuffer
	cuaSave.SetOut(&cuaOut)
	cuaSave.SetErr(&cuaOut)
	cuaSave.SetArgs([]string{"--enable-computer-use", "--allow-app", "Calculator", "--save"})
	if err := cuaSave.Execute(); err != nil {
		t.Fatalf("--enable-computer-use --save failed: %v (%s)", err, cuaOut.String())
	}
	if !strings.Contains(cuaOut.String(), "computer_use: true") || !strings.Contains(cuaOut.String(), "allowed_apps: 1") {
		t.Fatalf("expected computer_use: true and allowed_apps: 1, got: %s", cuaOut.String())
	}

	// 6. Verify --computer-use-only and --background-only persist via --save, and --enable-computer-use=false clears CUA flags.
	cuaOnlySave := newMCPServerCommand()
	var cuaOnlySaveOut syncBuffer
	cuaOnlySave.SetOut(&cuaOnlySaveOut)
	cuaOnlySave.SetErr(&cuaOnlySaveOut)
	cuaOnlySave.SetArgs([]string{"--computer-use-only", "--background-only", "--save"})
	if err := cuaOnlySave.Execute(); err != nil {
		t.Fatalf("--computer-use-only --background-only --save failed: %v (%s)", err, cuaOnlySaveOut.String())
	}
	if !strings.Contains(cuaOnlySaveOut.String(), "computer_use_only: true") || !strings.Contains(cuaOnlySaveOut.String(), "background_only: true") {
		t.Fatalf("expected computer_use_only: true and background_only: true in save output, got: %s", cuaOnlySaveOut.String())
	}

	cuaDisableSave := newMCPServerCommand()
	var cuaDisableOut syncBuffer
	cuaDisableSave.SetOut(&cuaDisableOut)
	cuaDisableSave.SetErr(&cuaDisableOut)
	cuaDisableSave.SetArgs([]string{"--enable-computer-use=false", "--background-only=false", "--save"})
	if err := cuaDisableSave.Execute(); err != nil {
		t.Fatalf("--enable-computer-use=false --save failed: %v (%s)", err, cuaDisableOut.String())
	}
	if !strings.Contains(cuaDisableOut.String(), "computer_use: false, computer_use_only: false, background_only: false") {
		t.Fatalf("expected computer_use, computer_use_only, and background_only false, got: %s", cuaDisableOut.String())
	}

	// 7. Verify --batch-only --save followed by runtime --batch-only=false overrides mcp.json.
	batchSave := newMCPServerCommand()
	var batchSaveOut syncBuffer
	batchSave.SetOut(&batchSaveOut)
	batchSave.SetErr(&batchSaveOut)
	batchSave.SetArgs([]string{"--batch-only", "--save"})
	if err := batchSave.Execute(); err != nil {
		t.Fatalf("--batch-only --save failed: %v (%s)", err, batchSaveOut.String())
	}

	overrideCmd := newMCPServerCommand()
	var overrideOut, overrideErr syncBuffer
	overrideCmd.SetIn(strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	}, "\n") + "\n"))
	overrideCmd.SetOut(&overrideOut)
	overrideCmd.SetErr(&overrideErr)
	overrideCmd.SetArgs([]string{"--batch-only=false"})
	if err := overrideCmd.Execute(); err != nil {
		t.Fatalf("mcp-server --batch-only=false failed: %v (%s)", err, overrideErr.String())
	}
	if !strings.Contains(overrideOut.String(), `"name":"write_file"`) {
		t.Fatalf("expected --batch-only=false to advertise write_file despite saved batch_only=true, got:\n%s", overrideOut.String())
	}

	// 8. Corrupt mcp.json must fail --save rather than silently overwriting user file.
	corruptPath := filepath.Join(t.TempDir(), "corrupt-mcp.json")
	if err := os.WriteFile(corruptPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	corruptSave := newMCPServerCommand()
	var corruptOut syncBuffer
	corruptSave.SetOut(&corruptOut)
	corruptSave.SetErr(&corruptOut)
	corruptSave.SetArgs([]string{"--config", corruptPath, "--batch-only", "--save"})
	if err := corruptSave.Execute(); err == nil {
		t.Fatalf("expected error saving over corrupt mcp.json")
	}
}

func TestMCPServerComputerUseOnlyStartsWithoutWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(envNoComputerUse, "")

	payload := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"grok-build","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	}, "\n") + "\n"

	cmd := newMCPServerCommand()
	cmd.SetIn(strings.NewReader(payload))
	var out, errBuf syncBuffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"--computer-use-only", "--lock-workspaces"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mcp-server --computer-use-only failed: %v\nstderr=%s", err, errBuf.String())
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 JSON-RPC responses, got %d:\n%s", len(lines), out.String())
	}
	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatalf("parse tools/list response: %v (%s)", err, lines[1])
	}
	if len(listResp.Result.Tools) != 14 {
		t.Fatalf("expected exactly 14 CUA tools (desktop + browser + CDP + mobile + batch), got %+v", listResp.Result.Tools)
	}
	for _, tool := range listResp.Result.Tools {
		switch tool.Name {
		case "ui_list_windows", "ui_inspect", "ui_screenshot", "ui_act",
			"browser_read_page", "browser_eval", "browser_tab", "browser_cdp",
			"mobile_list_devices", "mobile_inspect", "mobile_screenshot", "mobile_act",
			"run_batch", "read_batch":
		default:
			t.Fatalf("unexpected non-CUA tool %q in --computer-use-only tools/list", tool.Name)
		}
	}

	// When GBX_NO_COMPUTER_USE=1 is set (e.g. inherited by a ~/.grok/config.toml
	// child from gbx serve --no-computer-use), --computer-use-only starts cleanly
	// and advertises 0 tools.
	t.Setenv(envNoComputerUse, "1")
	disabledCmd := newMCPServerCommand()
	disabledCmd.SetIn(strings.NewReader(payload))
	var disabledOut, disabledErr syncBuffer
	disabledCmd.SetOut(&disabledOut)
	disabledCmd.SetErr(&disabledErr)
	disabledCmd.SetArgs([]string{"--computer-use-only", "--lock-workspaces"})
	if err := disabledCmd.Execute(); err != nil {
		t.Fatalf("mcp-server --computer-use-only with GBX_NO_COMPUTER_USE=1 failed: %v", err)
	}
	disabledLines := strings.Split(strings.TrimSpace(disabledOut.String()), "\n")
	var disabledList struct {
		Result struct {
			Tools []any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(disabledLines[1]), &disabledList); err != nil {
		t.Fatalf("parse disabled tools/list: %v", err)
	}
	if len(disabledList.Result.Tools) != 0 {
		t.Fatalf("expected 0 tools when GBX_NO_COMPUTER_USE=1, got %+v", disabledList.Result.Tools)
	}
}

func TestMCPServerDoesNotBreakGrokMCPForwarding(t *testing.T) {
	_, _, dispatchMCPServer, err := resolveRootGrokArgs([]string{"mcp-server", "--help"})
	if err != nil || dispatchMCPServer {
		t.Fatalf("expected mcp-server to stay in gbx rootCmd, got dispatch=%v err=%v", dispatchMCPServer, err)
	}

	_, rest, dispatchGrokMCP, err := resolveRootGrokArgs([]string{"mcp", "list"})
	if err != nil || !dispatchGrokMCP || len(rest) != 2 || rest[0] != "mcp" {
		t.Fatalf("expected 'gbx mcp list' to forward to Grok Build, got dispatch=%v rest=%v err=%v", dispatchGrokMCP, rest, err)
	}
}

func TestMCPServerQuietAndLogFileFlags(t *testing.T) {
	emptyHome := t.TempDir()
	t.Setenv("HOME", emptyHome)
	t.Setenv("USERPROFILE", emptyHome)

	repo := t.TempDir()
	reqLines := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"workspace_list","arguments":{}}}`,
	}, "\n") + "\n"

	// 1. --quiet suppresses stderr diagnostic logging completely.
	var quietOut, quietErr syncBuffer
	quietCmd := newMCPServerCommand()
	quietCmd.SetIn(strings.NewReader(reqLines))
	quietCmd.SetOut(&quietOut)
	quietCmd.SetErr(&quietErr)
	quietCmd.SetArgs([]string{"--workspace", repo, "--lock-workspaces", "--quiet"})
	if err := quietCmd.Execute(); err != nil {
		t.Fatalf("mcp-server --quiet failed: %v", err)
	}
	assertPureJSONRPCLines(t, quietOut.String(), repo)
	if quietErr.String() != "" {
		t.Fatalf("expected empty stderr with --quiet, got:\n%s", quietErr.String())
	}

	// 2. --log-file writes async logs to the requested path and leaves stderr empty.
	logPath := filepath.Join(t.TempDir(), "mcp-logs", "server.log")
	var fileOut, fileErr syncBuffer
	fileCmd := newMCPServerCommand()
	fileCmd.SetIn(strings.NewReader(reqLines))
	fileCmd.SetOut(&fileOut)
	fileCmd.SetErr(&fileErr)
	fileCmd.SetArgs([]string{"--workspace", repo, "--lock-workspaces", "--log-file", logPath})
	if err := fileCmd.Execute(); err != nil {
		t.Fatalf("mcp-server --log-file failed: %v", err)
	}
	assertPureJSONRPCLines(t, fileOut.String(), repo)
	if fileErr.String() != "" {
		t.Fatalf("expected empty stderr with --log-file, got:\n%s", fileErr.String())
	}
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("expected --log-file %q to be written: %v", logPath, err)
	}
	logText := string(logBytes)
	if !strings.Contains(logText, "[gbx-mcp] ready") || !strings.Contains(logText, "tools/call workspace_list ok") {
		t.Fatalf("expected MCP lifecycle entries in --log-file, got:\n%s", logText)
	}

	// 3. --quiet takes precedence over --log-file and does not create the log file.
	suppressedLogPath := filepath.Join(t.TempDir(), "should-not-exist.log")
	var bothOut, bothErr syncBuffer
	bothCmd := newMCPServerCommand()
	bothCmd.SetIn(strings.NewReader(reqLines))
	bothCmd.SetOut(&bothOut)
	bothCmd.SetErr(&bothErr)
	bothCmd.SetArgs([]string{"--workspace", repo, "--lock-workspaces", "--quiet", "--log-file", suppressedLogPath})
	if err := bothCmd.Execute(); err != nil {
		t.Fatalf("mcp-server --quiet --log-file failed: %v", err)
	}
	assertPureJSONRPCLines(t, bothOut.String(), repo)
	if bothErr.String() != "" {
		t.Fatalf("expected empty stderr with --quiet --log-file, got:\n%s", bothErr.String())
	}
	if _, err := os.Stat(suppressedLogPath); !os.IsNotExist(err) {
		t.Fatalf("expected --quiet to prevent creating %q, stat err=%v", suppressedLogPath, err)
	}
}

func assertPureJSONRPCLines(t *testing.T, rawOut, expectedRepo string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(rawOut), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected exactly 2 JSON-RPC responses on stdout, got %d:\n%s", len(lines), rawOut)
	}
	for i, line := range lines {
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("stdout line %d is not valid JSON-RPC: %v\nline: %q", i+1, err, line)
		}
	}
	if !strings.Contains(lines[1], expectedRepo) {
		t.Fatalf("expected workspace_list response to include %q, got: %s", expectedRepo, lines[1])
	}
}
