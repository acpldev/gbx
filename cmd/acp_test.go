package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type acpTestHarness struct {
	proxy       *acpProxy
	clientWrite io.WriteCloser
	clientRead  *bufio.Reader
	agentRead   *bufio.Reader
	agentWrite  io.WriteCloser
	done        chan error
	cancel      context.CancelFunc
}

func newACPTestHarness(t *testing.T, defaultMode string) *acpTestHarness {
	return newACPTestHarnessWithConfig(t, defaultMode, nil)
}

func newACPTestHarnessWithConfig(t *testing.T, defaultMode string, configure func(*acpProxy)) *acpTestHarness {
	t.Helper()
	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()
	agentInR, agentInW := io.Pipe()
	agentOutR, agentOutW := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	proxy := newACPProxy(clientInR, clientOutW, agentInW, agentOutR, defaultMode)
	if configure != nil {
		configure(proxy)
	}
	done := make(chan error, 1)
	go func() {
		done <- proxy.run(ctx)
		_ = clientOutW.Close()
		_ = agentInW.Close()
	}()

	t.Cleanup(func() {
		cancel()
		_ = clientInW.Close()
		_ = agentOutW.Close()
		_ = clientOutR.Close()
		_ = agentInR.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("acp proxy did not exit on cleanup")
		}
	})

	return &acpTestHarness{
		proxy:       proxy,
		clientWrite: clientInW,
		clientRead:  bufio.NewReaderSize(clientOutR, 256*1024),
		agentRead:   bufio.NewReaderSize(agentInR, 256*1024),
		agentWrite:  agentOutW,
		done:        done,
		cancel:      cancel,
	}
}

func acpWriteJSONLine(t *testing.T, w io.Writer, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := w.Write(append(raw, '\n')); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func acpReadJSONLine(t *testing.T, r *bufio.Reader) map[string]any {
	t.Helper()
	lineCh := make(chan []byte, 1)
	errCh := make(chan error, 1)
	go func() {
		b, err := r.ReadBytes('\n')
		if err != nil {
			errCh <- err
			return
		}
		lineCh <- b
	}()
	select {
	case err := <-errCh:
		t.Fatalf("read line: %v", err)
	case b := <-lineCh:
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("unmarshal %q: %v", string(b), err)
		}
		return out
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for JSON-RPC line")
	}
	return nil
}

func TestACPCommandRegistered(t *testing.T) {
	out, err := executeCommand(RootCmd(), "acp", "--help")
	if err != nil {
		t.Fatalf("acp --help failed: %v", err)
	}
	for _, want := range []string{"--mode", "--provider", "--model", "--effort", "--no-leader", "--shared-sessions"} {
		if !contains(out, want) {
			t.Fatalf("expected acp --help to contain %q, got:\n%s", want, out)
		}
	}
	cmd := newACPCommand()
	noLeader, err := cmd.Flags().GetBool("no-leader")
	if err != nil || !noLeader {
		t.Fatalf("expected --no-leader default true, got (%v, %v)", noLeader, err)
	}
	shared, err := cmd.Flags().GetBool("shared-sessions")
	if err != nil || shared {
		t.Fatalf("expected --shared-sessions default false, got (%v, %v)", shared, err)
	}
}

func TestResolveACPInitialMode(t *testing.T) {
	if got, err := resolveACPInitialMode("", false); err != nil || got != acpModeDefault {
		t.Fatalf("empty+default = (%q, %v), want (%q, nil)", got, err, acpModeDefault)
	}
	if got, err := resolveACPInitialMode("", true); err != nil || got != acpModeYOLO {
		t.Fatalf("empty+bypass = (%q, %v), want (%q, nil)", got, err, acpModeYOLO)
	}
	if got, err := resolveACPInitialMode("auto", true); err != nil || got != acpModeAuto {
		t.Fatalf("explicit auto = (%q, %v), want (%q, nil)", got, err, acpModeAuto)
	}
	if _, err := resolveACPInitialMode("invalid", false); err == nil {
		t.Fatalf("expected error for invalid --mode")
	}
}

func TestResolveACPEffort(t *testing.T) {
	if got, err := resolveACPEffort(""); err != nil || got != "" {
		t.Fatalf("empty effort = (%q, %v), want (\"\", nil)", got, err)
	}
	if got, err := resolveACPEffort("HIGH"); err != nil || got != "high" {
		t.Fatalf("HIGH effort = (%q, %v), want (\"high\", nil)", got, err)
	}
	if _, err := resolveACPEffort("turbo-invalid"); err == nil {
		t.Fatalf("expected error for invalid --effort")
	}
}

func TestBuildACPGrokArgs(t *testing.T) {
	got := buildACPGrokArgs(&acpOptions{
		model:    "grok-4.7-fast",
		effort:   "high",
		noLeader: true,
	})
	want := []string{"agent", "--no-leader", "-m", "grok-4.7-fast", "--reasoning-effort", "high", "stdio"}
	if !slices.Equal(got, want) {
		t.Fatalf("buildACPGrokArgs = %v, want %v", got, want)
	}
}

