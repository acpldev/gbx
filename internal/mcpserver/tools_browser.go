package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	defaultBrowserMaxChars   = 32000
	minBrowserMaxChars       = 200
	maxBrowserMaxChars       = 200000
	maxBrowserSelectorLength = 1024
	maxBrowserScriptLength   = 65536
)

// BrowserFamily identifies the AppleScript dictionary family used by a browser.
type BrowserFamily string

const (
	BrowserFamilyChromium BrowserFamily = "chromium"
	BrowserFamilySafari   BrowserFamily = "safari"
)

// BrowserSpec describes an allowlisted macOS desktop browser supported by
// AppleScript / JXA page reading and JavaScript evaluation.
type BrowserSpec struct {
	AppName  string        `json:"app_name"`
	BundleID string        `json:"bundle_id"`
	Family   BrowserFamily `json:"family"`
	aliases  []string
}

var supportedBrowsers = []BrowserSpec{
	{
		AppName:  "Google Chrome",
		BundleID: "com.google.Chrome",
		Family:   BrowserFamilyChromium,
		aliases:  []string{"chrome", "google chrome", "google-chrome"},
	},
	{
		AppName:  "Safari",
		BundleID: "com.apple.Safari",
		Family:   BrowserFamilySafari,
		aliases:  []string{"safari"},
	},
	{
		AppName:  "Arc",
		BundleID: "company.thebrowser.Browser",
		Family:   BrowserFamilyChromium,
		aliases:  []string{"arc"},
	},
	{
		AppName:  "Brave Browser",
		BundleID: "com.brave.Browser",
		Family:   BrowserFamilyChromium,
		aliases:  []string{"brave", "brave browser"},
	},
	{
		AppName:  "Microsoft Edge",
		BundleID: "com.microsoft.edgemac",
		Family:   BrowserFamilyChromium,
		aliases:  []string{"edge", "microsoft edge", "msedge"},
	},
	{
		AppName:  "Google Chrome Canary",
		BundleID: "com.google.Chrome.canary",
		Family:   BrowserFamilyChromium,
		aliases:  []string{"canary", "chrome canary", "google chrome canary"},
	},
	{
		AppName:  "Chromium",
		BundleID: "org.chromium.Chromium",
		Family:   BrowserFamilyChromium,
		aliases:  []string{"chromium"},
	},
	{
		AppName:  "Vivaldi",
		BundleID: "com.vivaldi.Vivaldi",
		Family:   BrowserFamilyChromium,
		aliases:  []string{"vivaldi"},
	},
	{
		AppName:  "Opera",
		BundleID: "com.operasoftware.Opera",
		Family:   BrowserFamilyChromium,
		aliases:  []string{"opera"},
	},
	{
		AppName:  "Safari Technology Preview",
		BundleID: "com.apple.SafariTechnologyPreview",
		Family:   BrowserFamilySafari,
		aliases:  []string{"safari technology preview", "safari tp", "stp"},
	},
	{
		AppName:  "Orion",
		BundleID: "com.kagi.kagimacOS",
		Family:   BrowserFamilySafari,
		aliases:  []string{"orion"},
	},
}

func resolveBrowserSpec(raw string) (BrowserSpec, bool) {
	q := strings.ToLower(strings.TrimSpace(raw))
	if q == "" {
		return BrowserSpec{}, false
	}
	for _, spec := range supportedBrowsers {
		if strings.ToLower(spec.AppName) == q || strings.ToLower(spec.BundleID) == q {
			return spec, true
		}
		for _, alias := range spec.aliases {
			if alias == q {
				return spec, true
			}
		}
	}
	return BrowserSpec{}, false
}

func supportedBrowserNames() string {
	names := make([]string, 0, len(supportedBrowsers))
	for _, spec := range supportedBrowsers {
		names = append(names, spec.AppName)
	}
	return strings.Join(names, ", ")
}

// BrowserPageBackend reads open desktop browser tabs and rendered webpage
// content via platform scripting (macOS AppleScript / JXA). Tests inject a mock.
type BrowserPageBackend interface {
	ReadPage(ctx context.Context, req BrowserReadPageRequest) (BrowserReadPageResult, error)
}

// BrowserEvalBackend is optionally implemented alongside BrowserPageBackend to
// execute guarded in-page JavaScript against a pinned browser tab.
type BrowserEvalBackend interface {
	EvalJS(ctx context.Context, req BrowserEvalRequest) (BrowserEvalResult, error)
}

