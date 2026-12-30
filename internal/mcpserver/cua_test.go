package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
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
	for _, name := range []string{"ui_list_windows", "ui_inspect", "ui_screenshot", "ui_act", "browser_read_page", "browser_eval"} {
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
	if roMap["browser_eval"] {
		t.Fatal("browser_eval must have readOnlyHint=false")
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
		"browser_eval":        true,
		"browser_tab":         true,
		"browser_cdp":         true,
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

type occlusionSimCUABackend struct {
	mu         sync.Mutex
	windows    []map[string]any
	listCalls  []map[string]any
	actCalls   []map[string]any
	actHandler func(params map[string]any) (json.RawMessage, error)
}

func (b *occlusionSimCUABackend) Call(_ context.Context, op string, params map[string]any) (json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := make(map[string]any, len(params))
	for k, v := range params {
		cp[k] = v
	}
	switch op {
	case "list_windows":
		b.listCalls = append(b.listCalls, cp)
		includeFloating, _ := params["include_floating"].(bool)
		var out []map[string]any
		for _, w := range b.windows {
			layer, _ := w["layer"].(int)
			if layer > 0 && !includeFloating {
				continue
			}
			out = append(out, w)
		}
		raw, _ := json.Marshal(map[string]any{
			"accessibility":    true,
			"screen_recording": true,
			"windows":          out,
		})
		return raw, nil
	case "inspect":
		raw, _ := json.Marshal(map[string]any{
			"snapshot":   1,
			"node_count": 0,
			"truncated":  false,
			"nodes":      []any{},
		})
		return raw, nil
	case "act":
		b.actCalls = append(b.actCalls, cp)
		if b.actHandler != nil {
			return b.actHandler(cp)
		}
		raw, _ := json.Marshal(map[string]any{
			"action": cp["action"],
			"method": "cg_hid",
		})
		return raw, nil
	default:
		return nil, fmt.Errorf("unexpected op %s", op)
	}
}

func (b *occlusionSimCUABackend) Close() error { return nil }

func TestCUAOnOccludedAndListWindowsZOrderFloating(t *testing.T) {
	sim := &occlusionSimCUABackend{
		windows: []map[string]any{
			{
				"window_id": 300, "pid": 30, "app": "FloatHUD", "bundle_name": "FloatHUD",
				"bundle_id": "com.example.floathud", "title": "HUD", "frontmost": false,
				"is_on_screen": true, "layer": 3, "z_order": 0, "display_scale": 2.0,
			},
			{
				"window_id": 101, "pid": 10, "app": "Chrome", "bundle_name": "Google Chrome",
				"bundle_id": "com.google.Chrome", "title": "Docs", "frontmost": true,
				"is_on_screen": true, "layer": 0, "z_order": 1, "display_scale": 2.0,
			},
			{
				"window_id": 202, "pid": 20, "app": "WeChat", "bundle_name": "WeChat",
				"bundle_id": "com.tencent.xinWeChat", "title": "MiniApp", "frontmost": false,
				"is_on_screen": true, "layer": 0, "z_order": 2, "display_scale": 2.0,
				"occluded_by": map[string]any{
					"window_id": 101, "pid": 10, "app": "Chrome", "bundle_id": "com.google.Chrome",
				},
			},
		},
	}

	host := startTestServer(t, mcpserver.Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      sim,
		MobileBackend:   &fakeMobileBackend{},
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})

	// Verify schemas expose on_occluded and include_floating.
	toolsRaw := string(host.call("tools/list", nil).Result)
	if !strings.Contains(toolsRaw, `"on_occluded"`) || !strings.Contains(toolsRaw, `"include_floating"`) {
		t.Fatalf("expected on_occluded and include_floating in tools/list schema: %s", toolsRaw)
	}

	// Default ui_list_windows omits layer>0 floating windows, preserves z_order and occluded_by.
	listDefault, errFlag := host.callTool("ui_list_windows", map[string]any{})
	if errFlag {
		t.Fatalf("ui_list_windows default failed: %s", listDefault)
	}
	if strings.Contains(listDefault, `"FloatHUD"`) {
		t.Fatalf("expected layer>0 floating window omitted by default: %s", listDefault)
	}
	if !strings.Contains(listDefault, `"z_order": 1`) || !strings.Contains(listDefault, `"z_order": 2`) || !strings.Contains(listDefault, `"occluded_by"`) {
		t.Fatalf("expected z_order and occluded_by preserved in ui_list_windows: %s", listDefault)
	}

	// include_floating=true forwards param and preserves z_order: 0.
	listFloat, errFlag := host.callTool("ui_list_windows", map[string]any{"include_floating": true})
	if errFlag {
		t.Fatalf("ui_list_windows(include_floating=true) failed: %s", listFloat)
	}
	if !strings.Contains(listFloat, `"FloatHUD"`) || !strings.Contains(listFloat, `"z_order": 0`) {
		t.Fatalf("expected floating window with z_order=0 in ui_list_windows(include_floating=true): %s", listFloat)
	}

	// Targeting floating window_id=300 in ui_inspect succeeds (ensureTargetWindowAllowed passes include_floating=true).
	if out, errFlag := host.callTool("ui_inspect", map[string]any{"window_id": 300}); errFlag {
		t.Fatalf("expected ui_inspect on floating window_id=300 to succeed, got %s", out)
	}

	// Invalid on_occluded is rejected fast before calling helper.
	if out, errFlag := host.callTool("ui_act", map[string]any{
		"action": "click", "window_id": 202, "x": 50, "y": 50, "background": false, "on_occluded": "ignore",
	}); !errFlag || !strings.Contains(out, "invalid on_occluded") {
		t.Fatalf("expected invalid on_occluded error, got err=%v out=%s", errFlag, out)
	}

	// Valid on_occluded values are normalized and forwarded cleanly.
	for _, policy := range []string{"raise", "ERROR", " warn "} {
		if out, errFlag := host.callTool("ui_act", map[string]any{
			"action": "click", "window_id": 202, "x": 50, "y": 50, "background": false, "on_occluded": policy,
		}); errFlag {
			t.Fatalf("ui_act with on_occluded=%q failed: %s", policy, out)
		}
		sim.mu.Lock()
		last := sim.actCalls[len(sim.actCalls)-1]
		sim.mu.Unlock()
		want := strings.ToLower(strings.TrimSpace(policy))
		if last["on_occluded"] != want {
			t.Fatalf("expected forwarded on_occluded=%q, got %#v", want, last["on_occluded"])
		}
	}
}

func TestRunBatchUIActOcclusionHaltingAndSemantics(t *testing.T) {
	newBatchHost := func(handler func(params map[string]any) (json.RawMessage, error)) (*mockMCPHost, *occlusionSimCUABackend) {
		sim := &occlusionSimCUABackend{
			windows: []map[string]any{
				{"window_id": 202, "pid": 20, "app": "WeChat", "bundle_name": "WeChat", "bundle_id": "com.tencent.xinWeChat", "title": "MiniApp", "frontmost": false, "is_on_screen": true, "layer": 0},
			},
			actHandler: handler,
		}
		h := startTestServer(t, mcpserver.Config{
			ComputerUseOnly: true,
			LockWorkspaces:  true,
			CUABackend:      sim,
			MobileBackend:   &fakeMobileBackend{},
		}, nil)
		h.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})
		return h, sim
	}

	type batchResult struct {
		CompletedSteps int  `json:"completed_steps"`
		TotalSteps     int  `json:"total_steps"`
		StoppedEarly   bool `json:"stopped_early"`
		Steps          []struct {
			Index int    `json:"index"`
			Tool  string `json:"tool"`
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		} `json:"steps"`
	}

	// 1. Helper error on occluded foreground click halts run_batch early.
	host1, sim1 := newBatchHost(func(params map[string]any) (json.RawMessage, error) {
		return nil, fmt.Errorf("target window_id 202 (WeChat) is still occluded by Chrome after raising; aborting")
	})
	out1, isErr1 := host1.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "ui_act", "args_json": `{"action":"click","window_id":202,"x":50,"y":50,"background":false}`},
			{"tool": "ui_act", "args_json": `{"action":"scroll","window_id":202,"x":50,"y":50,"dy":-5,"background":false}`},
		},
	})
	if isErr1 {
		t.Fatalf("run_batch protocol error: %s", out1)
	}
	var res1 batchResult
	if err := json.Unmarshal([]byte(out1), &res1); err != nil {
		t.Fatal(err)
	}
	if !res1.StoppedEarly || res1.CompletedSteps != 1 || res1.Steps[0].OK || !strings.Contains(res1.Steps[0].Error, "occluded") {
		t.Fatalf("expected early halt on helper occlusion error, got %+v (%s)", res1, out1)
	}
	if len(sim1.actCalls) != 1 {
		t.Fatalf("expected second step skipped after occlusion error, got %d act calls", len(sim1.actCalls))
	}

	// 2. Foreground ui_act returning occluded=true without on_occluded='warn' halts run_batch early.
	host2, sim2 := newBatchHost(func(params map[string]any) (json.RawMessage, error) {
		return json.Marshal(map[string]any{
			"action":              params["action"],
			"background":          false,
			"foreground_required": true,
			"method":              "cg_hid",
			"occluded":            true,
			"occluded_by":         map[string]any{"window_id": 101, "pid": 10, "app": "Chrome", "bundle_id": "com.google.Chrome"},
		})
	})
	out2, isErr2 := host2.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "ui_act", "args_json": `{"action":"click","window_id":202,"x":50,"y":50,"background":false}`},
			{"tool": "ui_act", "args_json": `{"action":"scroll","window_id":202,"x":50,"y":50,"dy":-5,"background":false}`},
		},
	})
	if isErr2 {
		t.Fatalf("run_batch protocol error: %s", out2)
	}
	var res2 batchResult
	if err := json.Unmarshal([]byte(out2), &res2); err != nil {
		t.Fatal(err)
	}
	if !res2.StoppedEarly || res2.CompletedSteps != 1 || res2.Steps[0].OK || !strings.Contains(res2.Steps[0].Error, "Chrome") {
		t.Fatalf("expected early halt on foreground occluded=true without warn, got %+v (%s)", res2, out2)
	}
	if len(sim2.actCalls) != 1 {
		t.Fatalf("expected second step skipped after fatal occlusion result, got %d act calls", len(sim2.actCalls))
	}

	// 3. Explicit on_occluded='warn' preserves best-effort continuation in run_batch.
	out3, isErr3 := host2.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "ui_act", "args_json": `{"action":"click","window_id":202,"x":50,"y":50,"background":false,"on_occluded":"warn"}`},
			{"tool": "ui_act", "args_json": `{"action":"scroll","window_id":202,"x":50,"y":50,"dy":-5,"background":false,"on_occluded":"warn"}`},
		},
	})
	if isErr3 {
		t.Fatalf("run_batch warn protocol error: %s", out3)
	}
	var res3 batchResult
	if err := json.Unmarshal([]byte(out3), &res3); err != nil {
		t.Fatal(err)
	}
	if res3.StoppedEarly || res3.CompletedSteps != 2 || !res3.Steps[0].OK || !res3.Steps[1].OK {
		t.Fatalf("expected on_occluded=warn to continue cleanly, got %+v (%s)", res3, out3)
	}

	// 4. continue_on_error=true records ok=false on fatal occlusion but runs remaining steps.
	out4, isErr4 := host2.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "ui_act", "args_json": `{"action":"click","window_id":202,"x":50,"y":50,"background":false}`, "continue_on_error": true},
			{"tool": "ui_act", "args_json": `{"action":"scroll","window_id":202,"x":50,"y":50,"dy":-5,"background":false,"on_occluded":"warn"}`},
		},
	})
	if isErr4 {
		t.Fatalf("run_batch continue_on_error protocol error: %s", out4)
	}
	var res4 batchResult
	if err := json.Unmarshal([]byte(out4), &res4); err != nil {
		t.Fatal(err)
	}
	if res4.StoppedEarly || res4.CompletedSteps != 2 || res4.Steps[0].OK || !res4.Steps[1].OK {
		t.Fatalf("expected continue_on_error to mark step 0 failed and run step 1, got %+v (%s)", res4, out4)
	}

	// 5. Background Accessibility action reporting occluded=true still succeeds (not treated as fatal).
	host5, _ := newBatchHost(func(params map[string]any) (json.RawMessage, error) {
		return json.Marshal(map[string]any{
			"action":      params["action"],
			"background":  true,
			"method":      "ax_hit_press",
			"occluded":    true,
			"occluded_by": map[string]any{"window_id": 101, "pid": 10, "app": "Chrome", "bundle_id": "com.google.Chrome"},
		})
	})
	out5, isErr5 := host5.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "ui_act", "args_json": `{"action":"click","window_id":202,"x":50,"y":50,"background":true}`},
			{"tool": "ui_act", "args_json": `{"action":"click","window_id":202,"x":60,"y":60,"background":true}`},
		},
	})
	if isErr5 {
		t.Fatalf("run_batch background occluded protocol error: %s", out5)
	}
	var res5 batchResult
	if err := json.Unmarshal([]byte(out5), &res5); err != nil {
		t.Fatal(err)
	}
	if res5.StoppedEarly || res5.CompletedSteps != 2 || !res5.Steps[0].OK || !res5.Steps[1].OK {
		t.Fatalf("expected background AX occluded click to remain ok=true, got %+v (%s)", res5, out5)
	}
}

