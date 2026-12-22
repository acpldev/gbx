package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/acpldev/gbx/internal/mcpserver"
)

type fakeCUABackend struct {
	mu         sync.Mutex
	calls      []string
	lastParams map[string]any
	windows    []map[string]any
	closed     bool
}

func (f *fakeCUABackend) Call(_ context.Context, op string, params map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, op)
	f.lastParams = params
	wins := f.windows
	f.mu.Unlock()

	switch op {
	case "list_windows":
		b, _ := json.Marshal(map[string]any{
			"accessibility":    true,
			"screen_recording": true,
			"windows":          wins,
		})
		return b, nil
	case "inspect":
		scope, _ := params["scope"].(string)
		if scope == "dock" {
			b, _ := json.Marshal(map[string]any{
				"snapshot":   7,
				"scope":      "dock",
				"node_count": 3,
				"truncated":  false,
				"nodes": []map[string]any{
					{"ref": "e1", "role": "AXDockItem", "title": "Calculator", "app": "Calculator", "bundle_id": "com.apple.calculator", "depth": 0},
					{"ref": "e2", "role": "AXDockItem", "title": "Keychain Access", "app": "Keychain Access", "bundle_id": "com.apple.keychainaccess", "depth": 0},
					{"ref": "e3", "role": "AXDockItem", "title": "Safari", "app": "Safari", "bundle_id": "com.apple.Safari", "depth": 0},
				},
			})
			return b, nil
		}
		if scope == "menubar" {
			b, _ := json.Marshal(map[string]any{
				"snapshot":   8,
				"scope":      "menubar",
				"node_count": 3,
				"truncated":  false,
				"nodes": []map[string]any{
					{"ref": "e1", "role": "AXMenuBarItem", "title": "Calc", "app": "Calculator", "bundle_id": "com.apple.calculator", "depth": 0},
					{"ref": "e2", "role": "AXMenuBarItem", "title": "Auth", "app": "SecurityAgent", "bundle_id": "com.apple.securityagent", "depth": 0},
					{"ref": "e3", "role": "AXMenuBarItem", "title": "Browser", "app": "Safari", "bundle_id": "com.apple.Safari", "depth": 0},
				},
			})
			return b, nil
		}
		b, _ := json.Marshal(map[string]any{
			"snapshot":   1,
			"node_count": 2,
			"truncated":  false,
			"window":     wins[0],
			"nodes": []map[string]any{
				{"ref": "e1", "role": "AXButton", "title": "7", "enabled": true, "focused": false, "actions": []string{"AXPress"}, "depth": 2},
				{"ref": "e2", "role": "AXSecureTextField", "title": "Password", "value": "[REDACTED]", "enabled": true, "focused": false, "secure": true, "depth": 2},
			},
		})
		return b, nil
	case "screenshot":
		b, _ := json.Marshal(map[string]any{
			"full_screen":  false,
			"image_width":  640,
			"image_height": 480,
			"scale_x":      0.5,
			"scale_y":      0.5,
			"mime_type":    "image/png",
			"bytes":        12,
			"image_base64": "iVBORw0KGgo=",
		})
		return b, nil
	case "act":
		res := map[string]any{
			"action": params["action"],
			"method": "ax_press",
			"ref":    params["ref"],
		}
		if sa, _ := params["screenshot_after"].(bool); sa {
			res["screenshot"] = map[string]any{
				"image_width":  640,
				"image_height": 480,
				"scale_x":      0.5,
				"scale_y":      0.5,
				"mime_type":    "image/png",
				"bytes":        12,
				"image_base64": "iVBORw0KGgo=",
			}
		}
		b, _ := json.Marshal(res)
		return b, nil
	default:
		return nil, fmt.Errorf("unexpected op %s", op)
	}
}