func TestACPProxySessionNewInjectsModesAndConfigOption(t *testing.T) {
	h := newACPTestHarness(t, acpModeDefault)

	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "session/new",
		"params":  map[string]any{"cwd": "/tmp", "mcpServers": []any{}},
	})

	req := acpReadJSONLine(t, h.agentRead)
	if req["method"] != "session/new" {
		t.Fatalf("unexpected agent method: %v", req["method"])
	}

	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"sessionId": "sess-1",
			"configOptions": []map[string]any{
				{"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "grok-4.7-fast"},
			},
		},
	})

	resp := acpReadJSONLine(t, h.clientRead)
	result := resp["result"].(map[string]any)
	modes := result["modes"].(map[string]any)
	if modes["currentModeId"] != acpModeDefault {
		t.Fatalf("currentModeId = %v, want %q", modes["currentModeId"], acpModeDefault)
	}
	avail := modes["availableModes"].([]any)
	if len(avail) != 4 {
		t.Fatalf("availableModes len = %d, want 4", len(avail))
	}

	opts := result["configOptions"].([]any)
	if len(opts) != 2 {
		t.Fatalf("configOptions len = %d, want 2", len(opts))
	}
	modeOpt := opts[0].(map[string]any)
	if modeOpt["id"] != "mode" || modeOpt["category"] != "mode" || modeOpt["currentValue"] != acpModeDefault {
		t.Fatalf("unexpected mode configOption: %#v", modeOpt)
	}
}

func TestACPProxyInjectsModeWhenDownstreamHasSingleModeOrEffortCategoryMode(t *testing.T) {
	h := newACPTestHarness(t, acpModeDefault)

	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "session/new",
		"params":  map[string]any{"cwd": "/tmp"},
	})
	_ = acpReadJSONLine(t, h.agentRead)

	// Simulate Grok Build returning a 1-item modes list and reasoning_effort tagged category:"mode".
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"sessionId": "sess-grok",
			"modes": map[string]any{
				"currentModeId":  "default",
				"availableModes": []map[string]any{{"id": "default", "name": "Default"}},
			},
			"configOptions": []map[string]any{
				{"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "deepseek-v4.1-flash"},
				{"id": "reasoning_effort", "name": "Reasoning Effort", "category": "mode", "type": "select", "currentValue": "max"},
			},
		},
	})

	resp := acpReadJSONLine(t, h.clientRead)
	result := resp["result"].(map[string]any)
	avail := result["modes"].(map[string]any)["availableModes"].([]any)
	if len(avail) != 4 {
		t.Fatalf("expected 4 injected modes, got %d: %#v", len(avail), avail)
	}
	opts := result["configOptions"].([]any)
	if len(opts) != 3 {
		t.Fatalf("expected 3 configOptions (mode + model + reasoning_effort), got %d: %#v", len(opts), opts)
	}
	if opts[0].(map[string]any)["id"] != "mode" {
		t.Fatalf("expected injected mode option at index 0, got %#v", opts[0])
	}
}