// BrowserWindowBounds describes a browser window's global logical screen rectangle.
type BrowserWindowBounds struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// BrowserWindowHint provides cached macOS AX/CGWindow metadata to help correlate
// ui_list_windows window_id values with AppleScript browser windows.
type BrowserWindowHint struct {
	WindowID int                  `json:"window_id"`
	BundleID string               `json:"bundle_id,omitempty"`
	App      string               `json:"app,omitempty"`
	Title    string               `json:"title,omitempty"`
	Bounds   *BrowserWindowBounds `json:"bounds,omitempty"`
	ZOrder   int                  `json:"z_order,omitempty"`
}

// BrowserWindowInfo summarizes one open browser window and maps its AX/CG
// window_id (from ui_list_windows) to its stable AppleScript browser_window_id.
type BrowserWindowInfo struct {
	WindowID        int                  `json:"window_id,omitempty"`
	BrowserWindowID string               `json:"browser_window_id,omitempty"`
	WindowIndex     int                  `json:"window_index"`
	Title           string               `json:"title,omitempty"`
	Bounds          *BrowserWindowBounds `json:"bounds,omitempty"`
	TabCount        int                  `json:"tab_count"`
	ActiveTabIndex  int                  `json:"active_tab_index,omitempty"`
	ActiveTabID     string               `json:"active_tab_id,omitempty"`
}

// BrowserTabInfo describes one open tab in a desktop browser window.
type BrowserTabInfo struct {
	WindowID        int    `json:"window_id,omitempty"`
	BrowserWindowID string `json:"browser_window_id,omitempty"`
	WindowIndex     int    `json:"window_index"`
	TabID           string `json:"tab_id,omitempty"`
	TabIndex        int    `json:"tab_index"`
	Active          bool   `json:"active"`
	Title           string `json:"title"`
	URL             string `json:"url"`
}

// BrowserPageLink describes a hyperlink extracted from a webpage.
type BrowserPageLink struct {
	Text string `json:"text"`
	Href string `json:"href"`
}

// BrowserReadPageRequest is the normalized request passed to BrowserPageBackend.
type BrowserReadPageRequest struct {
	Candidates            []BrowserSpec       `json:"candidates"`
	Explicit              bool                `json:"explicit"`
	WindowID              int                 `json:"window_id,omitempty"`
	BrowserWindowID       string              `json:"browser_window_id,omitempty"`
	WindowIndex           int                 `json:"window_index,omitempty"`
	TabID                 string              `json:"tab_id,omitempty"`
	TabIndex              int                 `json:"tab_index,omitempty"`
	URLContains           string              `json:"url_contains,omitempty"`
	TitleContains         string              `json:"title_contains,omitempty"`
	ExpectedURLContains   string              `json:"expected_url_contains,omitempty"`
	ExpectedTitleContains string              `json:"expected_title_contains,omitempty"`
	WindowHints           []BrowserWindowHint `json:"window_hints,omitempty"`
	Selector              string              `json:"selector,omitempty"`
	Format                string              `json:"format"`
	MaxChars              int                 `json:"max_chars"`
	Offset                int                 `json:"offset"`
	IncludeLinks          bool                `json:"include_links"`
	ListTabs              bool                `json:"list_tabs"`
}

// BrowserReadPageResult is the structured JSON response for browser_read_page.
type BrowserReadPageResult struct {
	Browser         string              `json:"browser"`
	BundleID        string              `json:"bundle_id"`
	WindowID        int                 `json:"window_id,omitempty"`
	BrowserWindowID string              `json:"browser_window_id,omitempty"`
	WindowIndex     int                 `json:"window_index,omitempty"`
	TabID           string              `json:"tab_id,omitempty"`
	TabIndex        int                 `json:"tab_index,omitempty"`
	Active          *bool               `json:"active,omitempty"`
	Title           string              `json:"title,omitempty"`
	URL             string              `json:"url,omitempty"`
	Format          string              `json:"format,omitempty"`
	Selector        string              `json:"selector,omitempty"`
	MatchedCount    *int                `json:"matched_count,omitempty"`
	Content         string              `json:"content,omitempty"`
	TotalChars      int                 `json:"total_chars,omitempty"`
	Offset          int                 `json:"offset,omitempty"`
	ReturnedChars   int                 `json:"returned_chars,omitempty"`
	Truncated       bool                `json:"truncated,omitempty"`
	SourceTruncated bool                `json:"source_truncated,omitempty"`
	NextOffset      *int                `json:"next_offset,omitempty"`
	Links           []BrowserPageLink   `json:"links,omitempty"`
	Windows         []BrowserWindowInfo `json:"windows,omitempty"`
	Tabs            []BrowserTabInfo    `json:"tabs,omitempty"`
	TabCount        int                 `json:"tab_count,omitempty"`
	Fallback        string              `json:"fallback,omitempty"`
	Hint            string              `json:"hint,omitempty"`
}