func (f *fakeCUABackend) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func TestComputerUseDisabledByDefaultAndOptInWithAllowlist(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo)

	// 1. Default server must NOT expose any ui_* tools.
	defaultHost := startTestServer(t, mcpserver.Config{Workspaces: []string{repo}}, nil)
	defaultHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})
	defaultTools := string(defaultHost.call("tools/list", nil).Result)
	for _, name := range []string{"ui_list_windows", "ui_inspect", "ui_screenshot", "ui_act", "browser_read_page"} {
		if strings.Contains(defaultTools, `"`+name+`"`) {
			t.Fatalf("computer use tool %s must not be registered by default", name)
		}
	}

	// 2. Opt-in server with --allow-app Calculator enforces allowlist and sensitive-app blocklist.
	backend := &fakeCUABackend{
		windows: []map[string]any{
			{"window_id": 101, "pid": 11, "app": "Calculator", "bundle_id": "com.apple.calculator", "title": "Calculator", "frontmost": true, "is_on_screen": true, "layer": 0, "display_scale": 2.0},
			{"window_id": 202, "pid": 22, "app": "Safari", "bundle_id": "com.apple.Safari", "title": "Browser", "frontmost": false, "is_on_screen": true, "layer": 0, "display_scale": 2.0},
			{"window_id": 303, "pid": 33, "app": "SecurityAgent", "bundle_id": "com.apple.SecurityAgent", "title": "Auth", "frontmost": false, "is_on_screen": true, "layer": 0, "display_scale": 2.0},
		},
	}

	host := startTestServer(t, mcpserver.Config{
		Workspaces:        []string{repo},
		EnableComputerUse: true,
		AllowedApps:       []string{"Calculator"},
		CUABackend:        backend,
	}, nil)
	initResp := host.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})
	if !strings.Contains(string(initResp.Result), "ui_list_windows") {
		t.Fatalf("expected CUA instructions in initialize result: %s", initResp.Result)
	}
	host.notify("notifications/initialized", nil)

	// Verify readOnlyHint annotations on CUA tools.
	toolsResp := host.call("tools/list", nil)
	var listed struct {
		Tools []struct {
			Name        string `json:"name"`
			Annotations struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(toolsResp.Result, &listed); err != nil {
		t.Fatal(err)
	}
	roMap := map[string]bool{}
	for _, tool := range listed.Tools {
		roMap[tool.Name] = tool.Annotations.ReadOnlyHint
	}
	for _, ro := range []string{"ui_list_windows", "ui_inspect", "ui_screenshot", "browser_read_page"} {
		if !roMap[ro] {
			t.Fatalf("expected %s to have readOnlyHint=true", ro)
		}
	}
	if roMap["ui_act"] {
		t.Fatal("ui_act must have readOnlyHint=false")
	}

	// ui_list_windows filters out Safari (not in --allow-app) and SecurityAgent (blocked).
	listOut, isErr := host.callTool("ui_list_windows", nil)
	if isErr || !strings.Contains(listOut, "Calculator") || strings.Contains(listOut, "Safari") || strings.Contains(listOut, "SecurityAgent") {
		t.Fatalf("unexpected filtered ui_list_windows output: isErr=%v out=%s", isErr, listOut)
	}

	// Inspecting a disallowed app or sensitive system app must fail.
	if out, errFlag := host.callTool("ui_inspect", map[string]any{"window_id": 202}); !errFlag || !strings.Contains(out, "--allow-app") {
		t.Fatalf("expected --allow-app denial for Safari, got isErr=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_inspect", map[string]any{"window_id": 303}); !errFlag || !strings.Contains(out, "sensitive system application") {
		t.Fatalf("expected sensitive app block for SecurityAgent, got isErr=%v out=%s", errFlag, out)
	}

	// Full-screen capture is rejected when --allow-app restricts target apps.
	if out, errFlag := host.callTool("ui_screenshot", map[string]any{"full_screen": true}); !errFlag || !strings.Contains(out, "--allow-app") {
		t.Fatalf("expected full_screen denial under --allow-app, got isErr=%v out=%s", errFlag, out)
	}

	// ui_screenshot returns BOTH JSON text block (without base64 blob) and MCP image block.
	shotResp := host.call("tools/call", map[string]any{
		"name":      "ui_screenshot",
		"arguments": map[string]any{"window_id": 101},
	})
	if shotResp.Error != nil {
		t.Fatalf("ui_screenshot protocol error: %+v", shotResp.Error)
	}
	var shotResult struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		} `json:"content"`
		StructuredContent struct {
			ImageWidth int     `json:"image_width"`
			ScaleX     float64 `json:"scale_x"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(shotResp.Result, &shotResult); err != nil {
		t.Fatal(err)
	}
	if len(shotResult.Content) != 2 || shotResult.Content[0].Type != "text" || shotResult.Content[1].Type != "image" {
		t.Fatalf("expected [text, image] content blocks, got: %s", shotResp.Result)
	}
	if strings.Contains(shotResult.Content[0].Text, "iVBORw0KGgo=") {
		t.Fatalf("image_base64 must be stripped from text block: %s", shotResult.Content[0].Text)
	}
	if shotResult.Content[1].Data != "iVBORw0KGgo=" || shotResult.Content[1].MimeType != "image/png" {
		t.Fatalf("unexpected image block: %+v", shotResult.Content[1])
	}
	if shotResult.StructuredContent.ImageWidth != 640 || shotResult.StructuredContent.ScaleX != 0.5 {
		t.Fatalf("unexpected structuredContent: %+v", shotResult.StructuredContent)
	}

	// read_batch accepts ui_inspect + ui_screenshot (and bubbles image), while rejecting ui_act.
	rbResp := host.call("tools/call", map[string]any{
		"name": "read_batch",
		"arguments": map[string]any{
			"steps": []map[string]any{
				{"tool": "ui_inspect", "args_json": `{"window_id":101}`},
				{"tool": "ui_screenshot", "args_json": `{"window_id":101}`},
			},
		},
	})
	if rbResp.Error != nil || !strings.Contains(string(rbResp.Result), `"type":"image"`) || !strings.Contains(string(rbResp.Result), `"completed_steps":2`) {
		t.Fatalf("read_batch failed to bubble CUA screenshot image: %s", rbResp.Result)
	}
	if out, errFlag := host.callTool("read_batch", map[string]any{
		"steps": []map[string]any{{"tool": "ui_act", "args_json": `{"action":"press","ref":"e1"}`}},
	}); !errFlag {
		t.Fatalf("read_batch must reject ui_act, got %s", out)
	}

	// run_batch with ui_act + screenshot_after bubbles the post-action screenshot image.
	actResp := host.call("tools/call", map[string]any{
		"name": "run_batch",
		"arguments": map[string]any{
			"steps": []map[string]any{
				{"tool": "ui_act", "args_json": `{"action":"press","ref":"e1","screenshot_after":true}`},
			},
		},
	})
	if actResp.Error != nil || !strings.Contains(string(actResp.Result), `"type":"image"`) || !strings.Contains(string(actResp.Result), `"ax_press"`) {
		t.Fatalf("run_batch ui_act screenshot_after failed: %s", actResp.Result)
	}

	// PersistedConfig saves and loads computer_use and allowed_apps cleanly.
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")
	if _, saved, err := mcpserver.SavePersistedConfig(cfgPath, mcpserver.PersistedConfig{
		ComputerUse: true,
		AllowedApps: []string{"Calculator", "calculator", "Notes"},
	}, true); err != nil || !saved.ComputerUse || len(saved.AllowedApps) != 2 {
		t.Fatalf("SavePersistedConfig CUA failed: err=%v saved=%+v", err, saved)
	}
}

func TestComputerUseOnlyMode(t *testing.T) {
	cua := &fakeCUABackend{
		windows: []map[string]any{
			{"window_id": 101, "app": "Calculator", "bundle_name": "Calculator", "bundle_id": "com.apple.calculator", "title": "Calculator", "bounds": map[string]any{"x": 10, "y": 20, "width": 300, "height": 400}, "on_screen": true, "display_scale": 2},
		},
	}

	// Zero workspaces + LockWorkspaces=true must succeed when ComputerUseOnly=true.
	host := startTestServer(t, mcpserver.Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		AllowedApps:     []string{"Calculator"},
		CUABackend:      cua,
	}, nil)

	initResp := host.call("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "grok-build", "version": "1.0"},
	})
	if initResp.Error != nil {
		t.Fatalf("initialize error: %+v", initResp.Error)
	}
	if !strings.Contains(string(initResp.Result), "GBX computer-use server") {
		t.Fatalf("expected Computer Use-only instructions, got: %s", initResp.Result)
	}

	listResp := host.call("tools/list", map[string]any{})
	var listed struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Properties map[string]struct {
					Items *struct {
						Properties map[string]struct {
							Enum []string `json:"enum"`
						} `json:"properties"`
					} `json:"items"`
				} `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(listResp.Result, &listed); err != nil {
		t.Fatal(err)
	}

	wantTools := map[string]bool{
		"ui_list_windows":     true,
		"ui_inspect":          true,
		"ui_screenshot":       true,
		"ui_act":              true,
		"browser_read_page":   true,
		"mobile_list_devices": true,
		"mobile_inspect":      true,
		"mobile_screenshot":   true,
		"mobile_act":          true,
		"run_batch":           true,
		"read_batch":          true,
	}
	if len(listed.Tools) != len(wantTools) {
		var names []string
		for _, tool := range listed.Tools {
			names = append(names, tool.Name)
		}
		t.Fatalf("ComputerUseOnly tools = %v (want exactly %d CUA tools)", names, len(wantTools))
	}
	for _, tool := range listed.Tools {
		if !wantTools[tool.Name] {
			t.Fatalf("unexpected non-CUA tool exposed in ComputerUseOnly mode: %s", tool.Name)
		}
		if tool.Name == "run_batch" {
			if strings.Contains(tool.Description, "read_file") || strings.Contains(tool.Description, "run_command") {
				t.Fatalf("run_batch description leaked coding tools in ComputerUseOnly mode: %s", tool.Description)
			}
			enum := tool.InputSchema.Properties["steps"].Items.Properties["tool"].Enum
			for _, name := range enum {
				if !strings.HasPrefix(name, "ui_") && !strings.HasPrefix(name, "browser_") && !strings.HasPrefix(name, "mobile_") && name != "read_batch" {
					t.Fatalf("run_batch enum leaked non-CUA tool %q in ComputerUseOnly mode: %v", name, enum)
				}
			}
		}
		if tool.Name == "read_batch" {
			if strings.Contains(tool.Description, "read_file") || strings.Contains(tool.Description, "git_status") {
				t.Fatalf("read_batch description leaked coding tools in ComputerUseOnly mode: %s", tool.Description)
			}
			enum := tool.InputSchema.Properties["steps"].Items.Properties["tool"].Enum
			if len(enum) != 7 {
				t.Fatalf("read_batch enum = %v, want 7 read-only UI/browser/mobile tools", enum)
			}
			for _, name := range enum {
				switch name {
				case "ui_list_windows", "ui_inspect", "ui_screenshot", "browser_read_page", "mobile_list_devices", "mobile_inspect", "mobile_screenshot":
				default:
					t.Fatalf("read_batch enum unexpected tool %q: %v", name, enum)
				}
			}
		}
	}

	// Verify CUA calls still function with zero workspaces.
	out, errFlag := host.callTool("ui_list_windows", map[string]any{})
	if errFlag || !strings.Contains(out, `"Calculator"`) {
		t.Fatalf("ui_list_windows in ComputerUseOnly failed: err=%v out=%s", errFlag, out)
	}

	// Verify SavePersistedConfig persists computer_use_only cleanly.
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")
	if _, saved, err := mcpserver.SavePersistedConfig(cfgPath, mcpserver.PersistedConfig{
		ComputerUseOnly: true,
	}, true); err != nil || !saved.ComputerUseOnly {
		t.Fatalf("SavePersistedConfig ComputerUseOnly failed: err=%v saved=%+v", err, saved)
	}
}

type fakeMobileBackend struct {
	mu     sync.Mutex
	calls  []string
	closed bool
}

func (f *fakeMobileBackend) ListDevices(_ context.Context, _ mcpserver.MobileListRequest) (mcpserver.MobileListResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "list_devices")
	f.mu.Unlock()
	return mcpserver.MobileListResult{
		Capabilities: mcpserver.MobileCapabilities{ADBPath: "/usr/bin/adb", SimctlAvailable: true},
		Devices: []mcpserver.MobileDevice{
			{DeviceID: "emulator-5554", Platform: "android", Kind: "emulator", Name: "Pixel 9", State: "connected", Backend: "adb"},
			{DeviceID: "SIM-18", Platform: "ios", Kind: "simulator", Name: "iPhone 18 Pro Max", OSVersion: "iOS 27.0", State: "booted", Backend: "simctl+devicehub"},
		},
	}, nil
}

func (f *fakeMobileBackend) Inspect(_ context.Context, req mcpserver.MobileInspectRequest) (mcpserver.MobileInspectResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "inspect:"+req.DeviceID)
	f.mu.Unlock()
	return mcpserver.MobileInspectResult{
		Snapshot: 1, DeviceID: req.DeviceID, Platform: "ios", Backend: "simctl+devicehub",
		DeviceWidth: 1320, DeviceHeight: 2868, NodeCount: 1,
		Nodes: []mcpserver.MobileNode{{Ref: "e1", Role: "Button", Text: "Connect", Clickable: true, Box: [4]float64{100, 500, 400, 100}}},
	}, nil
}

