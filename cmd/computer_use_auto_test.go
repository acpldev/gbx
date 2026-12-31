package cmd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureGrokComputerUseConfigLifecycle(t *testing.T) {
	grokHome := t.TempDir()
	t.Setenv("GROK_HOME", grokHome)
	t.Setenv(envNoComputerUse, "")

	fakeBin := filepath.Join(t.TempDir(), "gbx")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	prev := computerUseAutoBinary
	computerUseAutoBinary = func() string { return fakeBin }
	t.Cleanup(func() { computerUseAutoBinary = prev })

	cfgPath := filepath.Join(grokHome, "config.toml")

	// 1. Fresh install creates config.toml with [mcp_servers.gbx-computer-use].
	if err := ensureGrokComputerUseConfig(); err != nil {
		t.Fatalf("first ensureGrokComputerUseConfig: %v", err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, "[mcp_servers.gbx-computer-use]") ||
		!strings.Contains(text, "--computer-use-only") ||
		!strings.Contains(text, "enabled = true") {
		t.Fatalf("unexpected generated config.toml:\n%s", text)
	}

	// 2. Existing user-disabled entry (enabled = false) and custom settings must be preserved untouched.
	disabledCfg := "[models]\ndefault = \"grok-4.6\"\n\n[mcp_servers.gbx-computer-use]\ncommand = \"" +
		strings.ReplaceAll(fakeBin, `\`, `\\`) + "\"\nargs = [\"mcp-server\", \"--computer-use-only\", \"--allow-app\", \"Safari\"]\nenabled = false\n"
	if err := os.WriteFile(cfgPath, []byte(disabledCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureGrokComputerUseConfig(); err != nil {
		t.Fatalf("ensureGrokComputerUseConfig on disabled config: %v", err)
	}
	after, _ := os.ReadFile(cfgPath)
	if string(after) != disabledCfg {
		t.Fatalf("existing user config was unexpectedly modified:\ngot:\n%s\nwant:\n%s", after, disabledCfg)
	}

	// 3. Stale/deleted binary path is healed while preserving enabled = false and custom args.
	staleBin := filepath.Join(t.TempDir(), "removed-gbx")
	staleCfg := "[mcp_servers.gbx-computer-use]\ncommand = \"" +
		strings.ReplaceAll(staleBin, `\`, `\\`) + "\"\nargs = [\"mcp-server\", \"--computer-use-only\"]\nenabled = false\n"
	if err := os.WriteFile(cfgPath, []byte(staleCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureGrokComputerUseConfig(); err != nil {
		t.Fatalf("ensureGrokComputerUseConfig on stale binary: %v", err)
	}
	healed, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(healed), fakeBin) || !strings.Contains(string(healed), "enabled = false") {
		t.Fatalf("expected stale command healed while preserving enabled=false, got:\n%s", healed)
	}

	// 4. GBX_NO_COMPUTER_USE=1 skips creating config.toml completely.
	optOutHome := t.TempDir()
	t.Setenv("GROK_HOME", optOutHome)
	t.Setenv(envNoComputerUse, "1")
	if err := ensureGrokComputerUseConfig(); err != nil {
		t.Fatalf("ensureGrokComputerUseConfig opt-out: %v", err)
	}
	if _, err := os.Stat(filepath.Join(optOutHome, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("expected no config.toml when %s=1, stat err=%v", envNoComputerUse, err)
	}
}

func TestUpsertGrokComputerUseTOMLAppendsCleanly(t *testing.T) {
	existing := "[cli]\nauto_update = true\n"
	got, changed := upsertGrokComputerUseTOML(existing, `C:\Users\dev\gbx.exe`)
	if !changed {
		t.Fatal("expected changed=true")
	}
	if !strings.HasPrefix(got, "[cli]\nauto_update = true\n\n[mcp_servers.gbx-computer-use]\n") {
		t.Fatalf("unexpected appended layout:\n%s", got)
	}
	if !strings.Contains(got, `command = "C:\\Users\\dev\\gbx.exe"`) {
		t.Fatalf("Windows path not escaped properly:\n%s", got)
	}
}

func TestUpsertGrokComputerUseTOMLEdgeCases(t *testing.T) {
	newBin := filepath.Join(t.TempDir(), "new-gbx")
	if err := os.WriteFile(newBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	missingBin := filepath.Join(t.TempDir(), "missing-gbx")

	// 1. Corrupt TOML must never be modified or appended to.
	corrupt := "[cli\nauto_update = true\n"
	if got, changed := upsertGrokComputerUseTOML(corrupt, newBin); changed || got != corrupt {
		t.Fatalf("expected corrupt TOML untouched, got changed=%v:\n%s", changed, got)
	}

	// 2. Commented header + single-quoted literal command path: no duplicate table, stale path healed.
	commentedAndSingleQuoted := "[mcp_servers.gbx-computer-use] # user comment\n" +
		"command = '" + missingBin + "' # stale\n" +
		"args = [\"mcp-server\", \"--computer-use-only\"]\n" +
		"enabled = false\n"
	got, changed := upsertGrokComputerUseTOML(commentedAndSingleQuoted, newBin)
	if !changed {
		t.Fatalf("expected stale single-quoted path to be healed")
	}
	if strings.Count(got, "gbx-computer-use") != 1 {
		t.Fatalf("expected single section without duplication, got:\n%s", got)
	}
	if !strings.Contains(got, newBin) || !strings.Contains(got, "enabled = false") {
		t.Fatalf("expected healed path + preserved enabled=false, got:\n%s", got)
	}

	// 3. Inline table definition must be recognized so no duplicate section is appended.
	inlineTable := "mcp_servers = { \"gbx-computer-use\" = { command = \"" +
		strings.ReplaceAll(newBin, `\`, `\\`) + "\", args = [\"mcp-server\"], enabled = false } }\n"
	if gotInline, changedInline := upsertGrokComputerUseTOML(inlineTable, newBin); changedInline || gotInline != inlineTable {
		t.Fatalf("expected inline table untouched, got changed=%v:\n%s", changedInline, gotInline)
	}
}

func TestNewBuiltinComputerUseMCPServer(t *testing.T) {
	t.Setenv(envNoComputerUse, "1")
	disabledSrv, err := newBuiltinComputerUseMCPServer()
	if err != nil || disabledSrv != nil {
		t.Fatalf("expected (nil, nil) when %s=1, got srv=%v err=%v", envNoComputerUse, disabledSrv, err)
	}

	t.Setenv(envNoComputerUse, "")
	t.Setenv(envCUABackgroundOnly, "1")
	srv, err := newBuiltinComputerUseMCPServer()
	if err != nil || srv == nil {
		t.Fatalf("newBuiltinComputerUseMCPServer: srv=%v err=%v", srv, err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.HTTPHandler())
	defer ts.Close()

	initResp, err := ts.Client().Post(ts.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	if err != nil {
		t.Fatal(err)
	}
	sid := initResp.Header.Get("Mcp-Session-Id")
	initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK || sid == "" {
		t.Fatalf("builtin MCP initialize status=%d sid=%q", initResp.StatusCode, sid)
	}
}