// BrowserEvalRequest is the normalized request passed to BrowserEvalBackend.
type BrowserEvalRequest struct {
	Candidates            []BrowserSpec       `json:"candidates"`
	Explicit              bool                `json:"explicit"`
	WindowID              int                 `json:"window_id,omitempty"`
	BrowserWindowID       string              `json:"browser_window_id,omitempty"`
	WindowIndex           int                 `json:"window_index,omitempty"`
	TabID                 string              `json:"tab_id,omitempty"`
	TabIndex              int                 `json:"tab_index,omitempty"`
	URLContains           string              `json:"url_contains,omitempty"`
	TitleContains         string              `json:"title_contains,omitempty"`
	ExpectedURLContains   string              `json:"expected_url_contains,omitempty"`
	ExpectedTitleContains string              `json:"expected_title_contains,omitempty"`
	AllowActiveTab        bool                `json:"allow_active_tab,omitempty"`
	WindowHints           []BrowserWindowHint `json:"window_hints,omitempty"`
	Script                string              `json:"script"`
	MaxChars              int                 `json:"max_chars"`
}

// BrowserEvalResult is the structured JSON response for browser_eval.
type BrowserEvalResult struct {
	Browser         string `json:"browser"`
	BundleID        string `json:"bundle_id"`
	WindowID        int    `json:"window_id,omitempty"`
	BrowserWindowID string `json:"browser_window_id,omitempty"`
	WindowIndex     int    `json:"window_index,omitempty"`
	TabID           string `json:"tab_id,omitempty"`
	TabIndex        int    `json:"tab_index,omitempty"`
	Active          bool   `json:"active"`
	Title           string `json:"title,omitempty"`
	URL             string `json:"url,omitempty"`
	ResultType      string `json:"result_type"`
	Value           any    `json:"value,omitempty"`
	Raw             string `json:"raw,omitempty"`
	TotalChars      int    `json:"total_chars,omitempty"`
	Truncated       bool   `json:"truncated,omitempty"`
	Warning         string `json:"warning,omitempty"`
	Hint            string `json:"hint,omitempty"`
}

type browserReadPageArgs struct {
	Browser               string `json:"browser"`
	WindowID              *int   `json:"window_id"`
	BrowserWindowID       string `json:"browser_window_id"`
	WindowIndex           *int   `json:"window_index"`
	TabID                 string `json:"tab_id"`
	TabIndex              *int   `json:"tab_index"`
	URLContains           string `json:"url_contains"`
	TitleContains         string `json:"title_contains"`
	ExpectedURLContains   string `json:"expected_url_contains"`
	ExpectedTitleContains string `json:"expected_title_contains"`
	Selector              string `json:"selector"`
	Format                string `json:"format"`
	MaxChars              *int   `json:"max_chars"`
	Offset                *int   `json:"offset"`
	IncludeLinks          *bool  `json:"include_links"`
	ListTabs              bool   `json:"list_tabs"`
}

type browserEvalArgs struct {
	Browser               string `json:"browser"`
	WindowID              *int   `json:"window_id"`
	BrowserWindowID       string `json:"browser_window_id"`
	WindowIndex           *int   `json:"window_index"`
	TabID                 string `json:"tab_id"`
	TabIndex              *int   `json:"tab_index"`
	URLContains           string `json:"url_contains"`
	TitleContains         string `json:"title_contains"`
	ExpectedURLContains   string `json:"expected_url_contains"`
	ExpectedTitleContains string `json:"expected_title_contains"`
	AllowActiveTab        bool   `json:"allow_active_tab"`
	Script                string `json:"script"`
	MaxChars              *int   `json:"max_chars"`
}