func (f *fakeMobileBackend) Screenshot(_ context.Context, req mcpserver.MobileScreenshotRequest) (mcpserver.MobileScreenshotResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "screenshot:"+req.DeviceID)
	f.mu.Unlock()
	return mcpserver.MobileScreenshotResult{
		DeviceID: req.DeviceID, Platform: "ios", Backend: "simctl",
		DeviceWidth: 1320, DeviceHeight: 2868, ImageWidth: 589, ImageHeight: 1280,
		ScaleX: 2.2411, ScaleY: 2.2406, MimeType: "image/png", Bytes: 12, ImageBase64: "iVBORw0KGgo=",
	}, nil
}

func (f *fakeMobileBackend) Act(_ context.Context, req mcpserver.MobileActRequest) (mcpserver.MobileActResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "act:"+req.Action)
	f.mu.Unlock()
	res := mcpserver.MobileActResult{
		Action: req.Action, DeviceID: req.DeviceID, Platform: "ios", Backend: "simctl+devicehub", Method: "ios_ax_press",
	}
	if req.ScreenshotAfter {
		res.Screenshot = &mcpserver.MobileScreenshotResult{
			DeviceID: req.DeviceID, Platform: "ios", Backend: "simctl",
			DeviceWidth: 1320, DeviceHeight: 2868, ImageWidth: 589, ImageHeight: 1280,
			ScaleX: 2.2411, ScaleY: 2.2406, MimeType: "image/png", Bytes: 12, ImageBase64: "iVBORw0KGgo=",
		}
	}
	return res, nil
}