func TestACPProxyYOLOInjectsMetaAndAutoApprovesPermissions(t *testing.T) {
	h := newACPTestHarness(t, "yolo")

	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "session/new",
		"params":  map[string]any{"cwd": "/tmp", "mcpServers": []any{}},
	})

	req := acpReadJSONLine(t, h.agentRead)
	params := req["params"].(map[string]any)
	meta := params["_meta"].(map[string]any)
	// Worker receives yoloMode=false so live downgrades out of YOLO mid-session
	// still intercept session/request_permission on the proxy.
	if meta["yoloMode"] != false {
		t.Fatalf("expected worker _meta.yoloMode=false, got %#v", meta)
	}

	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result":  map[string]any{"sessionId": "sess-yolo"},
	})
	resp := acpReadJSONLine(t, h.clientRead)
	result := resp["result"].(map[string]any)
	if result["modes"].(map[string]any)["currentModeId"] != acpModeYOLO {
		t.Fatalf("expected currentModeId=%q, got %#v", acpModeYOLO, result["modes"])
	}

	// Shell execution permission is auto-approved in YOLO mode.
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      99,
		"method":  "session/request_permission",
		"params": map[string]any{
			"sessionId": "sess-yolo",
			"toolCall":  map[string]any{"kind": "execute", "title": "Run go test"},
			"options": []map[string]any{
				{"optionId": "allow_once_id", "kind": "allow_once"},
				{"optionId": "reject_once_id", "kind": "reject_once"},
			},
		},
	})

	permReply := acpReadJSONLine(t, h.agentRead)
	if permReply["id"].(float64) != 99 {
		t.Fatalf("unexpected permission reply id: %#v", permReply)
	}
	outcome := permReply["result"].(map[string]any)["outcome"].(map[string]any)
	if outcome["outcome"] != "selected" || outcome["optionId"] != "allow_once_id" {
		t.Fatalf("unexpected auto-approve outcome: %#v", outcome)
	}

	// Interactive prompts across Grok Build ACP payload shapes are forwarded to client even in YOLO mode.
	interactiveCases := []struct {
		id       int
		toolCall map[string]any
	}{
		{
			id:       100,
			toolCall: map[string]any{"kind": "other", "title": "AskUserQuestion"},
		},
		{
			id: 101,
			toolCall: map[string]any{
				"kind":  "other",
				"title": "Which database should we use?",
				"_meta": map[string]any{"x.ai/tool": map[string]any{"name": "ask_user_question"}},
			},
		},
		{
			id:       102,
			toolCall: map[string]any{"kind": "switch_mode", "title": "Ready to implement plan"},
		},
		{
			id: 103,
			toolCall: map[string]any{
				"kind":     "other",
				"title":    "Clarify requirements",
				"rawInput": map[string]any{"questions": []any{map[string]any{"q": "Pick one"}}},
			},
		},
	}
	for _, tc := range interactiveCases {
		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      tc.id,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": "sess-yolo",
				"toolCall":  tc.toolCall,
				"options":   []map[string]any{{"optionId": "allow_once_id", "kind": "allow_once"}},
			},
		})
		forwarded := acpReadJSONLine(t, h.clientRead)
		if forwarded["method"] != "session/request_permission" || int(forwarded["id"].(float64)) != tc.id {
			t.Fatalf("expected interactive toolCall %d to be forwarded to client, got %#v", tc.id, forwarded)
		}
	}

	// Live downgrade YOLO -> Default via session/set_mode must stop auto-approving shell commands.
	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      104,
		"method":  "session/set_mode",
		"params":  map[string]any{"sessionId": "sess-yolo", "modeId": acpModeDefault},
	})
	setModeReq := acpReadJSONLine(t, h.agentRead)
	if setModeReq["method"] != "session/set_mode" {
		t.Fatalf("expected session/set_mode forwarded to worker, got %#v", setModeReq)
	}
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      104,
		"result":  map[string]any{},
	})
	_ = acpReadJSONLine(t, h.clientRead)

	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      105,
		"method":  "session/request_permission",
		"params": map[string]any{
			"sessionId": "sess-yolo",
			"toolCall":  map[string]any{"kind": "execute", "title": "Run git clean -fdx"},
			"options":   []map[string]any{{"optionId": "allow_once_id", "kind": "allow_once"}},
		},
	})
	downgraded := acpReadJSONLine(t, h.clientRead)
	if downgraded["method"] != "session/request_permission" || int(downgraded["id"].(float64)) != 105 {
		t.Fatalf("expected execute permission to be forwarded after YOLO->Default downgrade, got %#v", downgraded)
	}
}

func TestACPProxyLiveSwitchAndAutoEditMode(t *testing.T) {
	h := newACPTestHarness(t, acpModeDefault)

	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "session/new",
		"params":  map[string]any{"cwd": "/tmp"},
	})
	_ = acpReadJSONLine(t, h.agentRead)
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"sessionId": "sess-switch",
			"configOptions": []map[string]any{
				{"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "grok-4.7-fast"},
			},
		},
	})
	_ = acpReadJSONLine(t, h.clientRead)

	// Switch to Auto Edit via session/set_config_option.
	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/set_config_option",
		"params": map[string]any{
			"sessionId": "sess-switch",
			"configId":  "mode",
			"value":     acpModeAuto,
		},
	})

	internalReq := acpReadJSONLine(t, h.agentRead)
	if internalReq["method"] != "session/set_mode" {
		t.Fatalf("expected internal session/set_mode, got %#v", internalReq)
	}
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      internalReq["id"],
		"result":  map[string]any{},
	})

	setResp := acpReadJSONLine(t, h.clientRead)
	if setResp["id"].(float64) != 2 {
		t.Fatalf("expected response id 2, got %#v", setResp)
	}
	opts := setResp["result"].(map[string]any)["configOptions"].([]any)
	foundAuto := false
	for _, item := range opts {
		m := item.(map[string]any)
		if m["id"] == "mode" && m["currentValue"] == acpModeAuto {
			foundAuto = true
		}
	}
	if !foundAuto {
		t.Fatalf("expected mode option currentValue=%q in %#v", acpModeAuto, opts)
	}

	notif := acpReadJSONLine(t, h.clientRead)
	if notif["method"] != "session/update" {
		t.Fatalf("expected session/update notification, got %#v", notif)
	}

	// Stale "default" echo from a single-mode worker must not clobber Auto Edit.
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": "sess-switch",
			"update": map[string]any{
				"sessionUpdate": "current_mode_update",
				"currentModeId": "default",
			},
		},
	})

	// Edit tool is still auto-approved in Auto Edit mode.
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      201,
		"method":  "session/request_permission",
		"params": map[string]any{
			"sessionId": "sess-switch",
			"toolCall":  map[string]any{"kind": "edit", "title": "Edit main.go"},
			"options":   []map[string]any{{"optionId": "allow_edit", "kind": "allow_once"}},
		},
	})
	editReply := acpReadJSONLine(t, h.agentRead)
	if editReply["id"].(float64) != 201 {
		t.Fatalf("expected auto-approve reply for edit, got %#v", editReply)
	}

	// Execute tool is still forwarded to client in Auto Edit mode.
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      202,
		"method":  "session/request_permission",
		"params": map[string]any{
			"sessionId": "sess-switch",
			"toolCall":  map[string]any{"kind": "execute", "title": "Run rm -rf"},
			"options":   []map[string]any{{"optionId": "allow_exec", "kind": "allow_once"}},
		},
	})
	execReq := acpReadJSONLine(t, h.clientRead)
	if execReq["method"] != "session/request_permission" || execReq["id"].(float64) != 202 {
		t.Fatalf("expected execute permission to be forwarded to client, got %#v", execReq)
	}
}