func (s *Server) registerBrowserTools() {
	s.addTool(ToolDef{
		Name:        "browser_read_page",
		Description: "Read rendered webpage content (text, markdown, or HTML) or list open windows and tabs from a running macOS desktop browser (Google Chrome, Safari, Arc, Brave, Edge, Chromium, Vivaldi, Opera, Orion) in the background via AppleScript without stealing focus or mutating the page. Automatically correlates macOS AX/CG window_id (from ui_list_windows) with AppleScript browser_window_id and stable Chromium tab_id, so you can target windows/tabs by window_id, browser_window_id, tab_id, or url_contains without index drift, and verify expected_url_contains before reading. Redacts password inputs and never reads cookies or storage. Requires 'Allow JavaScript from Apple Events' in Chrome/Chromium (or Safari Develop menu; Safari text mode falls back to native tab text, and list_tabs=true never needs JavaScript).",
		InputSchema: objectSchema(map[string]JSONSchema{
			"browser": {
				Type:        "string",
				Description: "Optional target browser name or bundle ID (e.g. 'Google Chrome', 'chrome', 'Safari', 'Arc', 'Brave Browser', 'Microsoft Edge'). Omit to auto-detect from window_id or the frontmost running supported browser.",
			},
			"window_id": {
				Type:        "integer",
				Description: "Optional macOS AX / CGWindowID from ui_list_windows (e.g. 122408). Stable even when new browser windows open; automatically identifies the owning browser and correlates to its AppleScript window.",
			},
			"browser_window_id": {
				Type:        "string",
				Description: "Optional stable AppleScript window ID (e.g. Chrome '93001297', returned by browser_read_page list_tabs=true). Immune to window_index drift when new windows open.",
			},
			"window_index": {
				Type:        "integer",
				Description: "Optional 1-based AppleScript window index (can drift when new windows open; prefer window_id or browser_window_id for multi-window stability).",
			},
			"tab_id": {
				Type:        "string",
				Description: "Optional stable Chromium AppleScript tab ID (returned by browser_read_page list_tabs=true). Immune to tab_index drift and active-tab switching.",
			},
			"tab_index": {
				Type:        "integer",
				Description: "Optional 1-based tab index inside the target window (default: active/current tab; prefer tab_id or url_contains for stability).",
			},
			"url_contains": {
				Type:        "string",
				Description: "Optional case-insensitive substring to locate a matching tab by URL (or filter tabs when list_tabs=true).",
			},
			"title_contains": {
				Type:        "string",
				Description: "Optional case-insensitive substring to locate a matching tab by title (or filter tabs when list_tabs=true).",
			},
			"expected_url_contains": {
				Type:        "string",
				Description: "Optional pre-read safety guard: abort with a clear error (reporting actual tab URL/title/IDs) before executing JavaScript if the resolved tab's URL does not contain this case-insensitive substring.",
			},
			"expected_title_contains": {
				Type:        "string",
				Description: "Optional pre-read safety guard: abort before executing JavaScript if the resolved tab's title does not contain this case-insensitive substring.",
			},
			"selector": {
				Type:        "string",
				Description: "Optional CSS selector to extract content from matching elements instead of the entire page (e.g. 'main', 'article', '#content').",
			},
			"format": {
				Type:        "string",
				Description: "Output content format: 'text' (default, clean visible text), 'markdown' (structured headings/links/lists/tables), or 'html' (sanitized DOM HTML with password values redacted).",
				Enum:        []string{"text", "markdown", "html"},
			},
			"max_chars": {
				Type:        "integer",
				Description: "Maximum characters returned in content (default 32000, range 200-200000).",
			},
			"offset": {
				Type:        "integer",
				Description: "Character offset into extracted content for paginated reading of long pages (default 0).",
			},
			"include_links": {
				Type:        "boolean",
				Description: "Also extract up to 100 unique page links [{text, href}] (default false).",
			},
			"list_tabs": {
				Type:        "boolean",
				Description: "List open windows (mapping AX window_id to AppleScript browser_window_id and bounds) and tabs (window_id, browser_window_id, window_index, tab_id, tab_index, active, title, url) without executing JavaScript in any tab (default false).",
			},
		}),
		Annotations: readOnlyAnnotations("Read Browser Page"),
	}, s.toolBrowserReadPage)

	s.addTool(ToolDef{
		Name:        "browser_eval",
		Description: "Evaluate synchronous JavaScript in a pinned macOS desktop browser tab in the background via AppleScript without stealing focus (works under --background-only). Supports stable targeting by macOS AX window_id (from ui_list_windows), AppleScript browser_window_id, Chromium tab_id, url_contains, or title_contains, and refuses to run blindly against an unverified active tab unless you pass a tab target, expected_url_contains/expected_title_contains guard, or explicit allow_active_tab=true. Always verifies expected_url_contains/expected_title_contains before executing JS, wraps expressions or function bodies in a CSP-safe IIFE (no eval/new Function in the page), and returns full tab provenance (window_id, browser_window_id, tab_id, url, title) alongside the serialized result. Requires 'Allow JavaScript from Apple Events' in Chrome/Chromium or Safari Develop menu.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"script": {
				Type:        "string",
				Description: "Synchronous JavaScript expression (e.g. 'document.title', '({w: innerWidth, h: innerHeight})') or function body with 'return' (e.g. 'const el = document.querySelector(\"textarea\"); return el ? el.value : null;'). Runs inside a CSP-safe IIFE without polluting globals.",
			},
			"browser": {
				Type:        "string",
				Description: "Optional target browser name or bundle ID (e.g. 'Google Chrome', 'Safari'). Omit to auto-detect from window_id or across permitted running browsers.",
			},
			"window_id": {
				Type:        "integer",
				Description: "Optional macOS AX / CGWindowID from ui_list_windows (e.g. 122408). Stable across new window opens; automatically correlates to the browser's AppleScript window.",
			},
			"browser_window_id": {
				Type:        "string",
				Description: "Optional stable AppleScript window ID (e.g. Chrome '93001297', returned by browser_read_page list_tabs=true).",
			},
			"window_index": {
				Type:        "integer",
				Description: "Optional 1-based AppleScript window index (prefer window_id or browser_window_id to avoid index drift).",
			},
			"tab_id": {
				Type:        "string",
				Description: "Optional stable Chromium AppleScript tab ID (returned by browser_read_page list_tabs=true). Preferred for multi-step JS automation against a specific tab.",
			},
			"tab_index": {
				Type:        "integer",
				Description: "Optional 1-based tab index inside the target window (pair with window_id or browser_window_id; prefer tab_id or url_contains).",
			},
			"url_contains": {
				Type:        "string",
				Description: "Optional case-insensitive substring to locate a matching tab by URL (searches background tabs too without activating them).",
			},
			"title_contains": {
				Type:        "string",
				Description: "Optional case-insensitive substring to locate a matching tab by title.",
			},
			"expected_url_contains": {
				Type:        "string",
				Description: "Pre-execution safety guard: abort BEFORE executing JS if the resolved tab's URL does not contain this case-insensitive substring (reports actual tab URL/title/IDs).",
			},
			"expected_title_contains": {
				Type:        "string",
				Description: "Pre-execution safety guard: abort BEFORE executing JS if the resolved tab's title does not contain this case-insensitive substring.",
			},
			"allow_active_tab": {
				Type:        "boolean",
				Description: "Explicit opt-in to execute against the active tab without tab_id, url_contains, title_contains, expected_url_contains, expected_title_contains, or pinned window+tab_index (default false; emits a warning echoing the actual URL/title).",
			},
			"max_chars": {
				Type:        "integer",
				Description: "Maximum serialized result length in characters (default 32000, range 200-200000).",
			},
		}, "script"),
		Annotations: mutatingAnnotations("Evaluate Browser JavaScript", true, false),
	}, s.toolBrowserEval)
}