func (f *fakeMobileBackend) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func TestMobileToolsMCPProtocolAndBatch(t *testing.T) {
	mob := &fakeMobileBackend{}
	host := startTestServer(t, mcpserver.Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      &fakeCUABackend{},
		MobileBackend:   mob,
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})

	out, errFlag := host.callTool("mobile_list_devices", map[string]any{"platform": "all"})
	if errFlag || !strings.Contains(out, `"emulator-5554"`) || !strings.Contains(out, `"iPhone 18 Pro Max"`) {
		t.Fatalf("mobile_list_devices failed: err=%v out=%s", errFlag, out)
	}

	shotResp := host.call("tools/call", map[string]any{
		"name":      "mobile_screenshot",
		"arguments": map[string]any{"device_id": "SIM-18"},
	})
	if shotResp.Error != nil {
		t.Fatalf("mobile_screenshot RPC error: %+v", shotResp.Error)
	}
	var shotParsed struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		} `json:"content"`
		StructuredContent struct {
			DeviceWidth int `json:"device_width"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(shotResp.Result, &shotParsed); err != nil {
		t.Fatal(err)
	}
	if len(shotParsed.Content) != 2 || shotParsed.Content[0].Type != "text" || shotParsed.Content[1].Type != "image" {
		t.Fatalf("expected [text, image] content blocks, got: %s", shotResp.Result)
	}
	if strings.Contains(shotParsed.Content[0].Text, "iVBORw0KGgo=") {
		t.Fatalf("image_base64 must be stripped from mobile_screenshot text block: %s", shotParsed.Content[0].Text)
	}
	if shotParsed.Content[1].Data != "iVBORw0KGgo=" || shotParsed.StructuredContent.DeviceWidth != 1320 {
		t.Fatalf("unexpected mobile_screenshot payload: %+v", shotParsed)
	}

	// read_batch accepts mobile_inspect + mobile_screenshot and bubbles image, while rejecting mobile_act.
	rbResp := host.call("tools/call", map[string]any{
		"name": "read_batch",
		"arguments": map[string]any{
			"steps": []map[string]any{
				{"tool": "mobile_inspect", "args_json": `{"device_id":"SIM-18"}`},
				{"tool": "mobile_screenshot", "args_json": `{"device_id":"SIM-18"}`},
			},
		},
	})
	if rbResp.Error != nil || !strings.Contains(string(rbResp.Result), `"type":"image"`) || !strings.Contains(string(rbResp.Result), `"completed_steps":2`) {
		t.Fatalf("read_batch failed on mobile tools: %s", rbResp.Result)
	}
	if out, errFlag := host.callTool("read_batch", map[string]any{
		"steps": []map[string]any{{"tool": "mobile_act", "args_json": `{"action":"tap","ref":"e1"}`}},
	}); !errFlag {
		t.Fatalf("read_batch must reject mobile_act, got %s", out)
	}

	// run_batch with mobile_act(screenshot_after=true) bubbles image.
	actResp := host.call("tools/call", map[string]any{
		"name": "run_batch",
		"arguments": map[string]any{
			"steps": []map[string]any{
				{"tool": "mobile_act", "args_json": `{"action":"tap","device_id":"SIM-18","ref":"e1","screenshot_after":true}`},
			},
		},
	})
	if actResp.Error != nil || !strings.Contains(string(actResp.Result), `"type":"image"`) || !strings.Contains(string(actResp.Result), `"ios_ax_press"`) {
		t.Fatalf("run_batch mobile_act screenshot_after failed: %s", actResp.Result)
	}
}

func TestCUAWindowAppGuardrailsAndScopeFiltering(t *testing.T) {
	cua := &fakeCUABackend{
		windows: []map[string]any{
			{"window_id": 101, "pid": 10, "app": "Calculator", "bundle_name": "Calculator", "bundle_id": "com.apple.calculator", "title": "Calculator", "is_on_screen": true, "frontmost": true},
			{"window_id": 202, "pid": 20, "app": "Safari", "bundle_name": "Safari", "bundle_id": "com.apple.Safari", "title": "Browser", "is_on_screen": true, "frontmost": false},
			{"window_id": 303, "pid": 30, "app": "SecurityAgent", "bundle_name": "SecurityAgent", "bundle_id": "com.apple.securityagent", "title": "Auth", "is_on_screen": true, "frontmost": false},
		},
	}
	host := startTestServer(t, mcpserver.Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		AllowedApps:     []string{"Calculator"},
		CUABackend:      cua,
		MobileBackend:   &fakeMobileBackend{},
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})

	// open_app / quit_app enforce path traversal rejection, blocked system apps, and --allow-app.
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "open_app", "app": "../Calculator"}); !errFlag || !strings.Contains(out, "paths are not permitted") {
		t.Fatalf("expected path traversal blocked on open_app, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "quit_app", "app": "/Applications/Calculator.app"}); !errFlag || !strings.Contains(out, "paths are not permitted") {
		t.Fatalf("expected path blocked on quit_app, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "open_app", "app": "Keychain Access"}); !errFlag {
		t.Fatalf("expected Keychain Access blocked on open_app, got %s", out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "open_app", "app": "Safari"}); !errFlag {
		t.Fatalf("expected Safari blocked by --allow-app Calculator, got %s", out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "open_app", "app": "Calculator"}); errFlag {
		t.Fatalf("expected Calculator allowed on open_app, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "move_window", "app": "Calculator", "x": 100, "y": 100}); errFlag {
		t.Fatalf("expected move_window allowed on Calculator, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "resize_window", "app": "Calculator", "width": 500, "height": 600}); errFlag {
		t.Fatalf("expected resize_window allowed on Calculator, got err=%v out=%s", errFlag, out)
	}

	// action='wait' must not bypass --allow-app or sensitive-app checks via screenshot_after / inspect_after / full_screen.
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "wait", "wait_ms": 10, "window_id": 202, "screenshot_after": true}); !errFlag || !strings.Contains(out, "--allow-app") {
		t.Fatalf("expected wait+screenshot_after on Safari to be rejected, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "wait", "wait_ms": 10, "window_id": 303, "inspect_after": true}); !errFlag || !strings.Contains(out, "sensitive system application") {
		t.Fatalf("expected wait+inspect_after on SecurityAgent to be rejected, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "wait", "wait_ms": 10, "full_screen": true, "screenshot_after": true}); !errFlag || !strings.Contains(out, "full_screen") {
		t.Fatalf("expected wait+full_screen+screenshot_after under --allow-app to be rejected, got err=%v out=%s", errFlag, out)
	}

	// Dock scope under --allow-app filters out Safari (e3) and Keychain Access (e2), and blocks pressing their refs.
	dockOut, errFlag := host.callTool("ui_inspect", map[string]any{"scope": "dock"})
	if errFlag || !strings.Contains(dockOut, "Calculator") || strings.Contains(dockOut, "Safari") || strings.Contains(dockOut, "Keychain Access") {
		t.Fatalf("unexpected dock inspect output under --allow-app: err=%v out=%s", errFlag, dockOut)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "press", "ref": "e3"}); !errFlag || !strings.Contains(out, "blocked or non-permitted") {
		t.Fatalf("expected filtered Safari dock ref e3 to be rejected, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "press", "ref": "s7:e2"}); !errFlag || !strings.Contains(out, "blocked or non-permitted") {
		t.Fatalf("expected snapshot-qualified Keychain dock ref s7:e2 to be rejected, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "press", "ref": "e1"}); errFlag {
		t.Fatalf("expected permitted Calculator dock ref e1 to succeed, got err=%v out=%s", errFlag, out)
	}

	// Verify empty AllowedApps:
	// 1. ui_list_windows emits "allowed_apps":[] (valid JSON array, never null)
	// 2. dock & menubar still strip blocked sensitive apps (Keychain Access / SecurityAgent) and reject their refs.
	unrestrictedHost := startTestServer(t, mcpserver.Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      cua,
		MobileBackend:   &fakeMobileBackend{},
	}, nil)
	unrestrictedHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})

	listOut, errFlag := unrestrictedHost.callTool("ui_list_windows", map[string]any{})
	if errFlag || !strings.Contains(listOut, `"allowed_apps": []`) || strings.Contains(listOut, `"allowed_apps": null`) {
		t.Fatalf("expected non-null empty allowed_apps array, got err=%v out=%s", errFlag, listOut)
	}
	dockUnrestricted, errFlag := unrestrictedHost.callTool("ui_inspect", map[string]any{"scope": "dock"})
	if errFlag || !strings.Contains(dockUnrestricted, "Safari") || strings.Contains(dockUnrestricted, "Keychain Access") {
		t.Fatalf("expected unrestricted dock inspect to keep Safari and strip Keychain Access: err=%v out=%s", errFlag, dockUnrestricted)
	}
	if out, errFlag := unrestrictedHost.callTool("ui_act", map[string]any{"action": "press", "ref": "e2"}); !errFlag || !strings.Contains(out, "blocked or non-permitted") {
		t.Fatalf("expected Keychain Access dock ref e2 rejected even without --allow-app, got err=%v out=%s", errFlag, out)
	}
	menubarUnrestricted, errFlag := unrestrictedHost.callTool("ui_inspect", map[string]any{"scope": "menubar"})
	if errFlag || !strings.Contains(menubarUnrestricted, "Safari") || strings.Contains(menubarUnrestricted, "SecurityAgent") {
		t.Fatalf("expected unrestricted menubar inspect to keep Safari and strip SecurityAgent: err=%v out=%s", errFlag, menubarUnrestricted)
	}
	if out, errFlag := unrestrictedHost.callTool("ui_act", map[string]any{"action": "press", "ref": "s8:e2"}); !errFlag || !strings.Contains(out, "blocked or non-permitted") {
		t.Fatalf("expected SecurityAgent menubar ref s8:e2 rejected even without --allow-app, got err=%v out=%s", errFlag, out)
	}
}

func TestCUABackgroundFirstAndStrictBackgroundOnlyMode(t *testing.T) {
	cua := &fakeCUABackend{
		windows: []map[string]any{
			{"window_id": 101, "pid": 10, "app": "Calculator", "bundle_name": "Calculator", "bundle_id": "com.apple.calculator", "title": "Calculator", "is_on_screen": true, "frontmost": false},
		},
	}

	// 1. Default mode: background-first schema, restore_focus exposed, background_only=false.
	defaultHost := startTestServer(t, mcpserver.Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      cua,
		MobileBackend:   &fakeMobileBackend{},
	}, nil)
	initResp := defaultHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})
	if !strings.Contains(string(initResp.Result), "background-first by default") {
		t.Fatalf("expected background-first instructions in initialize result: %s", initResp.Result)
	}
	toolsRaw := string(defaultHost.call("tools/list", nil).Result)
	if !strings.Contains(toolsRaw, `"restore_focus"`) {
		t.Fatalf("expected restore_focus in ui_act schema: %s", toolsRaw)
	}
	listOut, errFlag := defaultHost.callTool("ui_list_windows", map[string]any{})
	if errFlag || !strings.Contains(listOut, `"background_only": false`) {
		t.Fatalf("expected background_only=false in ui_list_windows, got err=%v out=%s", errFlag, listOut)
	}
	// Explicit foreground activation is still permitted in default mode.
	if out, errFlag := defaultHost.callTool("ui_act", map[string]any{"action": "click", "window_id": 101, "x": 20, "y": 30, "activate": true}); errFlag {
		t.Fatalf("expected explicit activate=true allowed in default mode, got err=%v out=%s", errFlag, out)
	}

	// 2. Strict --background-only mode blocks foreground activation, drag/move, clipboard paste, and untargeted input.
	bgHost := startTestServer(t, mcpserver.Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		BackgroundOnly:  true,
		CUABackend:      cua,
		MobileBackend:   &fakeMobileBackend{},
	}, nil)
	bgInit := bgHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})
	if !strings.Contains(string(bgInit.Result), "--background-only") {
		t.Fatalf("expected --background-only notice in initialize instructions: %s", bgInit.Result)
	}
	bgList, errFlag := bgHost.callTool("ui_list_windows", map[string]any{})
	if errFlag || !strings.Contains(bgList, `"background_only": true`) {
		t.Fatalf("expected background_only=true in ui_list_windows, got err=%v out=%s", errFlag, bgList)
	}

	blockedCases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"activate action", map[string]any{"action": "activate", "window_id": 101}, "--background-only"},
		{"raise action", map[string]any{"action": "raise", "window_id": 101}, "--background-only"},
		{"drag action", map[string]any{"action": "drag", "window_id": 101, "from_x": 10, "from_y": 10, "to_x": 50, "to_y": 50}, "--background-only"},
		{"move action", map[string]any{"action": "move", "window_id": 101, "x": 10, "y": 10}, "--background-only"},
		{"explicit activate=true", map[string]any{"action": "click", "window_id": 101, "x": 10, "y": 10, "activate": true}, "activate=true"},
		{"explicit background=false", map[string]any{"action": "click", "window_id": 101, "x": 10, "y": 10, "background": false}, "background=false"},
		{"clipboard paste", map[string]any{"action": "type", "window_id": 101, "text": "hello", "method": "paste"}, "clipboard"},
		{"untargeted type", map[string]any{"action": "type", "text": "hello"}, "--background-only"},
		{"untargeted hotkey", map[string]any{"action": "hotkey", "keys": []string{"cmd", "s"}}, "--background-only"},
	}
	for _, tc := range blockedCases {
		if out, errFlag := bgHost.callTool("ui_act", tc.args); !errFlag || !strings.Contains(out, tc.want) {
			t.Fatalf("%s: expected error containing %q, got err=%v out=%s", tc.name, tc.want, errFlag, out)
		}
	}

	// Targeted background click/scroll/hotkey/type/press remain allowed and force background=true, activate=false, background_only=true.
	allowedCases := []map[string]any{
		{"action": "press", "ref": "e1"},
		{"action": "click", "window_id": 101, "x": 20, "y": 30},
		{"action": "scroll", "window_id": 101, "x": 20, "y": 30, "dy": -3},
		{"action": "hotkey", "window_id": 101, "keys": []string{"cmd", "s"}},
		{"action": "type", "window_id": 101, "text": "hello"},
	}
	for _, args := range allowedCases {
		if out, errFlag := bgHost.callTool("ui_act", args); errFlag {
			t.Fatalf("expected %v allowed in --background-only mode, got err=%v out=%s", args["action"], errFlag, out)
		}
		cua.mu.Lock()
		lp := cua.lastParams
		cua.mu.Unlock()
		if lp["background"] != true || lp["activate"] != false || lp["background_only"] != true {
			t.Fatalf("expected forced background params for %v, got %+v", args["action"], lp)
		}
	}

	// 3. PersistedConfig saves and loads background_only cleanly, and explicit false overrides persisted true.
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")
	if _, saved, err := mcpserver.SavePersistedConfig(cfgPath, mcpserver.PersistedConfig{
		ComputerUse:       true,
		BackgroundOnly:    true,
		BackgroundOnlySet: true,
	}, true); err != nil || !saved.BackgroundOnly {
		t.Fatalf("SavePersistedConfig BackgroundOnly failed: err=%v saved=%+v", err, saved)
	}
	persistedHost := startTestServer(t, mcpserver.Config{
		ConfigPath:      cfgPath,
		ComputerUseOnly: true,
		CUABackend:      cua,
		MobileBackend:   &fakeMobileBackend{},
	}, nil)
	persistedHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})
	if out, errFlag := persistedHost.callTool("ui_list_windows", map[string]any{}); errFlag || !strings.Contains(out, `"background_only": true`) {
		t.Fatalf("expected persisted background_only=true loaded from mcp.json, got err=%v out=%s", errFlag, out)
	}
	overrideHost := startTestServer(t, mcpserver.Config{
		ConfigPath:        cfgPath,
		ComputerUseOnly:   true,
		BackgroundOnly:    false,
		BackgroundOnlySet: true,
		CUABackend:        cua,
		MobileBackend:     &fakeMobileBackend{},
	}, nil)
	overrideHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})
	if out, errFlag := overrideHost.callTool("ui_list_windows", map[string]any{}); errFlag || !strings.Contains(out, `"background_only": false`) {
		t.Fatalf("expected explicit BackgroundOnlySet=true to override persisted mcp.json, got err=%v out=%s", errFlag, out)
	}
}

func TestCUAWindowsSensitiveAppGuardrailsAndAllowApp(t *testing.T) {
	cua := &fakeCUABackend{
		windows: []map[string]any{
			{"window_id": 2001, "pid": 4100, "app": "notepad", "bundle_name": "notepad.exe", "bundle_id": "notepad.exe", "title": "notes.txt - Notepad", "frontmost": true, "is_on_screen": true, "display_scale": 1.25},
			{"window_id": 2002, "pid": 4101, "app": "consent", "bundle_name": "consent.exe", "bundle_id": "consent.exe", "title": "User Account Control", "frontmost": false, "is_on_screen": true, "display_scale": 1.0},
			{"window_id": 2003, "pid": 4102, "app": "CredentialUIBroker", "bundle_name": "CredentialUIBroker.exe", "bundle_id": "credentialuibroker.exe", "title": "Windows Security", "frontmost": false, "is_on_screen": true, "display_scale": 1.0},
			{"window_id": 2004, "pid": 4103, "app": "calc", "bundle_name": "calc.exe", "bundle_id": "calc.exe", "title": "Calculator", "frontmost": false, "is_on_screen": true, "display_scale": 1.0},
		},
	}

	host := startTestServer(t, mcpserver.Config{
		ComputerUseOnly: true,
		AllowedApps:     []string{"notepad.exe"},
		CUABackend:      cua,
		MobileBackend:   &fakeMobileBackend{},
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})

	// Only notepad.exe survives allowlist + Windows sensitive-app blocklist.
	listOut, errFlag := host.callTool("ui_list_windows", map[string]any{})
	if errFlag {
		t.Fatalf("ui_list_windows failed: %s", listOut)
	}
	if !strings.Contains(listOut, `"notepad.exe"`) || strings.Contains(listOut, `"consent.exe"`) || strings.Contains(listOut, `"credentialuibroker.exe"`) || strings.Contains(listOut, `"calc.exe"`) {
		t.Fatalf("unexpected Windows filtered window list:\n%s", listOut)
	}

	// Explicitly targeting Windows UAC / Credential UI / LogonUI is always blocked.
	for _, blocked := range []string{"consent.exe", "CredentialUIBroker", "LogonUI.exe"} {
		if out, errFlag := host.callTool("ui_act", map[string]any{"action": "open_app", "app": blocked}); !errFlag || !strings.Contains(out, "blocked") {
			t.Fatalf("expected sensitive Windows app %q blocked, got err=%v out=%s", blocked, errFlag, out)
		}
	}

	// Non-allowed Windows app is blocked while allowed notepad.exe succeeds.
	if out, errFlag := host.callTool("ui_inspect", map[string]any{"window_id": 2004}); !errFlag || !strings.Contains(out, "not permitted") {
		t.Fatalf("expected calc.exe blocked by --allow-app, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_inspect", map[string]any{"window_id": 2001}); errFlag {
		t.Fatalf("expected allowed notepad.exe inspect to succeed, got %s", out)
	}
}