func TestACPProxyInitializeAutoAuthenticatesXAIKey(t *testing.T) {
	h := newACPTestHarnessWithConfig(t, acpModeDefault, func(p *acpProxy) {
		p.autoAuthAPIKey = true
	})

	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": 1},
	})
	initReq := acpReadJSONLine(t, h.agentRead)
	if initReq["method"] != "initialize" {
		t.Fatalf("expected initialize forwarded to agent, got %#v", initReq)
	}

	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"protocolVersion": 1,
			"authMethods": []map[string]any{
				{"id": "xai.api_key", "name": "xAI API Key"},
			},
		},
	})

	// Proxy sends internal authenticate(xai.api_key, headless=true) to worker.
	authReq := acpReadJSONLine(t, h.agentRead)
	if authReq["method"] != "authenticate" {
		t.Fatalf("expected internal authenticate request, got %#v", authReq)
	}
	authParams := authReq["params"].(map[string]any)
	if authParams["methodId"] != "xai.api_key" {
		t.Fatalf("unexpected methodId: %#v", authParams)
	}
	if authMeta, _ := authParams["_meta"].(map[string]any); authMeta["headless"] != true {
		t.Fatalf("expected _meta.headless=true, got %#v", authParams)
	}

	// Client receives the original initialize response and does not see the internal authenticate response.
	initResp := acpReadJSONLine(t, h.clientRead)
	if int(initResp["id"].(float64)) != 1 {
		t.Fatalf("expected initialize response id=1, got %#v", initResp)
	}
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      authReq["id"],
		"result":  map[string]any{},
	})
}

func TestACPProxyPlanInitialModeActivatesWorker(t *testing.T) {
	h := newACPTestHarness(t, acpModePlan)

	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "session/new",
		"params":  map[string]any{"cwd": "/tmp"},
	})
	_ = acpReadJSONLine(t, h.agentRead)

	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"sessionId": "sess-plan",
			"modes": map[string]any{
				"currentModeId": "default",
				"availableModes": []map[string]any{
					{"id": "default", "name": "Default"},
					{"id": "plan", "name": "Plan"},
				},
			},
		},
	})

	// Proxy must immediately activate plan mode on the worker.
	setPlanReq := acpReadJSONLine(t, h.agentRead)
	if setPlanReq["method"] != "session/set_mode" {
		t.Fatalf("expected internal session/set_mode(plan), got %#v", setPlanReq)
	}
	if setPlanReq["params"].(map[string]any)["modeId"] != acpModePlan {
		t.Fatalf("expected modeId=%q, got %#v", acpModePlan, setPlanReq["params"])
	}

	resp := acpReadJSONLine(t, h.clientRead)
	if resp["result"].(map[string]any)["modes"].(map[string]any)["currentModeId"] != acpModePlan {
		t.Fatalf("expected client response currentModeId=%q, got %#v", acpModePlan, resp["result"])
	}
}