func (s *Server) resolveBrowserCandidatesAndHints(browserArg string, windowID int) ([]BrowserSpec, bool, []BrowserWindowHint, error) {
	browserArg = strings.TrimSpace(browserArg)
	var candidates []BrowserSpec
	explicit := false
	if browserArg != "" {
		spec, ok := resolveBrowserSpec(browserArg)
		if !ok {
			return nil, false, nil, fmt.Errorf("unsupported browser %q; supported macOS browsers: %s", browserArg, supportedBrowserNames())
		}
		if !s.isAppAllowed(spec.AppName, spec.AppName, spec.BundleID) {
			return nil, false, nil, fmt.Errorf("application %q (%s) is not permitted by --allow-app (%s)", spec.AppName, spec.BundleID, strings.Join(s.allowedApps, ", "))
		}
		candidates = []BrowserSpec{spec}
		explicit = true
	} else {
		for _, spec := range supportedBrowsers {
			if s.isAppAllowed(spec.AppName, spec.AppName, spec.BundleID) {
				candidates = append(candidates, spec)
			}
		}
		if len(candidates) == 0 {
			return nil, false, nil, fmt.Errorf("no supported browser is permitted by --allow-app (%s)", strings.Join(s.allowedApps, ", "))
		}
	}

	gen := s.cuaGeneration()
	if windowID > 0 {
		if cached, ok := s.winCache.Lookup(gen, windowID); ok {
			if err := s.validateWindowAppPolicy(&cached); err != nil {
				return nil, false, nil, err
			}
			spec, matched := resolveBrowserSpec(cached.BundleID)
			if !matched {
				spec, matched = resolveBrowserSpec(cached.BundleName)
			}
			if !matched {
				spec, matched = resolveBrowserSpec(cached.App)
			}
			if !matched {
				return nil, false, nil, fmt.Errorf("window_id %d belongs to %q (%s), which is not a supported macOS browser (%s)", windowID, firstNonEmptyCUA(cached.App, cached.BundleName), cached.BundleID, supportedBrowserNames())
			}
			if explicit && !strings.EqualFold(candidates[0].BundleID, spec.BundleID) {
				return nil, false, nil, fmt.Errorf("window_id %d belongs to %s (%s), not requested browser %s", windowID, spec.AppName, spec.BundleID, candidates[0].AppName)
			}
			if !s.isAppAllowed(spec.AppName, spec.AppName, spec.BundleID) {
				return nil, false, nil, fmt.Errorf("application %q (%s) is not permitted by --allow-app (%s)", spec.AppName, spec.BundleID, strings.Join(s.allowedApps, ", "))
			}
			candidates = []BrowserSpec{spec}
			explicit = true
		}
	}

	bundleSet := make(map[string]bool, len(candidates))
	for _, spec := range candidates {
		bundleSet[strings.ToLower(spec.BundleID)] = true
	}
	cachedWins := s.winCache.SnapshotByBundleIDs(gen, bundleSet)
	var hints []BrowserWindowHint
	for _, w := range cachedWins {
		h := BrowserWindowHint{
			WindowID: w.WindowID,
			BundleID: w.BundleID,
			App:      firstNonEmptyCUA(w.App, w.BundleName),
			Title:    w.Title,
		}
		if w.Bounds.Width > 0 && w.Bounds.Height > 0 {
			h.Bounds = &BrowserWindowBounds{
				X:      w.Bounds.X,
				Y:      w.Bounds.Y,
				Width:  w.Bounds.Width,
				Height: w.Bounds.Height,
			}
		}
		if w.ZOrder != nil {
			h.ZOrder = *w.ZOrder
		}
		hints = append(hints, h)
	}
	return candidates, explicit, hints, nil
}

