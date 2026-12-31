package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

type fakeACPAgent struct {
	conn *acp.AgentSideConnection

	mu              sync.Mutex
	cancelled       chan struct{}
	cancelRequested bool
	sessionMeta     map[string]any
	mcpServers      []acp.McpServer
	modes           []string
	configCalls     []string
	initCount       int
	newSessionCount int
	loadCount       int
	promptCount     int
	reloadCalls     []map[string]any
	reloadMCPCalls  int
}

func newFakeACPAgent() *fakeACPAgent {
	return &fakeACPAgent{}
}

func (a *fakeACPAgent) Initialize(_ context.Context, _ acp.InitializeRequest) (acp.InitializeResponse, error) {
	a.mu.Lock()
	a.initCount++
	a.mu.Unlock()
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentCapabilities: acp.AgentCapabilities{
			LoadSession: true,
		},
		AuthMethods: []acp.AuthMethod{
			{Agent: &acp.AuthMethodAgent{Id: "xai.api_key", Name: "API Key"}},
		},
	}, nil
}

func (a *fakeACPAgent) Authenticate(_ context.Context, _ acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}

func (a *fakeACPAgent) Logout(_ context.Context, _ acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}

func (a *fakeACPAgent) NewSession(ctx context.Context, params acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	a.mu.Lock()
	a.newSessionCount++
	a.sessionMeta = params.Meta
	a.mcpServers = append([]acp.McpServer(nil), params.McpServers...)
	seq := a.newSessionCount
	a.mu.Unlock()
	sid := os.Getenv("GBX_WEBUI_HELPER_SESSION_ID")
	if sid == "" {
		sid = fmt.Sprintf("grok-%d", seq)
	}
	if cmds := os.Getenv("GBX_WEBUI_HELPER_COMMANDS"); cmds != "" {
		var list []acp.AvailableCommand
		for _, name := range strings.Split(cmds, ",") {
			list = append(list, acp.AvailableCommand{Name: name, Description: name})
		}
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: acp.SessionId(sid),
			Update: acp.SessionUpdate{
				AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{
					AvailableCommands: list,
				},
			},
		})
	}
	return acp.NewSessionResponse{SessionId: acp.SessionId(sid)}, nil
}

func (a *fakeACPAgent) LoadSession(ctx context.Context, params acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	a.mu.Lock()
	a.loadCount++
	a.sessionMeta = params.Meta
	a.mcpServers = append([]acp.McpServer(nil), params.McpServers...)
	a.mu.Unlock()
	// Replay a historical chunk during LoadSession; runner must suppress it.
	_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
		SessionId: params.SessionId,
		Update:    acp.UpdateAgentMessageText("REPLAYED_HISTORY_SHOULD_BE_SUPPRESSED"),
	})
	if os.Getenv("GBX_WEBUI_HELPER_CONFIG_OPTIONS") == "1" {
		modelOpts := acp.SessionConfigSelectOptionsUngrouped{
			{Value: "claude-opus-4-6", Name: "claude-opus-4-6"},
			{Value: "gpt-5.4", Name: "gpt-5.4"},
		}
		effortOpts := acp.SessionConfigSelectOptionsUngrouped{
			{Value: "low", Name: "Low"},
			{Value: "medium", Name: "Medium"},
			{Value: "high", Name: "High"},
			{Value: "max", Name: "Max"},
		}
		return acp.LoadSessionResponse{
			ConfigOptions: []acp.SessionConfigOption{
				{Select: &acp.SessionConfigOptionSelect{Id: "model", Name: "Model", Type: "select", CurrentValue: "claude-opus-4-6", Options: acp.SessionConfigSelectOptions{Ungrouped: &modelOpts}}},
				{Select: &acp.SessionConfigOptionSelect{Id: "reasoning_effort", Name: "Reasoning Effort", Type: "select", CurrentValue: "low", Options: acp.SessionConfigSelectOptions{Ungrouped: &effortOpts}}},
			},
		}, nil
	}
	return acp.LoadSessionResponse{}, nil
}

func (a *fakeACPAgent) Cancel(_ context.Context, _ acp.CancelNotification) error {
	a.mu.Lock()
	a.cancelRequested = true
	if a.cancelled != nil {
		select {
		case <-a.cancelled:
		default:
			close(a.cancelled)
		}
	}
	a.mu.Unlock()
	return nil
}

