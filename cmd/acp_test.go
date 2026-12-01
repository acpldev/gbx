package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

type acpTestHarness struct {
	clientWrite io.WriteCloser
	clientRead  *bufio.Reader
	agentRead   *bufio.Reader
	agentWrite  io.WriteCloser
	done        chan error
	cancel      context.CancelFunc
}

func newACPTestHarness(t *testing.T, defaultMode string) *acpTestHarness {
	t.Helper()
	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()
	agentInR, agentInW := io.Pipe()
	agentOutR, agentOutW := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	proxy := newACPProxy(clientInR, clientOutW, agentInW, agentOutR, defaultMode)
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
	for _, want := range []string{"--mode", "--provider", "--model", "--effort", "--no-leader"} {
		if !contains(out, want) {
			t.Fatalf("expected acp --help to contain %q, got:\n%s", want, out)
		}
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
	if meta["yoloMode"] != true {
		t.Fatalf("expected _meta.yoloMode=true, got %#v", meta)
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

	// Interactive AskUserQuestion is still forwarded to client even in YOLO mode.
	acpWriteJSONLine(t, h.agentWrite, map[string]any{
		"jsonrpc": "2.0",
		"id":      100,
		"method":  "session/request_permission",
		"params": map[string]any{
			"sessionId": "sess-yolo",
			"toolCall":  map[string]any{"kind": "other", "title": "AskUserQuestion"},
			"options":   []map[string]any{{"optionId": "allow_once_id", "kind": "allow_once"}},
		},
	})
	forwarded := acpReadJSONLine(t, h.clientRead)
	if forwarded["method"] != "session/request_permission" || forwarded["id"].(float64) != 100 {
		t.Fatalf("expected AskUserQuestion to be forwarded to client, got %#v", forwarded)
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

	// Edit tool is auto-approved in Auto Edit mode.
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