func normalizeBrowserMaxChars(raw *int) (int, error) {
	maxChars := defaultBrowserMaxChars
	if raw != nil {
		if *raw <= 0 {
			return 0, fmt.Errorf("max_chars must be a positive integer, got %d", *raw)
		}
		maxChars = *raw
		if maxChars < minBrowserMaxChars {
			maxChars = minBrowserMaxChars
		} else if maxChars > maxBrowserMaxChars {
			maxChars = maxBrowserMaxChars
		}
	}
	return maxChars, nil
}

func (s *Server) toolBrowserReadPage(ctx context.Context, raw json.RawMessage) (string, error) {
	if s.browserPage == nil {
		return "", errors.New("browser page reader backend is not initialized")
	}
	var args browserReadPageArgs
	if err := decodeStrictCUAArgs(raw, &args); err != nil {
		return "", err
	}
	if args.WindowID != nil && *args.WindowID <= 0 {
		return "", fmt.Errorf("window_id must be a positive integer, got %d", *args.WindowID)
	}
	if args.WindowIndex != nil && *args.WindowIndex <= 0 {
		return "", fmt.Errorf("window_index must be a positive 1-based integer, got %d", *args.WindowIndex)
	}
	if args.TabIndex != nil && *args.TabIndex <= 0 {
		return "", fmt.Errorf("tab_index must be a positive 1-based integer, got %d", *args.TabIndex)
	}
	if args.Offset != nil && *args.Offset < 0 {
		return "", fmt.Errorf("offset must be >= 0, got %d", *args.Offset)
	}
	maxChars, err := normalizeBrowserMaxChars(args.MaxChars)
	if err != nil {
		return "", err
	}

	format := strings.ToLower(strings.TrimSpace(args.Format))
	if format == "" {
		format = "text"
	}
	switch format {
	case "text", "markdown", "html":
	default:
		return "", fmt.Errorf("invalid format %q; expected 'text', 'markdown', or 'html'", args.Format)
	}

	selector := strings.TrimSpace(args.Selector)
	if len(selector) > maxBrowserSelectorLength {
		return "", fmt.Errorf("selector exceeds maximum length of %d characters", maxBrowserSelectorLength)
	}

	windowID := derefInt(args.WindowID)
	candidates, explicit, hints, err := s.resolveBrowserCandidatesAndHints(args.Browser, windowID)
	if err != nil {
		return "", err
	}

	req := BrowserReadPageRequest{
		Candidates:            candidates,
		Explicit:              explicit,
		WindowID:              windowID,
		BrowserWindowID:       strings.TrimSpace(args.BrowserWindowID),
		WindowIndex:           derefInt(args.WindowIndex),
		TabID:                 strings.TrimSpace(args.TabID),
		TabIndex:              derefInt(args.TabIndex),
		URLContains:           strings.TrimSpace(args.URLContains),
		TitleContains:         strings.TrimSpace(args.TitleContains),
		ExpectedURLContains:   strings.TrimSpace(args.ExpectedURLContains),
		ExpectedTitleContains: strings.TrimSpace(args.ExpectedTitleContains),
		WindowHints:           hints,
		Selector:              selector,
		Format:                format,
		MaxChars:              maxChars,
		Offset:                derefInt(args.Offset),
		IncludeLinks:          args.IncludeLinks != nil && *args.IncludeLinks,
		ListTabs:              args.ListTabs,
	}

	res, err := s.browserPage.ReadPage(ctx, req)
	if err != nil {
		return "", err
	}

	if req.ListTabs {
		if res.Tabs == nil {
			res.Tabs = []BrowserTabInfo{}
		}
		res.TabCount = len(res.Tabs)
		return marshalToolJSON(res)
	}

	if res.Format == "" {
		res.Format = req.Format
	}
	if req.Selector != "" && res.Selector == "" {
		res.Selector = req.Selector
	}
	applyBrowserContentPagination(&res, req.Offset, req.MaxChars)
	return marshalToolJSON(res)
}