func (a *fakeACPAgent) CloseSession(_ context.Context, _ acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, nil
}

func (a *fakeACPAgent) ListSessions(_ context.Context, _ acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, nil
}

func (a *fakeACPAgent) ResumeSession(_ context.Context, _ acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, nil
}

func (a *fakeACPAgent) SetSessionConfigOption(_ context.Context, req acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	if req.ValueId != nil {
		a.mu.Lock()
		a.configCalls = append(a.configCalls, string(req.ValueId.ConfigId)+"="+string(req.ValueId.Value))
		a.mu.Unlock()
		if os.Getenv("GBX_WEBUI_HELPER_CONFIG_OPTIONS") == "1" && req.ValueId.ConfigId == "model" && req.ValueId.Value == "gpt-5.4" {
			modelOpts := acp.SessionConfigSelectOptionsUngrouped{
				{Value: "claude-opus-4-6", Name: "claude-opus-4-6"},
				{Value: "gpt-5.4", Name: "gpt-5.4"},
			}
			gptEfforts := acp.SessionConfigSelectOptionsUngrouped{
				{Value: "low", Name: "Low"},
				{Value: "medium", Name: "Medium"},
				{Value: "high", Name: "High"},
				{Value: "xhigh", Name: "X-High"},
			}
			return acp.SetSessionConfigOptionResponse{
				ConfigOptions: []acp.SessionConfigOption{
					{Select: &acp.SessionConfigOptionSelect{Id: "model", Name: "Model", Type: "select", CurrentValue: "gpt-5.4", Options: acp.SessionConfigSelectOptions{Ungrouped: &modelOpts}}},
					{Select: &acp.SessionConfigOptionSelect{Id: "reasoning_effort", Name: "Reasoning Effort", Type: "select", CurrentValue: "medium", Options: acp.SessionConfigSelectOptions{Ungrouped: &gptEfforts}}},
				},
			}, nil
		}
	}
	return acp.SetSessionConfigOptionResponse{}, nil
}

func (a *fakeACPAgent) SetSessionMode(_ context.Context, req acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	a.mu.Lock()
	a.modes = append(a.modes, string(req.ModeId))
	a.mu.Unlock()
	return acp.SetSessionModeResponse{}, nil
}

func (a *fakeACPAgent) HandleExtensionMethod(_ context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "_x.ai/gbx/reload_provider_models", "x.ai/gbx/reload_provider_models":
		if os.Getenv("GBX_WEBUI_HELPER_NO_HOT_RELOAD") == "1" {
			return nil, acp.NewMethodNotFound(method)
		}
		var parsed map[string]any
		_ = json.Unmarshal(params, &parsed)
		a.mu.Lock()
		a.reloadCalls = append(a.reloadCalls, parsed)
		a.mu.Unlock()
		return map[string]any{"ok": true}, nil
	case "_x.ai/gbx/reload_mcp", "x.ai/gbx/reload_mcp":
		if os.Getenv("GBX_WEBUI_HELPER_NO_HOT_RELOAD") == "1" {
			return nil, acp.NewMethodNotFound(method)
		}
		a.mu.Lock()
		a.reloadMCPCalls++
		a.mu.Unlock()
		return map[string]any{"ok": true}, nil
	case "_x.ai/mcp/list":
		switch os.Getenv("GBX_WEBUI_HELPER_MCP") {
		case "1":
			return map[string]any{
				"servers": []map[string]any{
					{"name": "github", "session": map[string]any{"enabled": true, "status": "connected"}},
					{"name": "linear", "session": map[string]any{"enabled": false, "status": "connected"}},
				},
			}, nil
		case "nested":
			return map[string]any{
				"result": map[string]any{
					"servers": []map[string]any{
						{"name": "gbx-computer-use", "source": "local", "type": "stdio", "session": map[string]any{"enabled": true, "status": "ready"}},
					},
					"sessionMcpResolved": true,
				},
			}, nil
		}
	}
	return nil, acp.NewMethodNotFound(method)
}