type batch2CUABackend struct {
	mu              sync.Mutex
	windows         []map[string]any
	screenLocked    bool
	frontmostApp    map[string]any
	screenshotCalls []map[string]any
	actCalls        []map[string]any
}

func (b *batch2CUABackend) Call(_ context.Context, op string, params map[string]any) (json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := make(map[string]any, len(params))
	for k, v := range params {
		cp[k] = v
	}
	switch op {
	case "list_windows":
		raw, _ := json.Marshal(map[string]any{
			"accessibility":    true,
			"screen_recording": true,
			"screen_locked":    b.screenLocked,
			"frontmost_app":    b.frontmostApp,
			"windows":          b.windows,
		})
		return raw, nil
	case "screenshot":
		b.screenshotCalls = append(b.screenshotCalls, cp)
		res := map[string]any{
			"full_screen":    false,
			"capture_engine": "screencapture",
			"image_width":    640,
			"image_height":   480,
			"scale_x":        0.5,
			"scale_y":        0.5,
			"mime_type":      "image/png",
			"bytes":          12,
			"image_base64":   "iVBORw0KGgo=",
		}
		if p, _ := cp["output_path"].(string); p != "" {
			res["saved_path"] = p
		}
		raw, _ := json.Marshal(res)
		return raw, nil
	case "act":
		b.actCalls = append(b.actCalls, cp)
		raw, _ := json.Marshal(map[string]any{
			"action":          cp["action"],
			"background":      true,
			"method":          "ax_scroll_bar_value",
			"verified_change": cp["verify_change"],
			"scrolled":        true,
			"steps":           cp["steps"],
			"unit":            cp["unit"],
		})
		return raw, nil
	default:
		return nil, fmt.Errorf("unexpected op %s", op)
	}
}