func (s *Server) toolBrowserEval(ctx context.Context, raw json.RawMessage) (string, error) {
	if s.browserPage == nil {
		return "", errors.New("browser backend is not initialized")
	}
	evalBackend, ok := s.browserPage.(BrowserEvalBackend)
	if !ok {
		return "", errors.New("browser JavaScript evaluation (browser_eval) is not supported by the active backend")
	}
	var args browserEvalArgs
	if err := decodeStrictCUAArgs(raw, &args); err != nil {
		return "", err
	}
	script := strings.TrimSpace(args.Script)
	if script == "" {
		return "", errors.New("script is required and must be non-empty")
	}
	if len(script) > maxBrowserScriptLength {
		return "", fmt.Errorf("script exceeds maximum length of %d bytes", maxBrowserScriptLength)
	}
	if args.WindowID != nil && *args.WindowID <= 0 {
		return "", fmt.Errorf("window_id must be a positive integer, got %d", *args.WindowID)
	}
	if args.WindowIndex != nil && *args.WindowIndex <= 0 {
		return "", fmt.Errorf("window_index must be a positive 1-based integer, got %d", *args.WindowIndex)
	}
	if args.TabIndex != nil && *args.TabIndex <= 0 {
		return "", fmt.Errorf("tab_index must be a positive 1-based integer, got %d", *args.TabIndex)
	}
	maxChars, err := normalizeBrowserMaxChars(args.MaxChars)
	if err != nil {
		return "", err
	}

	windowID := derefInt(args.WindowID)
	browserWinID := strings.TrimSpace(args.BrowserWindowID)
	windowIdx := derefInt(args.WindowIndex)
	tabID := strings.TrimSpace(args.TabID)
	tabIdx := derefInt(args.TabIndex)
	urlContains := strings.TrimSpace(args.URLContains)
	titleContains := strings.TrimSpace(args.TitleContains)
	expectedURL := strings.TrimSpace(args.ExpectedURLContains)
	expectedTitle := strings.TrimSpace(args.ExpectedTitleContains)

	hasWindowPin := windowID > 0 || browserWinID != "" || windowIdx > 0
	hasExplicitTabTarget := tabID != "" || urlContains != "" || titleContains != "" || (tabIdx > 0 && hasWindowPin)
	hasPreExecGuard := expectedURL != "" || expectedTitle != ""

	// Anti-footgun guard: never silently execute JS against an unverified active tab.
	if !hasExplicitTabTarget && !hasPreExecGuard && !args.AllowActiveTab {
		return "", errors.New("browser_eval refuses to execute blindly against an unverified active tab; specify tab_id, url_contains, title_contains, expected_url_contains, expected_title_contains, window_id+tab_index, or set allow_active_tab=true explicitly")
	}

	candidates, explicit, hints, err := s.resolveBrowserCandidatesAndHints(args.Browser, windowID)
	if err != nil {
		return "", err
	}

	req := BrowserEvalRequest{
		Candidates:            candidates,
		Explicit:              explicit,
		WindowID:              windowID,
		BrowserWindowID:       browserWinID,
		WindowIndex:           windowIdx,
		TabID:                 tabID,
		TabIndex:              tabIdx,
		URLContains:           urlContains,
		TitleContains:         titleContains,
		ExpectedURLContains:   expectedURL,
		ExpectedTitleContains: expectedTitle,
		AllowActiveTab:        args.AllowActiveTab,
		WindowHints:           hints,
		Script:                script,
		MaxChars:              maxChars,
	}

	res, err := evalBackend.EvalJS(ctx, req)
	if err != nil {
		return "", err
	}
	if args.AllowActiveTab && !hasExplicitTabTarget && !hasPreExecGuard && res.Warning == "" {
		res.Warning = fmt.Sprintf("executed against active tab %q (%s) without tab_id or expected_url_contains guard; pass tab_id or expected_url_contains to prevent targeting the wrong tab", res.Title, res.URL)
	}
	return marshalToolJSON(res)
}

