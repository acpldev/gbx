package webui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/mcpbridge"
	"github.com/acpldev/gbx/internal/mcpserver"
)

type fakeWebUICUABackend struct {
	mu      sync.Mutex
	calls   []string
	closed  bool
	pngData string
}

func (f *fakeWebUICUABackend) Call(_ context.Context, op string, params map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, op)
	f.mu.Unlock()
	switch op {
	case "list_windows":
		return json.RawMessage(`{"accessibility":true,"screen_recording":true,"windows":[{"window_id":101,"pid":555,"app":"Google Chrome","bundle_name":"Google Chrome","bundle_id":"com.google.Chrome","title":"Local App","frontmost":true,"is_on_screen":true,"layer":0,"display_scale":2,"bounds":{"x":0,"y":0,"width":1200,"height":800}}]}`), nil
	case "inspect":
		return json.RawMessage(`{"snapshot":1,"window":{"window_id":101,"app":"Google Chrome","bundle_id":"com.google.Chrome","bounds":{"x":0,"y":0,"width":1200,"height":800}},"web_url":"http://127.0.0.1:3000/","web_title":"Local App","node_count":1,"nodes":[{"ref":"s1:e1","role":"AXButton","description":"Submit","actions":["AXPress"],"box":[100,200,80,30]}]}`), nil
	case "screenshot":
		data := f.pngData
		if data == "" {
			data = base64.StdEncoding.EncodeToString([]byte("fake-png-bytes"))
		}
		return json.RawMessage(`{"window":{"window_id":101,"app":"Google Chrome","bundle_id":"com.google.Chrome","bounds":{"x":0,"y":0,"width":1200,"height":800}},"mime_type":"image/png","image_base64":"` + data + `","width":1200,"height":800,"scale_x":1,"scale_y":1}`), nil
	case "act":
		return json.RawMessage(`{"action":"press","method":"ax_press","background":true,"ref":"s1:e1"}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (f *fakeWebUICUABackend) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

type fakeWebUIBrowserBackend struct {
	mu     sync.Mutex
	calls  int
	closed bool
}

func (f *fakeWebUIBrowserBackend) ReadPage(_ context.Context, req mcpserver.BrowserReadPageRequest) (mcpserver.BrowserReadPageResult, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	if req.ListTabs {
		return mcpserver.BrowserReadPageResult{
			Browser: "Google Chrome",
			Tabs: []mcpserver.BrowserTabInfo{
				{WindowIndex: 1, TabIndex: 1, Active: true, Title: "Local App", URL: "http://127.0.0.1:3000/"},
			},
		}, nil
	}
	return mcpserver.BrowserReadPageResult{
		Browser: "Google Chrome",
		Title:   "Local App",
		URL:     "http://127.0.0.1:3000/",
		Format:  "markdown",
		Content: "# Hello QA\nStatus: OK",
	}, nil
}

func (f *fakeWebUIBrowserBackend) EvalJS(_ context.Context, req mcpserver.BrowserEvalRequest) (mcpserver.BrowserEvalResult, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	return mcpserver.BrowserEvalResult{
		Browser:         "Google Chrome",
		BundleID:        "com.google.Chrome",
		WindowID:        req.WindowID,
		BrowserWindowID: "93001297",
		WindowIndex:     1,
		TabID:           "93001301",
		TabIndex:        1,
		Active:          true,
		Title:           "Local App",
		URL:             "http://127.0.0.1:3000/",
		ResultType:      "string",
		Value:           "Local App",
	}, nil
}

func TestMCPCUAEndpointAuthPolicyIntersectionImagesAndUnixBridge(t *testing.T) {
	fakeCUA := &fakeWebUICUABackend{}
	fakeBrowser := &fakeWebUIBrowserBackend{}

	srv, err := New(Config{
		Workspaces:            []string{t.TempDir()},
		StoreRoot:             t.TempDir(),
		Token:                 "cua-secret-token",
		ComputerUse:           true,
		AllowedApps:           []string{"Google Chrome", "Safari"},
		MCPCUABackend:         fakeCUA,
		MCPBrowserPageBackend: fakeBrowser,
	})
	if err != nil {
		t.Fatalf("webui.New: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Close(ctx)
	})

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Capabilities advertises mcpCUA=true.
	client, err := mcpbridge.NewRemoteHTTPClient(ts.URL, "cua-secret-token")
	if err != nil {
		t.Fatalf("NewRemoteHTTPClient: %v", err)
	}
	defer client.Close()
	if err := client.ProbeCUA(context.Background()); err != nil {
		t.Fatalf("ProbeCUA: %v", err)
	}

	// 2. Rejects non-CUA tools (strict allowlist) and missing token.
	unauthReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/mcp/cua", strings.NewReader(`{"tool":"ui_list_windows"}`))
	unauthReq.Header.Set("Content-Type", "application/json")
	unauthResp, err := http.DefaultClient.Do(unauthReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauthResp.StatusCode)
	}

	badToolReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/mcp/cua", bytes.NewBufferString(`{"tool":"run_command","arguments":{"command":"id"}}`))
	badToolReq.Header.Set("Content-Type", "application/json")
	badToolReq.Header.Set("Authorization", "Bearer cua-secret-token")
	badToolResp, err := http.DefaultClient.Do(badToolReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badToolResp.Body.Close()
	if badToolResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-CUA tool, got %d", badToolResp.StatusCode)
	}

	// 3. Disjoint client --allow-app list must be rejected (403) instead of widening policy.
	if _, err := client.InvokeCUATool(context.Background(), mcpbridge.CUAToolRequest{
		Tool:        "ui_list_windows",
		AllowedApps: []string{"Finder"},
	}); err == nil || !strings.Contains(err.Error(), "no overlap") {
		t.Fatalf("expected 403 overlap error for disjoint AllowedApps, got %v", err)
	}

	// 4. browser_read_page and ui_screenshot (with base64 image) succeed via POST /api/mcp/cua.
	pageResp, err := client.InvokeCUATool(context.Background(), mcpbridge.CUAToolRequest{
		Tool:        "browser_read_page",
		Arguments:   json.RawMessage(`{"browser":"Google Chrome","format":"markdown"}`),
		AllowedApps: []string{"Google Chrome"},
	})
	if err != nil {
		t.Fatalf("InvokeCUATool browser_read_page: %v", err)
	}
	if !strings.Contains(pageResp.Text, "Hello QA") {
		t.Fatalf("unexpected browser_read_page response: %+v", pageResp)
	}
	evalResp, err := client.InvokeCUATool(context.Background(), mcpbridge.CUAToolRequest{
		Tool:        "browser_eval",
		Arguments:   json.RawMessage(`{"window_id":101,"expected_url_contains":"127.0.0.1:3000","script":"document.title"}`),
		AllowedApps: []string{"Google Chrome"},
	})
	if err != nil || !strings.Contains(evalResp.Text, `"Local App"`) {
		t.Fatalf("InvokeCUATool browser_eval failed: err=%v resp=%+v", err, evalResp)
	}

	shotResp, err := client.InvokeCUATool(context.Background(), mcpbridge.CUAToolRequest{
		Tool:        "ui_screenshot",
		Arguments:   json.RawMessage(`{"window_id":101}`),
		AllowedApps: []string{"Google Chrome"},
	})
	if err != nil {
		t.Fatalf("InvokeCUATool ui_screenshot: %v", err)
	}
	if len(shotResp.Images) != 1 || shotResp.Images[0].MimeType != "image/png" || shotResp.Images[0].Data == "" {
		t.Fatalf("expected 1 PNG image in ui_screenshot response, got %+v", shotResp)
	}

	// 5. Client-side BackgroundOnly=true is enforced on the host CUA server even when gbx serve isn't background-only.
	if _, err := client.InvokeCUATool(context.Background(), mcpbridge.CUAToolRequest{
		Tool:           "ui_act",
		Arguments:      json.RawMessage(`{"window_id":101,"action":"activate"}`),
		BackgroundOnly: true,
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "background") {
		t.Fatalf("expected BackgroundOnly=true to reject foreground activate, got %v", err)
	}

	// 6. --no-computer-use (ComputerUse=false) disables mcpCUA cleanly.
	disabledSrv, err := New(Config{
		Workspaces:  []string{t.TempDir()},
		StoreRoot:   t.TempDir(),
		Token:       "tok2",
		ComputerUse: false,
	})
	if err != nil {
		t.Fatalf("webui.New disabled: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = disabledSrv.Close(ctx)
	})
	tsDisabled := httptest.NewServer(disabledSrv.Handler())
	t.Cleanup(tsDisabled.Close)
	disClient, _ := mcpbridge.NewRemoteHTTPClient(tsDisabled.URL, "tok2")
	defer disClient.Close()
	if err := disClient.ProbeCUA(context.Background()); err == nil {
		t.Fatal("expected ProbeCUA to fail when ComputerUse=false")
	}

	// 7. Explicit `gbx serve --socket` serves /api/mcp/cua over Unix socket.
	if runtime.GOOS != "windows" {
		shortDir, err := os.MkdirTemp("", "gbx-cua-sock")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(shortDir) })
		sockSrv, err := New(Config{
			Workspaces:            []string{t.TempDir()},
			StoreRoot:             t.TempDir(),
			ComputerUse:           true,
			AllowedApps:           []string{"Google Chrome", "Safari"},
			MCPCUABackend:         fakeCUA,
			MCPBrowserPageBackend: fakeBrowser,
		})
		if err != nil {
			t.Fatalf("webui.New socket: %v", err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = sockSrv.Close(ctx)
		})
		sockPath := filepath.Join(shortDir, "gbx.sock")
		listener, err := ListenUnix(sockPath)
		if err != nil {
			t.Fatalf("ListenUnix: %v", err)
		}
		bridgeSrv := &http.Server{Handler: sockSrv.Handler()}
		go func() { _ = bridgeSrv.Serve(listener) }()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = bridgeSrv.Shutdown(ctx)
		})

		uClient, err := mcpbridge.NewRemoteUnixClient(sockPath, "")
		if err != nil {
			t.Fatal(err)
		}
		defer uClient.Close()
		if err := uClient.ProbeCUA(context.Background()); err != nil {
			t.Fatalf("unix ProbeCUA: %v", err)
		}
		uResp, err := uClient.InvokeCUATool(context.Background(), mcpbridge.CUAToolRequest{
			Tool:      "browser_read_page",
			Arguments: json.RawMessage(`{"list_tabs":true}`),
		})
		if err != nil || !strings.Contains(uResp.Text, "http://127.0.0.1:3000/") {
			t.Fatalf("unix browser_read_page failed: err=%v resp=%+v", err, uResp)
		}
	}
}