func (b *batch2CUABackend) Close() error { return nil }

func TestCUABatch2ScreenshotEngineOutputPathLockScreenAndScrollOptions(t *testing.T) {
	sim := &batch2CUABackend{
		screenLocked: true,
		frontmostApp: map[string]any{"app": "loginwindow", "bundle_id": "com.apple.loginwindow", "pid": 99},
		windows: []map[string]any{
			{"window_id": 501, "pid": 50, "app": "WeChat", "bundle_name": "WeChat", "bundle_id": "com.tencent.xinWeChat", "title": "Mini", "frontmost": false, "is_on_screen": true, "layer": 0},
		},
	}

	host := startTestServer(t, mcpserver.Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      sim,
		MobileBackend:   &fakeMobileBackend{},
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})

	// 1. ui_list_windows surfaces screen_locked and frontmost_app.
	listOut, isErr := host.callTool("ui_list_windows", map[string]any{})
	if isErr {
		t.Fatalf("ui_list_windows failed: %s", listOut)
	}
	if !strings.Contains(listOut, `"screen_locked": true`) || !strings.Contains(listOut, `"frontmost_app"`) || !strings.Contains(listOut, `"loginwindow"`) {
		t.Fatalf("expected screen_locked and frontmost_app in ui_list_windows, got: %s", listOut)
	}

	// 2. ui_screenshot validates engine and output_path safely.
	if out, errFlag := host.callTool("ui_screenshot", map[string]any{"window_id": 501, "engine": "bogus"}); !errFlag || !strings.Contains(out, "invalid engine") {
		t.Fatalf("expected invalid engine rejection, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_screenshot", map[string]any{"window_id": 501, "output_path": "relative/shot.png"}); !errFlag || !strings.Contains(out, "absolute") {
		t.Fatalf("expected relative output_path rejection, got err=%v out=%s", errFlag, out)
	}
	tmpDir := t.TempDir()
	if out, errFlag := host.callTool("ui_screenshot", map[string]any{"window_id": 501, "output_path": tmpDir + "/../escape.png"}); !errFlag || !strings.Contains(out, "traversal") {
		t.Fatalf("expected '..' traversal output_path rejection, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_screenshot", map[string]any{"window_id": 501, "output_path": tmpDir}); !errFlag || !strings.Contains(out, "directory") {
		t.Fatalf("expected directory output_path rejection, got err=%v out=%s", errFlag, out)
	}
	targetFile := filepath.Join(tmpDir, "real.png")
	if err := os.WriteFile(targetFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(tmpDir, "link.png")
	if err := os.Symlink(targetFile, symlinkPath); err != nil {
		t.Fatal(err)
	}
	if out, errFlag := host.callTool("ui_screenshot", map[string]any{"window_id": 501, "output_path": symlinkPath}); !errFlag || !strings.Contains(out, "symlink") {
		t.Fatalf("expected symlink output_path rejection, got err=%v out=%s", errFlag, out)
	}

	validOutPath := filepath.Join(tmpDir, "sub", "shot.png")
	shotOut, errFlag := host.callTool("ui_screenshot", map[string]any{
		"window_id":   501,
		"engine":      "SCREENCAPTURE",
		"save_temp":   true,
		"output_path": validOutPath,
	})
	if errFlag {
		t.Fatalf("valid ui_screenshot with engine/save_temp/output_path failed: %s", shotOut)
	}
	sim.mu.Lock()
	lastShot := sim.screenshotCalls[len(sim.screenshotCalls)-1]
	sim.mu.Unlock()
	if lastShot["engine"] != "screencapture" || lastShot["save_temp"] != true || lastShot["output_path"] != validOutPath {
		t.Fatalf("unexpected forwarded screenshot params: %#v", lastShot)
	}

	// 3. ui_act scroll options (steps, unit, verify_change, fallback_foreground).
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "scroll", "window_id": 501, "x": 50, "y": 50, "dy": -10, "steps": 0}); !errFlag || !strings.Contains(out, "steps") {
		t.Fatalf("expected steps=0 rejected, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "scroll", "window_id": 501, "x": 50, "y": 50, "dy": -10, "steps": 31}); !errFlag || !strings.Contains(out, "steps") {
		t.Fatalf("expected steps=31 rejected, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "scroll", "window_id": 501, "x": 50, "y": 50, "dy": -10, "unit": "em"}); !errFlag || !strings.Contains(out, "invalid unit") {
		t.Fatalf("expected invalid unit rejected, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{
		"action": "scroll", "window_id": 501, "x": 50, "y": 50, "dy": -10,
		"background_only": true, "fallback_foreground": true,
	}); !errFlag || !strings.Contains(out, "background-only") {
		t.Fatalf("expected fallback_foreground=true blocked under background_only=true, got err=%v out=%s", errFlag, out)
	}

	scrollOut, errFlag := host.callTool("ui_act", map[string]any{
		"action": "scroll", "window_id": 501, "x": 50, "y": 50, "dy": -400,
		"steps": 8, "unit": "PIXEL", "verify_change": true, "fallback_foreground": true,
	})
	if errFlag {
		t.Fatalf("valid ui_act scroll with Batch 2 options failed: %s", scrollOut)
	}
	sim.mu.Lock()
	lastAct := sim.actCalls[len(sim.actCalls)-1]
	sim.mu.Unlock()
	if lastAct["steps"] != 8 || lastAct["unit"] != "pixel" || lastAct["verify_change"] != true || lastAct["fallback_foreground"] != true {
		t.Fatalf("unexpected forwarded scroll params: %#v", lastAct)
	}
}

func TestCUABatch3WaitForAndKeyValidation(t *testing.T) {
	sim := &batch2CUABackend{
		windows: []map[string]any{
			{"window_id": 601, "pid": 60, "app": "Notes", "bundle_name": "Notes", "bundle_id": "com.apple.Notes", "title": "Todo", "frontmost": true, "is_on_screen": true, "layer": 0},
		},
	}
	host := startTestServer(t, mcpserver.Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		BackgroundOnly:  true,
		CUABackend:      sim,
		MobileBackend:   &fakeMobileBackend{},
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})

	// wait_for is only valid with action='wait', must be a known mode, and excludes wait_for_query.
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "click", "window_id": 601, "x": 5, "y": 5, "wait_for": "stable"}); !errFlag || !strings.Contains(out, "only supported with action='wait'") {
		t.Fatalf("expected wait_for rejected on non-wait action, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "wait", "window_id": 601, "wait_for": "bogus"}); !errFlag || !strings.Contains(out, "invalid wait_for") {
		t.Fatalf("expected invalid wait_for rejected, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "wait", "window_id": 601, "wait_for": "settle", "wait_for_query": "x"}); !errFlag || !strings.Contains(out, "mutually exclusive") {
		t.Fatalf("expected wait_for + wait_for_query rejected, got err=%v out=%s", errFlag, out)
	}

	// Under --background-only, action='key' must carry an explicit target like hotkey.
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "key", "key": "enter"}); !errFlag || !strings.Contains(out, "--background-only") {
		t.Fatalf("expected untargeted key blocked in background-only mode, got err=%v out=%s", errFlag, out)
	}
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "key", "window_id": 601, "key": "enter"}); errFlag {
		t.Fatalf("expected targeted key allowed in background-only mode, got %s", out)
	}
	sim.mu.Lock()
	last := sim.actCalls[len(sim.actCalls)-1]
	sim.mu.Unlock()
	if last["action"] != "key" || last["background"] != true {
		t.Fatalf("expected key action forwarded as background, got %#v", last)
	}

	// Valid visual wait forwards wait_for/poll_ms/stable_ms/timeout_ms.
	if out, errFlag := host.callTool("ui_act", map[string]any{"action": "wait", "window_id": 601, "wait_for": "SETTLE", "poll_ms": 100, "stable_ms": 300, "timeout_ms": 2000}); errFlag {
		t.Fatalf("valid wait_for failed: %s", out)
	}
	sim.mu.Lock()
	last = sim.actCalls[len(sim.actCalls)-1]
	sim.mu.Unlock()
	if last["wait_for"] != "settle" || last["poll_ms"] != 100 || last["stable_ms"] != 300 || last["timeout_ms"] != 2000 {
		t.Fatalf("unexpected forwarded wait_for params: %#v", last)
	}
}
