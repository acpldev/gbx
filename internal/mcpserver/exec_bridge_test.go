package mcpserver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/mcpbridge"
	"github.com/acpldev/gbx/internal/mcpserver"
	"github.com/acpldev/gbx/internal/webui"
)

func TestRunCommandForwardsToGbxServe(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo)
	subDir := filepath.Join(repo, "pkg")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wtStore := t.TempDir()

	serveSrv, err := webui.New(webui.Config{
		Workspaces:     []string{repo},
		LockWorkspaces: true,
		StoreRoot:      wtStore,
		MCPWorktreeDir: wtStore,
		Token:          "exec-bridge-tok",
	})
	if err != nil {
		t.Fatalf("webui.New: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = serveSrv.Close(ctx)
	})

	ts := httptest.NewServer(serveSrv.Handler())
	t.Cleanup(ts.Close)

	// 1. Plain provider-free mcp-server with explicit --serve-url + --serve-token.
	httpHost := startTestServer(t, mcpserver.Config{
		Workspaces:       []string{repo},
		WorktreeDir:      wtStore,
		ServeURL:         ts.URL,
		ServeToken:       "exec-bridge-tok",
		ProgressInterval: 60 * time.Millisecond,
	}, nil)
	httpHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	httpHost.notify("notifications/initialized", nil)

	// Direct run_command forwards via gbx_serve and honors relative cwd.
	cmdStr := "pwd && echo from-serve-exec"
	if runtime.GOOS == "windows" {
		cmdStr = "cd && echo from-serve-exec"
	}
	out, isErr := httpHost.callTool("run_command", map[string]any{
		"command": cmdStr,
		"cwd":     "pkg",
	})
	if isErr {
		t.Fatalf("forwarded run_command failed: %s", out)
	}
	var decoded mcpbridge.ExecResult
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("decode run_command: %v\n%s", err, out)
	}
	if decoded.ExitCode != 0 || decoded.ExecutionBackend != mcpbridge.BackendServe || !strings.Contains(decoded.Stdout, "from-serve-exec") || !strings.Contains(decoded.Stdout, "pkg") {
		t.Fatalf("unexpected forwarded run_command result: %+v", decoded)
	}

	// run_batch with worktree_create + run_command executes in the isolated worktree via gbx_serve!
	batchOut, batchErr := httpHost.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "worktree_create", "args_json": `{"name":"exec-wt"}`},
			{"tool": "run_command", "args_json": `{"worktree":"exec-wt","command":"echo wt-serve-exec"}`},
		},
	})
	if batchErr {
		t.Fatalf("forwarded run_batch failed: %s", batchOut)
	}
	if !strings.Contains(batchOut, "wt-serve-exec") || !strings.Contains(batchOut, mcpbridge.BackendServe) {
		t.Fatalf("expected run_batch worktree run_command to execute via gbx_serve, got:\n%s", batchOut)
	}

	// Progress heartbeats fire during slow forwarded run_command.
	if runtime.GOOS != "windows" {
		prevNotes := len(httpHost.notesFor("notifications/progress"))
		resp := httpHost.call("tools/call", map[string]any{
			"name":      "run_command",
			"arguments": map[string]any{"command": "sleep 0.25 && echo hb-ok"},
			"_meta":     map[string]any{"progressToken": "exec-hb-1"},
		})
		if resp.Error != nil {
			t.Fatalf("progress run_command error: %+v", resp.Error)
		}
		foundProgress := false
		allNotes := httpHost.notesFor("notifications/progress")
		for _, n := range allNotes[prevNotes:] {
			if strings.Contains(string(n.Params), "gbx_serve") {
				foundProgress = true
				break
			}
		}
		if !foundProgress {
			t.Fatalf("expected notifications/progress heartbeat during forwarded run_command, notes=%+v", allNotes[prevNotes:])
		}
	}

	// 2. Explicit unreachable --serve-url must fail closed (never silently run locally in sandbox).
	badHost := startTestServer(t, mcpserver.Config{
		Workspaces: []string{repo},
		ServeURL:   "http://127.0.0.1:1",
		ServeToken: "nope",
	}, nil)
	badHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	badHost.notify("notifications/initialized", nil)
	badOut, badIsErr := badHost.callTool("run_command", map[string]any{"command": "echo should-fail"})
	if !badIsErr || !strings.Contains(badOut, "unreachable") {
		t.Fatalf("expected fail-closed error for unreachable explicit --serve-url, got isErr=%v out=%s", badIsErr, badOut)
	}

	// 3. Default configuration (no --serve-url / --serve-socket) executes strictly locally.
	localHost := startTestServer(t, mcpserver.Config{
		Workspaces: []string{repo},
	}, nil)
	localHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	localHost.notify("notifications/initialized", nil)
	localOut, localIsErr := localHost.callTool("run_command", map[string]any{"command": "echo local-only"})
	if localIsErr {
		t.Fatalf("local run_command failed: %s", localOut)
	}
	var localDecoded mcpbridge.ExecResult
	if err := json.Unmarshal([]byte(localOut), &localDecoded); err != nil {
		t.Fatal(err)
	}
	if localDecoded.ExecutionBackend != mcpbridge.BackendLocal || !strings.Contains(localDecoded.Stdout, "local-only") {
		t.Fatalf("expected local execution backend, got %+v", localDecoded)
	}

	// 4. Explicit --serve-socket forwards to an explicit `gbx serve --socket` listener.
	if runtime.GOOS == "windows" {
		return
	}
	shortDir, err := os.MkdirTemp("", "gbx-exec-sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortDir) })
	sockServeSrv, err := webui.New(webui.Config{
		Workspaces:     []string{repo},
		LockWorkspaces: true,
		StoreRoot:      wtStore,
		MCPWorktreeDir: wtStore,
	})
	if err != nil {
		t.Fatalf("webui.New socket: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = sockServeSrv.Close(ctx)
	})
	sockPath := filepath.Join(shortDir, "gbx.sock")
	listener, err := webui.ListenUnix(sockPath)
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	bridgeHTTP := &http.Server{Handler: sockServeSrv.Handler()}
	go func() { _ = bridgeHTTP.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = bridgeHTTP.Shutdown(ctx)
	})

	sockHost := startTestServer(t, mcpserver.Config{
		Workspaces:  []string{repo},
		ServeSocket: sockPath,
	}, nil)
	sockHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	sockHost.notify("notifications/initialized", nil)

	sockOut, sockIsErr := sockHost.callTool("run_command", map[string]any{"command": "echo explicit-unix-exec"})
	if sockIsErr {
		t.Fatalf("explicit --serve-socket run_command failed: %s", sockOut)
	}
	var sockDecoded mcpbridge.ExecResult
	if err := json.Unmarshal([]byte(sockOut), &sockDecoded); err != nil {
		t.Fatal(err)
	}
	if sockDecoded.ExecutionBackend != mcpbridge.BackendServe || !strings.Contains(sockDecoded.Stdout, "explicit-unix-exec") {
		t.Fatalf("expected explicit --serve-socket gbx_serve execution backend, got %+v", sockDecoded)
	}
}