func applyBrowserContentPagination(res *BrowserReadPageResult, offset, maxChars int) {
	runes := []rune(res.Content)
	total := len(runes)
	res.TotalChars = total
	if offset < 0 {
		offset = 0
	}
	res.Offset = offset
	if maxChars <= 0 {
		maxChars = defaultBrowserMaxChars
	}
	if offset >= total {
		res.Content = ""
		res.ReturnedChars = 0
		res.Truncated = res.SourceTruncated
		res.NextOffset = nil
		return
	}
	end := offset + maxChars
	if end > total {
		end = total
	}
	res.Content = string(runes[offset:end])
	res.ReturnedChars = end - offset
	if end < total {
		res.Truncated = true
		next := end
		res.NextOffset = &next
	} else {
		res.Truncated = res.SourceTruncated
		res.NextOffset = nil
	}
}

func formatBrowserPageBackendError(code, browser, url, detail string) error {
	bName := strings.TrimSpace(browser)
	if bName == "" {
		bName = "browser"
	}
	detail = strings.TrimSpace(detail)
	switch code {
	case "not_running":
		return fmt.Errorf("%s is not running; open %s first or specify another running browser", bName, bName)
	case "no_browser_running":
		return errors.New("no running supported macOS browser with an open window found")
	case "no_windows":
		return fmt.Errorf("%s has no open browser windows with tabs", bName)
	case "window_not_found":
		if detail != "" {
			return errors.New(detail)
		}
		return fmt.Errorf("requested browser window not found in %s; call ui_list_windows or browser_read_page(list_tabs=true) to refresh", bName)
	case "window_not_permitted":
		if detail != "" {
			return errors.New(detail)
		}
		return fmt.Errorf("requested window does not belong to a permitted supported browser")
	case "automation_denied":
		return fmt.Errorf("macOS Automation permission denied for %s; grant permission in System Settings > Privacy & Security > Automation (%s)", bName, detail)
	case "js_disabled_chromium":
		return fmt.Errorf("%s has AppleScript JavaScript disabled; enable View > Developer > Allow JavaScript from Apple Events in %s (or call browser_read_page with list_tabs=true, or use ui_inspect)", bName, bName)
	case "js_disabled_safari":
		return fmt.Errorf("%s has AppleScript JavaScript disabled; enable Develop > Allow JavaScript from Apple Events in %s (or use format='text' without selector/include_links, or list_tabs=true)", bName, bName)
	case "internal_page":
		if url != "" {
			return fmt.Errorf("cannot script internal browser page %q in %s via AppleScript JavaScript; use ui_inspect or ui_screenshot instead", url, bName)
		}
		return fmt.Errorf("cannot script internal browser page in %s via AppleScript JavaScript; use ui_inspect or ui_screenshot instead", bName)
	case "tab_not_found":
		if detail != "" {
			return errors.New(detail)
		}
		return fmt.Errorf("no matching tab found in %s", bName)
	case "url_mismatch":
		if detail != "" {
			return errors.New(detail)
		}
		return fmt.Errorf("target tab URL %q in %s did not match expected_url_contains; JavaScript was not executed", url, bName)
	case "title_mismatch":
		if detail != "" {
			return errors.New(detail)
		}
		return fmt.Errorf("target tab title in %s did not match expected_title_contains; JavaScript was not executed", bName)
	case "selector_error":
		return fmt.Errorf("invalid CSS selector: %s", detail)
	case "syntax_error":
		return fmt.Errorf("invalid JavaScript syntax: %s", detail)
	case "eval_error":
		return fmt.Errorf("JavaScript error in %s (%s): %s", bName, url, detail)
	default:
		if detail != "" {
			return errors.New(detail)
		}
		return fmt.Errorf("failed to access browser page in %s", bName)
	}
}
