package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestMCPToolSchemaBudgetAndIntegrity(t *testing.T) {
	ws := t.TempDir()

	listTools := func(cfg Config, proto string) ([]ToolDef, int) {
		t.Helper()
		srv, err := New(cfg)
		if err != nil {
			t.Fatalf("New server: %v", err)
		}
		defer srv.Close()
		resp, _ := srv.processRequest(context.Background(), json.RawMessage("1"), "tools/list", nil, requestOptions{
			protocolVersion: proto,
		})
		var parsed struct {
			Tools []ToolDef `json:"tools"`
		}
		if err := json.Unmarshal(resp.Result, &parsed); err != nil {
			t.Fatalf("unmarshal tools/list: %v", err)
		}
		return parsed.Tools, len(resp.Result)
	}

	// 1. Regression byte budgets for compact tools/list payloads (before trimming:
	// ComputerUseOnly was 94,730 B with outputSchema / 73,188 B without;
	// Full was 113,556 B with outputSchema / 87,889 B without).
	cuaTools, cuaBytesWithOut := listTools(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      noopCUABackend{},
	}, "2025-06-18")
	if cuaBytesWithOut > 56000 {
		t.Errorf("ComputerUseOnly tools/list (2025-06-18) = %d bytes, exceeds budget 56000 bytes", cuaBytesWithOut)
	}

	_, cuaBytesNoOut := listTools(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      noopCUABackend{},
	}, "2025-03-26")
	if cuaBytesNoOut > 36000 {
		t.Errorf("ComputerUseOnly tools/list (2025-03-26) = %d bytes, exceeds budget 36000 bytes", cuaBytesNoOut)
	}

	fullTools, fullBytesWithOut := listTools(Config{
		Workspaces:        []string{ws},
		EnableComputerUse: true,
		LockWorkspaces:    true,
		CUABackend:        noopCUABackend{},
	}, "2025-06-18")
	if fullBytesWithOut > 72000 {
		t.Errorf("Full tools/list (2025-06-18) = %d bytes, exceeds budget 72000 bytes", fullBytesWithOut)
	}

	_, fullBytesNoOut := listTools(Config{
		Workspaces:        []string{ws},
		EnableComputerUse: true,
		LockWorkspaces:    true,
		CUABackend:        noopCUABackend{},
	}, "2025-03-26")
	if fullBytesNoOut > 46000 {
		t.Errorf("Full tools/list (2025-03-26) = %d bytes, exceeds budget 46000 bytes", fullBytesNoOut)
	}

	// 2. Verify all expected ComputerUseOnly and Full tool names remain present.
	wantCUATools := []string{
		"ui_list_windows", "ui_inspect", "ui_screenshot", "ui_act",
		"browser_read_page", "browser_eval", "browser_tab", "browser_cdp",
		"mobile_list_devices", "mobile_inspect", "mobile_screenshot", "mobile_act",
		"run_batch", "read_batch",
	}
	cuaByName := make(map[string]ToolDef, len(cuaTools))
	for _, td := range cuaTools {
		cuaByName[td.Name] = td
		if strings.TrimSpace(td.Description) == "" {
			t.Errorf("tool %q has empty description", td.Name)
		}
	}
	for _, name := range wantCUATools {
		if _, ok := cuaByName[name]; !ok {
			t.Errorf("ComputerUseOnly tools/list missing tool %q", name)
		}
	}

	wantCodingTools := []string{
		"workspace_list", "list_dir", "read_file", "edit_file", "write_file", "search_code",
		"git_status", "git_diff", "git_log", "git_commit",
		"worktree_create", "worktree_list", "worktree_merge", "worktree_remove",
		"run_command",
	}
	fullByName := make(map[string]ToolDef, len(fullTools))
	for _, td := range fullTools {
		fullByName[td.Name] = td
	}
	for _, name := range append(append([]string(nil), wantCUATools...), wantCodingTools...) {
		if _, ok := fullByName[name]; !ok {
			t.Errorf("Full tools/list missing tool %q", name)
		}
	}

	// 3. Verify key parameter names, types, enums, required fields, and quality 1-100 docs remain intact.
	cdp := cuaByName["browser_cdp"]
	if len(cdp.InputSchema.Required) != 1 || cdp.InputSchema.Required[0] != "action" {
		t.Errorf("browser_cdp required = %v, want [action]", cdp.InputSchema.Required)
	}
	if len(cdp.InputSchema.Properties["action"].Enum) != len(validBrowserCDPActions) {
		t.Errorf("browser_cdp action enum len = %d, want %d", len(cdp.InputSchema.Properties["action"].Enum), len(validBrowserCDPActions))
	}
	for prop, wantType := range map[string]string{
		"action": "string", "cdp_url": "string", "target_id": "string", "script": "string",
		"selector": "string", "format": "string", "quality": "integer", "max_dim": "integer",
		"full_page": "boolean", "save_temp": "boolean", "output_path": "string",
		"timeout_ms": "integer", "cdp_method": "string", "cdp_params": "object",
	} {
		got, ok := cdp.InputSchema.Properties[prop]
		if !ok {
			t.Errorf("browser_cdp missing property %q", prop)
			continue
		}
		if got.Type != wantType {
			t.Errorf("browser_cdp.%s type = %q, want %q", prop, got.Type, wantType)
		}
	}
	if !strings.Contains(cdp.InputSchema.Properties["quality"].Description, "1-100") {
		t.Errorf("browser_cdp.quality description should specify 1-100 range, got %q", cdp.InputSchema.Properties["quality"].Description)
	}

	uiShot := cuaByName["ui_screenshot"]
	if uiShot.InputSchema.Properties["quality"].Type != "number" || !strings.Contains(uiShot.InputSchema.Properties["quality"].Description, "1-100") {
		t.Errorf("ui_screenshot.quality schema unexpected: %+v", uiShot.InputSchema.Properties["quality"])
	}
	if uiShot.InputSchema.Properties["max_dim"].Type != "integer" {
		t.Errorf("ui_screenshot.max_dim type = %q, want integer", uiShot.InputSchema.Properties["max_dim"].Type)
	}

	uiAct := cuaByName["ui_act"]
	if len(uiAct.InputSchema.Properties["action"].Enum) != len(validUIActActions) {
		t.Errorf("ui_act action enum len = %d, want %d", len(uiAct.InputSchema.Properties["action"].Enum), len(validUIActActions))
	}
	mobAct := cuaByName["mobile_act"]
	if len(mobAct.InputSchema.Properties["action"].Enum) != len(validMobileActActions) {
		t.Errorf("mobile_act action enum len = %d, want %d", len(mobAct.InputSchema.Properties["action"].Enum), len(validMobileActActions))
	}
	bTab := cuaByName["browser_tab"]
	if len(bTab.InputSchema.Properties["action"].Enum) != len(validBrowserTabActions) {
		t.Errorf("browser_tab action enum len = %d, want %d", len(bTab.InputSchema.Properties["action"].Enum), len(validBrowserTabActions))
	}
}