type bridgeFakeCUA struct {
	calls int
}

func (f *bridgeFakeCUA) Call(_ context.Context, op string, params map[string]any) (json.RawMessage, error) {
	f.calls++
	switch op {
	case "list_windows":
		return json.RawMessage(`{"accessibility":true,"screen_recording":true,"windows":[{"window_id":202,"pid":777,"app":"Google Chrome","bundle_name":"Google Chrome","bundle_id":"com.google.Chrome","title":"QA Page","frontmost":true,"is_on_screen":true,"layer":0,"display_scale":2,"bounds":{"x":0,"y":0,"width":1280,"height":800}}]}`), nil
	case "inspect":
		return json.RawMessage(`{"snapshot":1,"window":{"window_id":202,"app":"Google Chrome","bundle_id":"com.google.Chrome","bounds":{"x":0,"y":0,"width":1280,"height":800}},"web_url":"http://127.0.0.1:5173/dashboard","web_title":"QA Page","node_count":1,"nodes":[{"ref":"s1:e1","role":"AXButton","description":"Save","actions":["AXPress"],"box":[40,60,90,32]}]}`), nil
	case "screenshot":
		return json.RawMessage(`{"window":{"window_id":202,"app":"Google Chrome","bundle_id":"com.google.Chrome","bounds":{"x":0,"y":0,"width":1280,"height":800}},"mime_type":"image/png","image_base64":"aW1nZGF0YQ==","width":1280,"height":800,"scale_x":1,"scale_y":1}`), nil
	case "act":
		return json.RawMessage(`{"action":"press","method":"ax_press","background":true,"ref":"s1:e1"}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (f *bridgeFakeCUA) Close() error { return nil }

type bridgeFakeBrowser struct {
	calls int
}

func (f *bridgeFakeBrowser) ReadPage(_ context.Context, req mcpserver.BrowserReadPageRequest) (mcpserver.BrowserReadPageResult, error) {
	f.calls++
	return mcpserver.BrowserReadPageResult{
		Browser: "Google Chrome",
		Title:   "QA Page",
		URL:     "http://127.0.0.1:5173/dashboard",
		Format:  "markdown",
		Content: "# Dashboard\nAll checks green",
	}, nil
}

func TestComputerUseAndBrowserToolsForwardToGbxServeWithoutLLM(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo)

	fakeCUA := &bridgeFakeCUA{}
	fakeBrowser := &bridgeFakeBrowser{}
	serveSrv, err := webui.New(webui.Config{
		Workspaces:            []string{repo},
		StoreRoot:             t.TempDir(),
		Token:                 "cua-bridge-tok",
		ComputerUse:           true,
		MCPCUABackend:         fakeCUA,
		MCPBrowserPageBackend: fakeBrowser,
	})
	if err != nil {
		t.Fatalf("webui.New: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = serveSrv.Close(ctx)
	})

	ts := httptest.NewServer(serveSrv.Handler())
	t.Cleanup(ts.Close)

	// Plain provider-free mcp-server with --enable-computer-use + --serve-url.
	host := startTestServer(t, mcpserver.Config{
		Workspaces:           []string{repo},
		EnableComputerUse:    true,
		EnableComputerUseSet: true,
		ServeURL:             ts.URL,
		ServeToken:           "cua-bridge-tok",
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	host.notify("notifications/initialized", nil)

	// 1. Direct browser_read_page forwards to gbx serve.
	pageOut, isErr := host.callTool("browser_read_page", map[string]any{"browser": "Google Chrome", "format": "markdown"})
	if isErr || !strings.Contains(pageOut, "All checks green") {
		t.Fatalf("forwarded browser_read_page failed: isErr=%v out=%s", isErr, pageOut)
	}
	if fakeBrowser.calls != 1 {
		t.Fatalf("expected fakeBrowser on gbx serve to be called once, got %d", fakeBrowser.calls)
	}

	// 2. read_batch combining ui_inspect + ui_screenshot forwards both AND bubbles PNG image content blocks!
	resp := host.call("tools/call", map[string]any{
		"name": "read_batch",
		"arguments": map[string]any{
			"steps": []map[string]any{
				{"tool": "ui_inspect", "args_json": `{"app":"Google Chrome","web_only":true}`},
				{"tool": "ui_screenshot", "args_json": `{"window_id":202}`},
			},
		},
	})
	if resp.Error != nil {
		t.Fatalf("forwarded read_batch error: %+v", resp.Error)
	}
	rawResult := string(resp.Result)
	if !strings.Contains(rawResult, `"type":"image"`) || !strings.Contains(rawResult, "aW1nZGF0YQ==") || !strings.Contains(rawResult, "http://127.0.0.1:5173/dashboard") {
		t.Fatalf("expected forwarded read_batch to bubble image block and web_url, got: %s", rawResult)
	}

	// 3. run_batch calling ui_act with s1:e1 from the previous forwarded ui_inspect shares state cleanly!
	actOut, actErr := host.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "ui_act", "args_json": `{"window_id":202,"ref":"s1:e1","action":"press"}`},
		},
	})
	if actErr || !strings.Contains(actOut, "ax_press") || !strings.Contains(actOut, `"ok": true`) {
		t.Fatalf("forwarded run_batch ui_act failed: isErr=%v out=%s", actErr, actOut)
	}
	if fakeCUA.calls < 3 {
		t.Fatalf("expected >=3 forwarded CUA calls on gbx serve, got %d", fakeCUA.calls)
	}
}
