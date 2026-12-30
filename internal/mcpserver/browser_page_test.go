package mcpserver_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/acpldev/gbx/internal/mcpserver"
)

type fakeBrowserPageBackend struct {
	mu          sync.Mutex
	calls       []mcpserver.BrowserReadPageRequest
	evalCalls   []mcpserver.BrowserEvalRequest
	handler     func(req mcpserver.BrowserReadPageRequest) (mcpserver.BrowserReadPageResult, error)
	evalHandler func(req mcpserver.BrowserEvalRequest) (mcpserver.BrowserEvalResult, error)
}

func (f *fakeBrowserPageBackend) EvalJS(_ context.Context, req mcpserver.BrowserEvalRequest) (mcpserver.BrowserEvalResult, error) {
	f.mu.Lock()
	f.evalCalls = append(f.evalCalls, req)
	h := f.evalHandler
	f.mu.Unlock()
	if h != nil {
		return h(req)
	}
	return mcpserver.BrowserEvalResult{
		Browser:         req.Candidates[0].AppName,
		BundleID:        req.Candidates[0].BundleID,
		WindowID:        req.WindowID,
		BrowserWindowID: "93001297",
		WindowIndex:     1,
		TabID:           "93001301",
		TabIndex:        1,
		Active:          true,
		Title:           "Local App",
		URL:             "http://localhost:3000/dashboard",
		ResultType:      "string",
		Value:           "Local App",
	}, nil
}

func (f *fakeBrowserPageBackend) ReadPage(_ context.Context, req mcpserver.BrowserReadPageRequest) (mcpserver.BrowserReadPageResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		return h(req)
	}
	return mcpserver.BrowserReadPageResult{
		Browser:     "Google Chrome",
		BundleID:    "com.google.Chrome",
		WindowIndex: 1,
		TabIndex:    1,
		Title:       "Example Docs",
		URL:         "https://example.com/docs",
		Format:      req.Format,
		Content:     "Hello from browser page",
	}, nil
}

func TestBrowserReadPageAllowAppValidationPaginationAndBatch(t *testing.T) {
	fb := &fakeBrowserPageBackend{
		handler: func(req mcpserver.BrowserReadPageRequest) (mcpserver.BrowserReadPageResult, error) {
			if req.ListTabs {
				return mcpserver.BrowserReadPageResult{
					Browser:  req.Candidates[0].AppName,
					BundleID: req.Candidates[0].BundleID,
					Tabs: []mcpserver.BrowserTabInfo{
						{WindowIndex: 1, TabIndex: 1, Active: true, Title: "Docs", URL: "https://example.com/docs"},
						{WindowIndex: 1, TabIndex: 2, Active: false, Title: "API", URL: "https://example.com/api"},
					},
				}, nil
			}
			matched := 1
			// 350 multi-byte runes to verify rune-accurate pagination.
			content := strings.Repeat("A", 120) + strings.Repeat("é", 130) + strings.Repeat("Z", 100)
			res := mcpserver.BrowserReadPageResult{
				Browser:      req.Candidates[0].AppName,
				BundleID:     req.Candidates[0].BundleID,
				WindowIndex:  1,
				TabIndex:     2,
				Title:        "API Reference",
				URL:          "https://example.com/api",
				Format:       req.Format,
				Selector:     req.Selector,
				MatchedCount: &matched,
				Content:      content,
			}
			if req.IncludeLinks {
				res.Links = []mcpserver.BrowserPageLink{
					{Text: "Home", Href: "https://example.com/"},
				}
			}
			return res, nil
		},
	}

	host := startTestServer(t, mcpserver.Config{
		ComputerUseOnly:    true,
		LockWorkspaces:     true,
		BackgroundOnly:     true,
		AllowedApps:        []string{"Google Chrome", "com.apple.Safari"},
		CUABackend:         &fakeCUABackend{},
		BrowserPageBackend: fb,
	}, nil)

	initResp := host.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})
	if initResp.Error != nil || !strings.Contains(string(initResp.Result), "browser_read_page") {
		t.Fatalf("expected browser_read_page in initialize instructions: err=%+v res=%s", initResp.Error, initResp.Result)
	}
	host.notify("notifications/initialized", nil)

	// 1. Disallowed browser rejected before hitting backend.
	if out, isErr := host.callTool("browser_read_page", map[string]any{"browser": "Arc"}); !isErr || !strings.Contains(out, "--allow-app") {
		t.Fatalf("expected --allow-app denial for Arc, got isErr=%v out=%s", isErr, out)
	}
	// Unknown browser rejected cleanly.
	if out, isErr := host.callTool("browser_read_page", map[string]any{"browser": "Terminal"}); !isErr || !strings.Contains(out, "unsupported browser") {
		t.Fatalf("expected unsupported browser error, got isErr=%v out=%s", isErr, out)
	}

	// 2. Strict typed validation rejects unknown fields and bad types/ranges.
	badPayloads := []map[string]any{
		{"unknown_field": 1},
		{"window_index": 0},
		{"tab_index": -2},
		{"offset": -1},
		{"max_chars": 0},
		{"format": "pdf"},
	}
	for _, payload := range badPayloads {
		if out, isErr := host.callTool("browser_read_page", payload); !isErr {
			t.Fatalf("expected validation error for %+v, got ok: %s", payload, out)
		}
	}

	// 3. Auto-detect passes ONLY allowed browsers to backend.
	out, isErr := host.callTool("browser_read_page", map[string]any{
		"format":        "markdown",
		"selector":      "main",
		"max_chars":     200,
		"offset":        0,
		"include_links": true,
	})
	if isErr {
		t.Fatalf("browser_read_page failed: %s", out)
	}
	var page1 mcpserver.BrowserReadPageResult
	if err := json.Unmarshal([]byte(out), &page1); err != nil {
		t.Fatalf("unmarshal page1: %v (%s)", err, out)
	}
	if page1.Browser != "Google Chrome" || page1.Format != "markdown" || page1.TotalChars != 350 || page1.ReturnedChars != 200 || !page1.Truncated || page1.NextOffset == nil || *page1.NextOffset != 200 {
		t.Fatalf("unexpected paginated page1: %+v", page1)
	}
	if len([]rune(page1.Content)) != 200 {
		t.Fatalf("expected 200 runes in page1 content, got %d", len([]rune(page1.Content)))
	}
	if len(page1.Links) != 1 || page1.Links[0].Href != "https://example.com/" {
		t.Fatalf("expected extracted links, got %+v", page1.Links)
	}

	fb.mu.Lock()
	if len(fb.calls) != 1 || len(fb.calls[0].Candidates) != 2 || fb.calls[0].Explicit {
		t.Fatalf("expected 2 allowed candidates for auto-detect, got %+v", fb.calls)
	}
	fb.mu.Unlock()

	// 4. Second page finishes cleanly with truncated=false and next_offset=nil.
	out2, isErr := host.callTool("browser_read_page", map[string]any{
		"browser":   "chrome",
		"max_chars": 200,
		"offset":    200,
	})
	if isErr {
		t.Fatalf("page2 failed: %s", out2)
	}
	var page2 mcpserver.BrowserReadPageResult
	if err := json.Unmarshal([]byte(out2), &page2); err != nil {
		t.Fatal(err)
	}
	if page2.ReturnedChars != 150 || page2.Truncated || page2.NextOffset != nil || page2.Offset != 200 {
		t.Fatalf("unexpected page2: %+v", page2)
	}

	// 5. list_tabs mode returns tab list and tab_count via read_batch as well.
	rbResp := host.call("tools/call", map[string]any{
		"name": "read_batch",
		"arguments": map[string]any{
			"steps": []map[string]any{
				{"tool": "browser_read_page", "args_json": `{"browser":"Safari","list_tabs":true}`},
			},
		},
	})
	if rbResp.Error != nil || !strings.Contains(string(rbResp.Result), `"tab_count":2`) || !strings.Contains(string(rbResp.Result), `"com.apple.Safari"`) {
		t.Fatalf("read_batch browser_read_page list_tabs failed: err=%+v res=%s", rbResp.Error, rbResp.Result)
	}
}