func TestACPProxyExitsWhenAgentClosesOrContextCancelsWithOpenStdin(t *testing.T) {
	t.Run("agent_eof_unblocks_open_stdin", func(t *testing.T) {
		clientInR, clientInW := io.Pipe()
		defer clientInW.Close()
		defer clientInR.Close()
		clientOutR, clientOutW := io.Pipe()
		defer clientOutR.Close()
		defer clientOutW.Close()
		agentInR, agentInW := io.Pipe()
		defer agentInR.Close()
		defer agentInW.Close()
		agentOutR, agentOutW := io.Pipe()
		defer agentOutR.Close()

		proxy := newACPProxy(clientInR, io.Discard, io.Discard, agentOutR, acpModeDefault)
		done := make(chan error, 1)
		go func() {
			done <- proxy.run(context.Background())
		}()

		// Simulate child grok exiting while IDE keeps stdin open.
		_ = agentOutW.Close()

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("expected clean exit on agent EOF, got %v", err)
			}
		case <-time.After(1 * time.Second):
			t.Fatalf("proxy.run hung on open clientIn after agentOut closed")
		}
	})

	t.Run("context_cancel_unblocks_open_pipes", func(t *testing.T) {
		clientInR, clientInW := io.Pipe()
		defer clientInW.Close()
		defer clientInR.Close()
		agentOutR, agentOutW := io.Pipe()
		defer agentOutW.Close()
		defer agentOutR.Close()

		ctx, cancel := context.WithCancel(context.Background())
		proxy := newACPProxy(clientInR, io.Discard, io.Discard, agentOutR, acpModeDefault)
		done := make(chan error, 1)
		go func() {
			done <- proxy.run(ctx)
		}()

		cancel()

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("expected nil error on context cancel, got %v", err)
			}
		case <-time.After(1 * time.Second):
			t.Fatalf("proxy.run hung after context cancellation")
		}
	})
}

func TestACPProxyConfigOptionUpdateAndLargeLines(t *testing.T) {
	h := newACPTestHarness(t, acpModeDefault)

	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "session/new",
		"params":  map[string]any{"cwd": "/tmp"},
	})
	_ = acpReadJSONLine(t, h.agentRead)
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result":  map[string]any{"sessionId": "sess-large"},
	})
	_ = acpReadJSONLine(t, h.clientRead)

	// Downstream sends config_option_update without mode; proxy re-injects mode.
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": "sess-large",
			"update": map[string]any{
				"sessionUpdate": "config_option_update",
				"configOptions": []map[string]any{
					{"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "grok-4.7-fast"},
				},
			},
		},
	})
	upd := acpReadJSONLine(t, h.clientRead)
	updOpts := upd["params"].(map[string]any)["update"].(map[string]any)["configOptions"].([]any)
	if len(updOpts) != 2 {
		t.Fatalf("expected 2 configOptions after re-injecting mode, got %#v", updOpts)
	}

	// Verify >128KB payload passes through cleanly without truncation.
	bigText := strings.Repeat("a", 160*1024)
	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "session/prompt",
		"params":  map[string]any{"sessionId": "sess-large", "text": bigText},
	})
	got := acpReadJSONLine(t, h.agentRead)
	if got["params"].(map[string]any)["text"].(string) != bigText {
		t.Fatalf("large payload was altered")
	}
}