func (a *fakeACPAgent) promptBackgroundSubagents(ctx context.Context, sid acp.SessionId, method string) (acp.PromptResponse, error) {
	update := func(u acp.SessionUpdate) error {
		return a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: sid, Update: u})
	}
	notify := func(payload map[string]any) error {
		return a.conn.NotifyExtension(ctx, method, map[string]any{"sessionId": sid, "update": payload})
	}
	for i := range 3 {
		id, subID := fmt.Sprintf("call_%d", i), fmt.Sprintf("sub_%d", i)
		desc := fmt.Sprintf("Check city %d weather", i)
		if err := update(acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{
			ToolCallId: acp.ToolCallId(id), Title: "spawn_subagent", Status: acp.ToolCallStatusPending,
			RawInput: map[string]any{"description": desc, "background": true},
			Meta:     map[string]any{"x.ai/tool": map[string]any{"name": "spawn_subagent", "kind": "task"}},
		}}); err != nil {
			return acp.PromptResponse{}, err
		}
		if err := notify(map[string]any{
			"sessionUpdate": "subagent_spawned", "subagent_id": subID, "child_session_id": subID,
			"subagent_type": "general-purpose", "description": desc,
		}); err != nil {
			return acp.PromptResponse{}, err
		}
		// Background launch returns text; completion arrives on the extension channel.
		completed := acp.ToolCallStatusCompleted
		if err := update(acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{
			ToolCallId: acp.ToolCallId(id), Status: &completed,
			RawOutput: "Subagent started in background.\nsubagent_id: " + subID,
		}}); err != nil {
			return acp.PromptResponse{}, err
		}
	}
	for _, i := range []int{2, 0, 1} {
		if err := notify(map[string]any{
			"sessionUpdate": "subagent_finished", "subagent_id": fmt.Sprintf("sub_%d", i),
			"status": "completed", "tool_calls": i + 1, "duration_ms": (i + 1) * 1000,
			"tokens_used": (i + 1) * 100, "output": fmt.Sprintf("City %d forecast", i),
		}); err != nil {
			return acp.PromptResponse{}, err
		}
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func (a *fakeACPAgent) Prompt(ctx context.Context, params acp.PromptRequest) (acp.PromptResponse, error) {
	a.mu.Lock()
	a.promptCount++
	turnNum := a.promptCount
	cancelCh := make(chan struct{})
	if a.cancelRequested {
		close(cancelCh)
		a.cancelRequested = false
	}
	a.cancelled = cancelCh
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.cancelled = nil
		a.cancelRequested = false
		a.mu.Unlock()
	}()

	if crashTurn, err := strconv.Atoi(os.Getenv("GBX_WEBUI_HELPER_CRASH_ON_TURN")); err == nil && crashTurn > 0 && turnNum == crashTurn {
		_, _ = os.Stderr.WriteString("simulated worker crash on turn\n")
		os.Exit(1)
	}
	if sleepTurn, err := strconv.Atoi(os.Getenv("GBX_WEBUI_HELPER_SLEEP_ON_TURN")); err == nil && sleepTurn > 0 && turnNum == sleepTurn {
		select {
		case <-cancelCh:
			return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
		case <-ctx.Done():
			return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
		case <-time.After(30 * time.Second):
		}
	}
	if os.Getenv("GBX_WEBUI_HELPER_STATS") == "1" {
		a.mu.Lock()
		payload := map[string]any{
			"pid":              os.Getpid(),
			"init_count":       a.initCount,
			"new_count":        a.newSessionCount,
			"load_count":       a.loadCount,
			"prompt_count":     a.promptCount,
			"session_id":       string(params.SessionId),
			"reload_calls":     append([]map[string]any(nil), a.reloadCalls...),
			"reload_mcp_calls": a.reloadMCPCalls,
			"config_calls":     append([]string(nil), a.configCalls...),
			"modes":            append([]string(nil), a.modes...),
			"mcp_servers":      append([]acp.McpServer(nil), a.mcpServers...),
			"builtin_mcp_url":  os.Getenv("GBX_BUILTIN_MCP_URL"),
			"builtin_mcp_name": os.Getenv("GBX_BUILTIN_MCP_NAME"),
			"no_computer_use":  os.Getenv("GBX_NO_COMPUTER_USE"),
			"grok_home":        os.Getenv("GBX_GROK_HOME"),
			"sandbox":          os.Getenv("GBX_GROK_SANDBOX"),
		}
		a.mu.Unlock()
		if os.Getenv("GBX_WEBUI_HELPER_PROBE_MCP") == "1" {
			if mcpURL := strings.TrimSpace(os.Getenv("GBX_BUILTIN_MCP_URL")); mcpURL != "" {
				payload["mcp_probe"] = probeBuiltinMCP(mcpURL, os.Getenv("GBX_XAI_API_KEY"))
			}
		}
		encoded, _ := json.Marshal(payload)
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update:    acp.UpdateAgentMessageText(string(encoded)),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}
	if os.Getenv("GBX_WEBUI_HELPER_ECHO_MCP") == "1" {
		a.mu.Lock()
		servers := append([]acp.McpServer(nil), a.mcpServers...)
		a.mu.Unlock()
		encoded, _ := json.Marshal(servers)
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update:    acp.UpdateAgentMessageText(string(encoded)),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}
	if os.Getenv("GBX_WEBUI_HELPER_ACCEPT_EDITS") == "1" {
		editKind := acp.ToolKindEdit
		editTitle := "search_replace"
		editResp, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: params.SessionId,
			ToolCall: acp.ToolCallUpdate{
				ToolCallId: "tu-edit",
				Kind:       &editKind,
				Title:      &editTitle,
				RawInput:   map[string]any{"file_path": "/w/a.go", "old_string": "a", "new_string": "b"},
			},
			Options: []acp.PermissionOption{
				{OptionId: "edit-once", Name: "Allow once", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "edit-deny", Name: "Deny", Kind: acp.PermissionOptionKindRejectOnce},
			},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		execKind := acp.ToolKindExecute
		execTitle := "run_terminal_command"
		execResp, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: params.SessionId,
			ToolCall: acp.ToolCallUpdate{
				ToolCallId: "tu-exec",
				Kind:       &execKind,
				Title:      &execTitle,
				RawInput:   map[string]any{"command": "rm -rf /tmp/x"},
			},
			Options: []acp.PermissionOption{
				{OptionId: "exec-once", Name: "Allow once", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "exec-deny", Name: "Deny", Kind: acp.PermissionOptionKindRejectOnce},
			},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		a.mu.Lock()
		modes := strings.Join(a.modes, ",")
		autoMode, _ := a.sessionMeta["autoMode"].(bool)
		a.mu.Unlock()
		editOpt := ""
		if editResp.Outcome.Selected != nil {
			editOpt = string(editResp.Outcome.Selected.OptionId)
		}
		execOpt := ""
		if execResp.Outcome.Selected != nil {
			execOpt = string(execResp.Outcome.Selected.OptionId)
		}
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update:    acp.UpdateAgentMessageText("auto=" + strconv.FormatBool(autoMode) + " modes=" + modes + " edit=" + editOpt + " exec=" + execOpt),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	if os.Getenv("GBX_WEBUI_HELPER_ASK_PLAN") == "1" {
		askTitle := "ask_user_question"
		askResp, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: params.SessionId,
			ToolCall: acp.ToolCallUpdate{
				ToolCallId: "tu-ask",
				Title:      &askTitle,
				RawInput: map[string]any{
					"questions": []map[string]any{
						{"question": "Target env?", "options": []map[string]any{{"label": "staging"}}},
					},
				},
			},
			Options: []acp.PermissionOption{
				{OptionId: "ask-allow", Name: "Submit", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "ask-deny", Name: "Cancel", Kind: acp.PermissionOptionKindRejectOnce},
			},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		switchKind := acp.ToolKindSwitchMode
		planTitle := "exit_plan_mode"
		planResp, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: params.SessionId,
			ToolCall: acp.ToolCallUpdate{
				ToolCallId: "tu-plan",
				Kind:       &switchKind,
				Title:      &planTitle,
				RawInput:   map[string]any{"planContent": "## Step 1\nShip it"},
			},
			Options: []acp.PermissionOption{
				{OptionId: "plan-allow", Name: "Approve", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "plan-deny", Name: "Keep planning", Kind: acp.PermissionOptionKindRejectOnce},
			},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		// Give async SetSessionMode a moment to arrive before reading a.modes.
		time.Sleep(50 * time.Millisecond)
		a.mu.Lock()
		modes := strings.Join(a.modes, ",")
		a.mu.Unlock()
		metaJSON, _ := json.Marshal(map[string]any{
			"askMeta":  askResp.Outcome.Selected.Meta,
			"planMeta": planResp.Outcome.Selected.Meta,
			"modes":    modes,
		})
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update:    acp.UpdateAgentMessageText(string(metaJSON)),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}
	if os.Getenv("GBX_WEBUI_HELPER_PERMISSION") == "1" {
		kind := acp.ToolKindExecute
		title := "Run db migration"
		resp, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: params.SessionId,
			ToolCall: acp.ToolCallUpdate{
				ToolCallId: "tu-1",
				Kind:       &kind,
				Title:      &title,
				RawInput:   map[string]any{"command": "migrate up", "token": "hush"},
				Locations:  []acp.ToolCallLocation{{Path: "/w/db.sql"}},
			},
			Options: []acp.PermissionOption{
				{OptionId: "opt-once", Name: "Allow once", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "opt-always", Name: "Always allow", Kind: acp.PermissionOptionKindAllowAlways},
				{OptionId: "opt-deny", Name: "Deny", Kind: acp.PermissionOptionKindRejectOnce},
			},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		chosen := "cancelled"
		if resp.Outcome.Selected != nil {
			chosen = string(resp.Outcome.Selected.OptionId)
		}
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update:    acp.UpdateAgentMessageText("selected:" + chosen),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	if os.Getenv("GBX_WEBUI_HELPER_SLEEP") != "" {
		select {
		case <-cancelCh:
			return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
		case <-ctx.Done():
			return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
		case <-time.After(30 * time.Second):
		}
	}

	if method := os.Getenv("GBX_WEBUI_HELPER_BACKGROUND_SUBAGENTS"); method != "" {
		return a.promptBackgroundSubagents(ctx, params.SessionId, method)
	}

	if os.Getenv("GBX_WEBUI_HELPER_SUBAGENTS") == "1" {
		otherKind := acp.ToolKindOther
		completed := acp.ToolCallStatusCompleted
		desc := "Check weather"
		xaiMeta := map[string]any{
			"x.ai/tool": map[string]any{"name": "spawn_subagent", "kind": "task"},
		}
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update: acp.SessionUpdate{
				ToolCall: &acp.SessionUpdateToolCall{
					ToolCallId: "call_sub_1",
					Title:      "spawn_subagent",
					RawInput:   map[string]any{"prompt": "Forecast", "description": desc},
					Meta:       xaiMeta,
					Status:     acp.ToolCallStatusPending,
				},
			},
		})
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update: acp.SessionUpdate{
				ToolCallUpdate: &acp.SessionToolCallUpdate{
					ToolCallId: "call_sub_1",
					Kind:       &otherKind,
					Title:      &desc,
					RawInput:   map[string]any{"variant": "Task", "prompt": "Forecast", "description": desc},
					Meta:       xaiMeta,
				},
			},
		})
		_ = a.conn.NotifyExtension(ctx, "_x.ai/session/update", map[string]any{
			"sessionId": string(params.SessionId),
			"update": map[string]any{
				"sessionUpdate": "subagent_spawned",
				"subagent_id":   "sub_run_1",
				"subagent_type": "general-purpose",
				"description":   desc,
			},
		})
		_ = a.conn.NotifyExtension(ctx, "_x.ai/session/update", map[string]any{
			"sessionId": string(params.SessionId),
			"update": map[string]any{
				"sessionUpdate": "subagent_finished",
				"subagent_id":   "sub_run_1",
				"status":        "completed",
				"tool_calls":    4,
				"duration_ms":   1500,
				"tokens_used":   900,
			},
		})
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update: acp.SessionUpdate{
				ToolCallUpdate: &acp.SessionToolCallUpdate{
					ToolCallId: "call_sub_1",
					Status:     &completed,
					Content:    []acp.ToolCallContent{acp.ToolContent(acp.TextBlock("Sunny tomorrow"))},
					RawOutput: map[string]any{
						"type":          "SubagentCompleted",
						"subagent_id":   "sub_run_1",
						"subagent_type": "general-purpose",
						"tool_calls":    4,
						"duration_ms":   1500,
						"output":        "Sunny tomorrow",
					},
				},
			},
		})
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update:    acp.UpdateAgentMessageText("done"),
		})
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}

	if costText := os.Getenv("GBX_WEBUI_HELPER_COST"); costText != "" {
		if cost, err := strconv.ParseFloat(costText, 64); err == nil {
			_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: params.SessionId,
				Update: acp.SessionUpdate{
					UsageUpdate: &acp.SessionUsageUpdate{
						Used: 512,
						Size: 200000,
						Cost: &acp.Cost{Amount: cost, Currency: "USD"},
					},
				},
			})
		}
	}

	if text := os.Getenv("GBX_WEBUI_HELPER_TEXT"); text != "" {
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update:    acp.UpdateAgentMessageText(text),
		})
	}
	if os.Getenv("GBX_WEBUI_HELPER_CONFIG_OPTIONS") == "1" {
		a.mu.Lock()
		calls := strings.Join(a.configCalls, ",")
		a.mu.Unlock()
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: params.SessionId,
			Update:    acp.UpdateAgentMessageText("config_calls:" + calls),
		})
	}

	inTok, _ := strconv.Atoi(os.Getenv("GBX_WEBUI_HELPER_USAGE_IN"))
	outTok, _ := strconv.Atoi(os.Getenv("GBX_WEBUI_HELPER_USAGE_OUT"))
	var usage *acp.Usage
	if inTok > 0 || outTok > 0 {
		usage = &acp.Usage{
			InputTokens:  inTok,
			OutputTokens: outTok,
			TotalTokens:  inTok + outTok,
		}
	}
	return acp.PromptResponse{
		StopReason: acp.StopReasonEndTurn,
		Usage:      usage,
	}, nil
}