func TestBrowserReadPageDeniedWhenAllowAppExcludesAllBrowsers(t *testing.T) {
	fb := &fakeBrowserPageBackend{}
	host := startTestServer(t, mcpserver.Config{
		ComputerUseOnly:    true,
		LockWorkspaces:     true,
		AllowedApps:        []string{"Calculator"},
		CUABackend:         &fakeCUABackend{},
		BrowserPageBackend: fb,
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})

	out, isErr := host.callTool("browser_read_page", map[string]any{})
	if !isErr || !strings.Contains(out, "--allow-app") {
		t.Fatalf("expected --allow-app denial when no browsers are allowed, got isErr=%v out=%s", isErr, out)
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if len(fb.calls) != 0 {
		t.Fatalf("backend must not be called when --allow-app permits zero browsers, got %d calls", len(fb.calls))
	}
}

func TestBrowserEvalGuardsWindowIDMappingAndBatchEnforcement(t *testing.T) {
	fb := &fakeBrowserPageBackend{}
	cua := &fakeCUABackend{
		windows: []map[string]any{
			{
				"window_id": 122408, "pid": 500, "app": "Google Chrome", "bundle_name": "Google Chrome",
				"bundle_id": "com.google.Chrome", "title": "Local App - Google Chrome",
				"frontmost": true, "is_on_screen": true, "layer": 0, "display_scale": 2.0,
				"bounds": map[string]any{"x": 100, "y": 50, "width": 1280, "height": 800},
			},
			{
				"window_id": 999001, "pid": 600, "app": "Calculator", "bundle_name": "Calculator",
				"bundle_id": "com.apple.calculator", "title": "Calculator",
				"frontmost": false, "is_on_screen": true, "layer": 0, "display_scale": 2.0,
				"bounds": map[string]any{"x": 0, "y": 0, "width": 300, "height": 400},
			},
		},
	}

	host := startTestServer(t, mcpserver.Config{
		ComputerUseOnly:    true,
		LockWorkspaces:     true,
		BackgroundOnly:     true,
		AllowedApps:        []string{"Google Chrome", "Calculator"},
		CUABackend:         cua,
		BrowserPageBackend: fb,
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25"})

	// Prime s.winCache via ui_list_windows (matches real agent workflow).
	if out, isErr := host.callTool("ui_list_windows", map[string]any{}); isErr || !strings.Contains(out, "122408") {
		t.Fatalf("ui_list_windows failed: isErr=%v out=%s", isErr, out)
	}

	// 1. Blind active-tab eval without target/guard/allow_active_tab must be refused.
	if out, isErr := host.callTool("browser_eval", map[string]any{
		"script": "document.title",
	}); !isErr || !strings.Contains(out, "unverified active tab") {
		t.Fatalf("expected blind active-tab refusal, got isErr=%v out=%s", isErr, out)
	}
	if out, isErr := host.callTool("browser_eval", map[string]any{
		"window_id": 122408,
		"script":    "document.title",
	}); !isErr || !strings.Contains(out, "unverified active tab") {
		t.Fatalf("expected active-tab refusal even with window_id alone, got isErr=%v out=%s", isErr, out)
	}

	// 2. Non-browser cached window_id rejected before reaching browser backend.
	if out, isErr := host.callTool("browser_eval", map[string]any{
		"window_id":             999001,
		"expected_url_contains": "localhost",
		"script":                "document.title",
	}); !isErr || !strings.Contains(out, "not a supported macOS browser") {
		t.Fatalf("expected non-browser window_id rejection, got isErr=%v out=%s", isErr, out)
	}

	// 3. Passing AX window_id + expected_url_contains narrows candidates to Chrome and forwards WindowHints.
	out, isErr := host.callTool("browser_eval", map[string]any{
		"window_id":             122408,
		"expected_url_contains": "localhost:3000",
		"script":                "return document.title;",
	})
	if isErr {
		t.Fatalf("browser_eval with window_id + expected_url_contains failed: %s", out)
	}
	var evalRes mcpserver.BrowserEvalResult
	if err := json.Unmarshal([]byte(out), &evalRes); err != nil {
		t.Fatalf("unmarshal browser_eval result: %v (%s)", err, out)
	}
	if evalRes.WindowID != 122408 || evalRes.BrowserWindowID != "93001297" || evalRes.TabID != "93001301" || evalRes.Warning != "" {
		t.Fatalf("unexpected browser_eval result: %+v", evalRes)
	}
	fb.mu.Lock()
	if len(fb.evalCalls) != 1 || !fb.evalCalls[0].Explicit || fb.evalCalls[0].Candidates[0].BundleID != "com.google.Chrome" || len(fb.evalCalls[0].WindowHints) != 1 {
		t.Fatalf("expected Chrome candidate + 1 window hint, got %+v", fb.evalCalls)
	}
	fb.mu.Unlock()

	// 4. Explicit allow_active_tab=true succeeds AND emits a warning echoing actual URL/title.
	warnOut, isErr := host.callTool("browser_eval", map[string]any{
		"allow_active_tab": true,
		"script":           "location.href",
	})
	if isErr {
		t.Fatalf("browser_eval allow_active_tab failed: %s", warnOut)
	}
	var warnRes mcpserver.BrowserEvalResult
	if err := json.Unmarshal([]byte(warnOut), &warnRes); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warnRes.Warning, "localhost:3000/dashboard") || !strings.Contains(warnRes.Warning, "expected_url_contains") {
		t.Fatalf("expected active-tab warning echoing URL, got: %+v", warnRes)
	}

	// 5. browser_eval is mutating: rejected in read_batch, allowed in run_batch.
	if out, isErr := host.callTool("read_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "browser_eval", "arguments": map[string]any{"tab_id": "93001301", "script": "document.title"}},
		},
	}); !isErr {
		t.Fatalf("read_batch must reject mutating browser_eval, got ok: %s", out)
	}
	rbOut, isErr := host.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "browser_eval", "arguments": map[string]any{"tab_id": "93001301", "script": "document.title"}},
		},
	})
	if isErr || !strings.Contains(rbOut, `"completed_steps": 1`) {
		t.Fatalf("run_batch browser_eval failed: isErr=%v out=%s", isErr, rbOut)
	}

	// 6. browser_read_page forwards window_id, browser_window_id, tab_id, expected_url_contains.
	readOut, isErr := host.callTool("browser_read_page", map[string]any{
		"window_id":             122408,
		"browser_window_id":     "93001297",
		"tab_id":                "93001301",
		"expected_url_contains": "example.com",
	})
	if isErr {
		t.Fatalf("browser_read_page with stable IDs failed: %s", readOut)
	}
	fb.mu.Lock()
	if len(fb.calls) != 1 || fb.calls[0].WindowID != 122408 || fb.calls[0].BrowserWindowID != "93001297" || fb.calls[0].TabID != "93001301" || fb.calls[0].ExpectedURLContains != "example.com" {
		t.Fatalf("unexpected forwarded BrowserReadPageRequest: %+v", fb.calls)
	}
	fb.mu.Unlock()
}