func TestPrepareACPGrokHomeIsolatesSessionsAndLinksSharedConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_GROK_HOME", "")
	t.Setenv("GROK_HOME", "")

	srcGrok := filepath.Join(home, ".grok")
	if err := os.MkdirAll(filepath.Join(srcGrok, "skills", "my-skill"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcGrok, "sessions", "sess-grok-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"config.toml":          "[mcp_servers.demo]\ncommand = \"echo\"\n",
		"AGENTS.md":            "# user instructions\n",
		"trusted_folders.toml": "trusted = [\"/tmp\"]\n",
		"auth.json":            "{\"token\":\"native\"}\n",
		"active_sessions.json": "[\"sess-grok-1\"]\n",
	} {
		if err := os.WriteFile(filepath.Join(srcGrok, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Default gbx acp uses unified ~/.gbx/grok with sessions -> ~/.gbx/sessions.
	acpHome, err := resolveACPGrokHome(false, false)
	if err != nil {
		t.Fatalf("resolveACPGrokHome: %v", err)
	}
	wantHome := filepath.Join(home, ".gbx", "grok")
	wantSessions := filepath.Join(home, ".gbx", "sessions")
	if acpHome != wantHome {
		t.Fatalf("acpHome = %q, want %q", acpHome, wantHome)
	}
	target, err := os.Readlink(filepath.Join(acpHome, "sessions"))
	if err != nil || filepath.Clean(target) != filepath.Clean(wantSessions) {
		t.Fatalf("acpHome/sessions symlink = (%q, %v), want %q", target, err, wantSessions)
	}
	if _, err := os.Stat(filepath.Join(wantSessions, "sess-grok-1")); !os.IsNotExist(err) {
		t.Fatalf("external ~/.grok/sessions leaked into ~/.gbx/sessions: err=%v", err)
	}
	for _, shared := range []string{"config.toml", "AGENTS.md", "trusted_folders.toml", "skills"} {
		if _, err := os.Stat(filepath.Join(acpHome, shared)); err != nil {
			t.Fatalf("expected shared entry %q in %s: %v", shared, acpHome, err)
		}
	}
	for _, isolated := range []string{"active_sessions.json", "auth.json"} {
		if _, err := os.Lstat(filepath.Join(acpHome, isolated)); !os.IsNotExist(err) {
			t.Fatalf("expected %q to stay isolated (not linked into %s), lstat err=%v", isolated, acpHome, err)
		}
	}

	// --shared-sessions and explicit GBX_GROK_HOME opt out of ~/.gbx/grok isolation.
	if got, err := resolveACPGrokHome(true, false); err != nil || got != "" {
		t.Fatalf("expected empty acpHome when sharedSessions=true, got (%q, %v)", got, err)
	}
	t.Setenv("GBX_GROK_HOME", filepath.Join(home, "custom-grok"))
	if got, err := resolveACPGrokHome(false, false); err != nil || got != "" {
		t.Fatalf("expected empty acpHome when GBX_GROK_HOME is set, got (%q, %v)", got, err)
	}
}

func nativeFourModesPayload(current string) map[string]any {
	return map[string]any{
		"currentModeId": current,
		"availableModes": []map[string]any{
			{"id": acpModeDefault, "name": "Default"},
			{"id": acpModeAuto, "name": "Auto Edit"},
			{"id": acpModePlan, "name": "Plan"},
			{"id": acpModeYOLO, "name": "YOLO"},
		},
	}
}

func TestACPProxyNativeFourModePassthrough(t *testing.T) {
	t.Run("default_mode_passthrough_no_injection_no_permission_interception", func(t *testing.T) {
		h := newACPTestHarness(t, acpModeDefault)

		acpWriteJSONLine(t, h.clientWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "session/new",
			"params":  map[string]any{"cwd": "/tmp", "mcpServers": []any{}},
		})
		_ = acpReadJSONLine(t, h.agentRead)

		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result": map[string]any{
				"sessionId": "sess-native",
				"modes":     nativeFourModesPayload(acpModeDefault),
				"configOptions": []map[string]any{
					{"id": "provider", "name": "Provider", "type": "select", "currentValue": "prov-a"},
					{"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "m1"},
					{"id": "reasoning_effort", "name": "Reasoning Effort", "category": "thought_level", "type": "select", "currentValue": "medium"},
				},
			},
		})

		resp := acpReadJSONLine(t, h.clientRead)
		result := resp["result"].(map[string]any)
		modes := result["modes"].(map[string]any)
		if modes["currentModeId"] != acpModeDefault {
			t.Fatalf("currentModeId = %v, want %q", modes["currentModeId"], acpModeDefault)
		}
		opts := result["configOptions"].([]any)
		if len(opts) != 3 {
			t.Fatalf("expected 3 native configOptions without synthetic mode injection, got %d: %#v", len(opts), opts)
		}
		for _, item := range opts {
			if item.(map[string]any)["id"] == "mode" {
				t.Fatalf("unexpected synthetic mode configOption injected for native worker: %#v", opts)
			}
		}

		// session/set_mode passes straight through to the native worker.
		acpWriteJSONLine(t, h.clientWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "session/set_mode",
			"params":  map[string]any{"sessionId": "sess-native", "modeId": acpModeYOLO},
		})
		setModeReq := acpReadJSONLine(t, h.agentRead)
		if setModeReq["method"] != "session/set_mode" || setModeReq["params"].(map[string]any)["modeId"] != acpModeYOLO {
			t.Fatalf("expected native session/set_mode passthrough, got %#v", setModeReq)
		}
		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"result":  map[string]any{},
		})
		setModeResp := acpReadJSONLine(t, h.clientRead)
		if int(setModeResp["id"].(float64)) != 2 || setModeResp["error"] != nil {
			t.Fatalf("unexpected set_mode response: %#v", setModeResp)
		}

		// Even in bypassPermissions mode, a native worker's session/request_permission
		// must pass straight through to the client with zero proxy auto-approval!
		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      50,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": "sess-native",
				"toolCall":  map[string]any{"kind": "execute", "title": "Run rm -rf /tmp/test"},
				"options": []map[string]any{
					{"optionId": "allow_once_id", "kind": "allow_once"},
					{"optionId": "reject_once_id", "kind": "reject_once"},
				},
			},
		})
		permFwd := acpReadJSONLine(t, h.clientRead)
		if permFwd["method"] != "session/request_permission" || int(permFwd["id"].(float64)) != 50 {
			t.Fatalf("expected native session/request_permission forwarded to client, got %#v", permFwd)
		}

		// Errors from native session/set_mode must pass through untouched (not swallowed).
		acpWriteJSONLine(t, h.clientWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "session/set_mode",
			"params":  map[string]any{"sessionId": "sess-native", "modeId": "unknownMode"},
		})
		_ = acpReadJSONLine(t, h.agentRead)
		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"error":   map[string]any{"code": -32602, "message": "unsupported mode"},
		})
		errResp := acpReadJSONLine(t, h.clientRead)
		if errResp["error"] == nil {
			t.Fatalf("expected native session/set_mode error to pass through, got %#v", errResp)
		}

		// Native config_option_update must not inject synthetic mode option.
		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params": map[string]any{
				"sessionId": "sess-native",
				"update": map[string]any{
					"sessionUpdate": "config_option_update",
					"configOptions": []map[string]any{
						{"id": "provider", "currentValue": "prov-a"},
						{"id": "model", "currentValue": "m2"},
					},
				},
			},
		})
		upd := acpReadJSONLine(t, h.clientRead)
		updOpts := upd["params"].(map[string]any)["update"].(map[string]any)["configOptions"].([]any)
		if len(updOpts) != 2 {
			t.Fatalf("expected 2 native configOptions in update without synthetic mode, got %#v", updOpts)
		}
	})

	t.Run("initial_non_default_mode_activates_native_worker", func(t *testing.T) {
		h := newACPTestHarness(t, acpModeYOLO)

		acpWriteJSONLine(t, h.clientWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "session/new",
			"params":  map[string]any{"cwd": "/tmp"},
		})
		_ = acpReadJSONLine(t, h.agentRead)

		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result": map[string]any{
				"sessionId": "sess-native-yolo",
				"modes":     nativeFourModesPayload(acpModeDefault),
				"configOptions": []map[string]any{
					{"id": "model", "currentValue": "m1"},
				},
			},
		})

		// Proxy activates bypassPermissions natively on the worker.
		internalSetMode := acpReadJSONLine(t, h.agentRead)
		if internalSetMode["method"] != "session/set_mode" || internalSetMode["params"].(map[string]any)["modeId"] != acpModeYOLO {
			t.Fatalf("expected internal session/set_mode(%q), got %#v", acpModeYOLO, internalSetMode)
		}
		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      internalSetMode["id"],
			"result":  map[string]any{},
		})

		resp := acpReadJSONLine(t, h.clientRead)
		result := resp["result"].(map[string]any)
		if result["modes"].(map[string]any)["currentModeId"] != acpModeYOLO {
			t.Fatalf("expected currentModeId=%q, got %#v", acpModeYOLO, result["modes"])
		}
		opts := result["configOptions"].([]any)
		if len(opts) != 1 || opts[0].(map[string]any)["id"] != "model" {
			t.Fatalf("expected no synthetic mode configOption, got %#v", opts)
		}

		// Permission prompt still passes through natively (worker owns enforcement).
		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      61,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": "sess-native-yolo",
				"toolCall":  map[string]any{"kind": "execute", "title": "Run command"},
				"options":   []map[string]any{{"optionId": "allow_once", "kind": "allow_once"}},
			},
		})
		fwd := acpReadJSONLine(t, h.clientRead)
		if fwd["method"] != "session/request_permission" || int(fwd["id"].(float64)) != 61 {
			t.Fatalf("expected native permission passthrough, got %#v", fwd)
		}
	})

	t.Run("session_load_preserves_native_mode_without_spurious_set_mode", func(t *testing.T) {
		h := newACPTestHarness(t, acpModeDefault)

		acpWriteJSONLine(t, h.clientWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "session/load",
			"params":  map[string]any{"sessionId": "sess-loaded", "cwd": "/tmp"},
		})
		_ = acpReadJSONLine(t, h.agentRead)

		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result": map[string]any{
				"sessionId": "sess-loaded",
				"modes":     nativeFourModesPayload(acpModePlan),
				"configOptions": []map[string]any{
					{"id": "model", "currentValue": "m1"},
				},
			},
		})

		resp := acpReadJSONLine(t, h.clientRead)
		result := resp["result"].(map[string]any)
		if result["modes"].(map[string]any)["currentModeId"] != acpModePlan {
			t.Fatalf("expected persisted native mode %q preserved, got %#v", acpModePlan, result["modes"])
		}
		if len(result["configOptions"].([]any)) != 1 {
			t.Fatalf("expected no synthetic mode configOption on native session/load, got %#v", result["configOptions"])
		}
	})

	t.Run("legacy_worker_fallback_shim_preserved", func(t *testing.T) {
		h := newACPTestHarness(t, acpModeDefault)

		acpWriteJSONLine(t, h.clientWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "session/new",
			"params":  map[string]any{"cwd": "/tmp"},
		})
		_ = acpReadJSONLine(t, h.agentRead)

		// Legacy worker only advertises default + plan (missing auto and bypassPermissions).
		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result": map[string]any{
				"sessionId": "sess-legacy",
				"modes": map[string]any{
					"currentModeId": "default",
					"availableModes": []map[string]any{
						{"id": "default", "name": "Default"},
						{"id": "plan", "name": "Plan"},
					},
				},
				"configOptions": []map[string]any{
					{"id": "model", "currentValue": "m1"},
				},
			},
		})

		resp := acpReadJSONLine(t, h.clientRead)
		result := resp["result"].(map[string]any)
		if len(result["modes"].(map[string]any)["availableModes"].([]any)) != 4 {
			t.Fatalf("expected legacy fallback to merge 4 modes, got %#v", result["modes"])
		}
		opts := result["configOptions"].([]any)
		if len(opts) != 2 || opts[0].(map[string]any)["id"] != "mode" {
			t.Fatalf("expected legacy fallback to inject synthetic mode option, got %#v", opts)
		}

		// Legacy set_mode("auto") rejected by worker -> shim synthesizes ok + current_mode_update
		// and auto-approves edit permissions.
		acpWriteJSONLine(t, h.clientWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "session/set_mode",
			"params":  map[string]any{"sessionId": "sess-legacy", "modeId": acpModeAuto},
		})
		_ = acpReadJSONLine(t, h.agentRead)
		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"error":   map[string]any{"code": -32602, "message": "unknown mode auto"},
		})
		synthResp := acpReadJSONLine(t, h.clientRead)
		if synthResp["error"] != nil {
			t.Fatalf("expected legacy shim to synthesize ok response, got %#v", synthResp)
		}
		modeNotif := acpReadJSONLine(t, h.clientRead)
		if modeNotif["method"] != "session/update" {
			t.Fatalf("expected synthesized current_mode_update, got %#v", modeNotif)
		}

		acpWriteJSONLine(t, h.agentWrite, map[string]any{
			"jsonrpc": "2.0",
			"id":      70,
			"method":  "session/request_permission",
			"params": map[string]any{
				"sessionId": "sess-legacy",
				"toolCall":  map[string]any{"kind": "edit", "title": "Edit foo.go"},
				"options":   []map[string]any{{"optionId": "allow_edit", "kind": "allow_once"}},
			},
		})
		autoReply := acpReadJSONLine(t, h.agentRead)
		if int(autoReply["id"].(float64)) != 70 {
			t.Fatalf("expected legacy shim to auto-approve edit, got %#v", autoReply)
		}
	})
}