func probeBuiltinMCP(mcpURL, apiKey string) map[string]any {
	out := map[string]any{}
	client := &http.Client{Timeout: 5 * time.Second}

	// 1. Unauthenticated POST must fail with 401.
	unauthReq, _ := http.NewRequest(http.MethodPost, mcpURL, bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"probe","version":"1"}}}`))
	unauthReq.Header.Set("Content-Type", "application/json")
	if resp, err := client.Do(unauthReq); err == nil {
		out["unauth_status"] = resp.StatusCode
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	// 2. Authenticated initialize -> 200 OK with Mcp-Session-Id.
	initReq, _ := http.NewRequest(http.MethodPost, mcpURL, bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"probe","version":"1"}}}`))
	initReq.Header.Set("Content-Type", "application/json")
	initReq.Header.Set("Authorization", "Bearer "+apiKey)
	initResp, err := client.Do(initReq)
	if err != nil {
		out["error"] = err.Error()
		return out
	}
	initBody, _ := io.ReadAll(initResp.Body)
	_ = initResp.Body.Close()
	out["init_status"] = initResp.StatusCode
	sid := initResp.Header.Get("Mcp-Session-Id")
	out["session_id"] = sid
	if initResp.StatusCode != http.StatusOK || sid == "" {
		out["init_body"] = string(initBody)
		return out
	}

	// 3. Authenticated tools/list -> returns Computer Use tools.
	listReq, _ := http.NewRequest(http.MethodPost, mcpURL, bytes.NewBufferString(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`))
	listReq.Header.Set("Content-Type", "application/json")
	listReq.Header.Set("Authorization", "Bearer "+apiKey)
	listReq.Header.Set("Mcp-Session-Id", sid)
	listResp, err := client.Do(listReq)
	if err != nil {
		out["error"] = err.Error()
		return out
	}
	listBody, _ := io.ReadAll(listResp.Body)
	_ = listResp.Body.Close()
	out["list_status"] = listResp.StatusCode
	var rpc struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if json.Unmarshal(listBody, &rpc) == nil {
		names := make([]string, 0, len(rpc.Result.Tools))
		for _, tool := range rpc.Result.Tools {
			names = append(names, tool.Name)
		}
		out["tools"] = names
	}
	return out
}

func main() {
	if os.Getenv("GBX_WEBUI_HELPER_CRASH") == "1" {
		_, _ = os.Stderr.WriteString("fatal helper crash\n")
		os.Exit(1)
	}
	slog.SetDefault(slog.New(slog.DiscardHandler))
	agent := newFakeACPAgent()
	conn := acp.NewAgentSideConnection(agent, os.Stdout, os.Stdin)
	agent.conn = conn
	<-conn.Done()
	if os.Getenv("GBX_WEBUI_HELPER_LINGER") == "1" {
		time.Sleep(250 * time.Millisecond)
	}
	os.Exit(0)
}
