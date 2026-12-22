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
	mu      sync.Mutex
	calls   []mcpserver.BrowserReadPageRequest
	handler func(req mcpserver.BrowserReadPageRequest) (mcpserver.BrowserReadPageResult, error)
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