func TestACPProxyTracksNativeProviderConfigOptionSwitch(t *testing.T) {
	h := newACPTestHarnessWithConfig(t, acpModeDefault, func(p *acpProxy) {
		p.currentWorker().setProviderName("prov-a")
	})

	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "session/new",
		"params":  map[string]any{"cwd": "/tmp"},
	})
	_ = acpReadJSONLine(t, h.agentRead)
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"sessionId": "sess-prov",
			"modes":     nativeFourModesPayload(acpModeDefault),
			"configOptions": []map[string]any{
				{"id": "provider", "name": "Provider", "type": "select", "currentValue": "prov-a"},
				{"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "m1"},
			},
		},
	})
	_ = acpReadJSONLine(t, h.clientRead)

	if got := h.proxy.statusSnapshot().Provider; got != "prov-a" {
		t.Fatalf("initial statusSnapshot().Provider = %q, want prov-a", got)
	}

	// Switch provider via native session/set_config_option(configId: "provider").
	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/set_config_option",
		"params": map[string]any{
			"sessionId": "sess-prov",
			"configId":  "provider",
			"value":     "prov-b",
		},
	})
	fwdReq := acpReadJSONLine(t, h.agentRead)
	if fwdReq["method"] != "session/set_config_option" || fwdReq["params"].(map[string]any)["configId"] != "provider" {
		t.Fatalf("expected session/set_config_option(provider) forwarded straight through, got %#v", fwdReq)
	}
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"result": map[string]any{
			"configOptions": []map[string]any{
				{"id": "provider", "name": "Provider", "type": "select", "currentValue": "prov-b"},
				{"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "m2"},
			},
		},
	})
	resp := acpReadJSONLine(t, h.clientRead)
	opts := resp["result"].(map[string]any)["configOptions"].([]any)
	if len(opts) != 2 {
		t.Fatalf("expected 2 native configOptions untouched, got %#v", opts)
	}
	if got := h.proxy.statusSnapshot().Provider; got != "prov-b" {
		t.Fatalf("after provider switch statusSnapshot().Provider = %q, want prov-b", got)
	}

	// Failed switch must not corrupt tracked provider.
	acpWriteJSONLine(t, h.clientWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "session/set_config_option",
		"params": map[string]any{
			"sessionId": "sess-prov",
			"configId":  "provider",
			"value":     "nonexistent",
		},
	})
	_ = acpReadJSONLine(t, h.agentRead)
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"error":   map[string]any{"code": -32602, "message": "provider not found"},
	})
	_ = acpReadJSONLine(t, h.clientRead)
	if got := h.proxy.statusSnapshot().Provider; got != "prov-b" {
		t.Fatalf("failed switch changed Provider to %q, want prov-b", got)
	}

	// Worker-initiated config_option_update also updates tracked provider.
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": "sess-prov",
			"update": map[string]any{
				"sessionUpdate": "config_option_update",
				"configOptions": []map[string]any{
					{"id": "provider", "currentValue": "prov-c"},
					{"id": "model", "currentValue": "m3"},
				},
			},
		},
	})
	_ = acpReadJSONLine(t, h.clientRead)
	if got := h.proxy.statusSnapshot().Provider; got != "prov-c" {
		t.Fatalf("after config_option_update Provider = %q, want prov-c", got)
	}
}
