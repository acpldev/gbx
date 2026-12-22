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
)

// BrowserFamily identifies the AppleScript dictionary family used by a browser.
type BrowserFamily string

const (
	BrowserFamilyChromium BrowserFamily = "chromium"
	BrowserFamilySafari   BrowserFamily = "safari"
)

// BrowserSpec describes an allowlisted macOS desktop browser supported by
// AppleScript / JXA page reading.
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

// BrowserTabInfo describes one open tab in a desktop browser window.
type BrowserTabInfo struct {
	WindowIndex int    `json:"window_index"`
	TabIndex    int    `json:"tab_index"`
	Active      bool   `json:"active"`
	Title       string `json:"title"`
	URL         string `json:"url"`
}

// BrowserPageLink describes a hyperlink extracted from a webpage.
type BrowserPageLink struct {
	Text string `json:"text"`
	Href string `json:"href"`
}

// BrowserReadPageRequest is the normalized request passed to BrowserPageBackend.
type BrowserReadPageRequest struct {
	Candidates    []BrowserSpec `json:"candidates"`
	Explicit      bool          `json:"explicit"`
	WindowIndex   int           `json:"window_index,omitempty"`
	TabIndex      int           `json:"tab_index,omitempty"`
	URLContains   string        `json:"url_contains,omitempty"`
	TitleContains string        `json:"title_contains,omitempty"`
	Selector      string        `json:"selector,omitempty"`
	Format        string        `json:"format"`
	MaxChars      int           `json:"max_chars"`
	Offset        int           `json:"offset"`
	IncludeLinks  bool          `json:"include_links"`
	ListTabs      bool          `json:"list_tabs"`
}

// BrowserReadPageResult is the structured JSON response for browser_read_page.
type BrowserReadPageResult struct {
	Browser         string            `json:"browser"`
	BundleID        string            `json:"bundle_id"`
	WindowIndex     int               `json:"window_index,omitempty"`
	TabIndex        int               `json:"tab_index,omitempty"`
	Title           string            `json:"title,omitempty"`
	URL             string            `json:"url,omitempty"`
	Format          string            `json:"format,omitempty"`
	Selector        string            `json:"selector,omitempty"`
	MatchedCount    *int              `json:"matched_count,omitempty"`
	Content         string            `json:"content,omitempty"`
	TotalChars      int               `json:"total_chars,omitempty"`
	Offset          int               `json:"offset,omitempty"`
	ReturnedChars   int               `json:"returned_chars,omitempty"`
	Truncated       bool              `json:"truncated,omitempty"`
	SourceTruncated bool              `json:"source_truncated,omitempty"`
	NextOffset      *int              `json:"next_offset,omitempty"`
	Links           []BrowserPageLink `json:"links,omitempty"`
	Tabs            []BrowserTabInfo  `json:"tabs,omitempty"`
	TabCount        int               `json:"tab_count,omitempty"`
	Fallback        string            `json:"fallback,omitempty"`
	Hint            string            `json:"hint,omitempty"`
}

type browserReadPageArgs struct {
	Browser       string `json:"browser"`
	WindowIndex   *int   `json:"window_index"`
	TabIndex      *int   `json:"tab_index"`
	URLContains   string `json:"url_contains"`
	TitleContains string `json:"title_contains"`
	Selector      string `json:"selector"`
	Format        string `json:"format"`
	MaxChars      *int   `json:"max_chars"`
	Offset        *int   `json:"offset"`
	IncludeLinks  *bool  `json:"include_links"`
	ListTabs      bool   `json:"list_tabs"`
}

func (s *Server) registerBrowserTools() {
	s.addTool(ToolDef{
		Name:        "browser_read_page",
		Description: "Read rendered webpage content (text, markdown, or HTML) or list open tabs from a running macOS desktop browser (Google Chrome, Safari, Arc, Brave, Edge, Chromium, Vivaldi, Opera, Orion) in the background via AppleScript without stealing focus or mutating the page. Automatically redacts password inputs and never reads cookies or storage. Requires 'Allow JavaScript from Apple Events' in Chrome/Chromium (or Safari Develop menu; Safari text mode falls back to native tab text, and list_tabs=true never needs JavaScript).",
		InputSchema: objectSchema(map[string]JSONSchema{
			"browser": {
				Type:        "string",
				Description: "Optional target browser name or bundle ID (e.g. 'Google Chrome', 'chrome', 'Safari', 'Arc', 'Brave Browser', 'Microsoft Edge'). Omit to auto-detect the frontmost running supported browser.",
			},
			"window_index": {
				Type:        "integer",
				Description: "Optional 1-based browser window index (default: frontmost browser window with tabs).",
			},
			"tab_index": {
				Type:        "integer",
				Description: "Optional 1-based tab index inside the target window (default: active/current tab).",
			},
			"url_contains": {
				Type:        "string",
				Description: "Optional case-insensitive substring to locate a matching tab by URL (or filter tabs when list_tabs=true).",
			},
			"title_contains": {
				Type:        "string",
				Description: "Optional case-insensitive substring to locate a matching tab by title (or filter tabs when list_tabs=true).",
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
				Description: "List open windows and tabs (window_index, tab_index, active, title, url) without executing JavaScript in any tab (default false).",
			},
		}),
		Annotations: readOnlyAnnotations("Read Browser Page"),
	}, s.toolBrowserReadPage)
}

func (s *Server) toolBrowserReadPage(ctx context.Context, raw json.RawMessage) (string, error) {
	if s.browserPage == nil {
		return "", errors.New("browser page reader backend is not initialized")
	}
	var args browserReadPageArgs
	if err := decodeStrictCUAArgs(raw, &args); err != nil {
		return "", err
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

	maxChars := defaultBrowserMaxChars
	if args.MaxChars != nil {
		if *args.MaxChars <= 0 {
			return "", fmt.Errorf("max_chars must be a positive integer, got %d", *args.MaxChars)
		}
		maxChars = *args.MaxChars
		if maxChars < minBrowserMaxChars {
			maxChars = minBrowserMaxChars
		} else if maxChars > maxBrowserMaxChars {
			maxChars = maxBrowserMaxChars
		}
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

	browserArg := strings.TrimSpace(args.Browser)
	var candidates []BrowserSpec
	explicit := false
	if browserArg != "" {
		spec, ok := resolveBrowserSpec(browserArg)
		if !ok {
			return "", fmt.Errorf("unsupported browser %q; supported macOS browsers: %s", browserArg, supportedBrowserNames())
		}
		if !s.isAppAllowed(spec.AppName, spec.AppName, spec.BundleID) {
			return "", fmt.Errorf("application %q (%s) is not permitted by --allow-app (%s)", spec.AppName, spec.BundleID, strings.Join(s.allowedApps, ", "))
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
			return "", fmt.Errorf("no supported browser is permitted by --allow-app (%s)", strings.Join(s.allowedApps, ", "))
		}
	}

	req := BrowserReadPageRequest{
		Candidates:    candidates,
		Explicit:      explicit,
		WindowIndex:   derefInt(args.WindowIndex),
		TabIndex:      derefInt(args.TabIndex),
		URLContains:   strings.TrimSpace(args.URLContains),
		TitleContains: strings.TrimSpace(args.TitleContains),
		Selector:      selector,
		Format:        format,
		MaxChars:      maxChars,
		Offset:        derefInt(args.Offset),
		IncludeLinks:  args.IncludeLinks != nil && *args.IncludeLinks,
		ListTabs:      args.ListTabs,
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
	case "automation_denied":
		return fmt.Errorf("macOS Automation permission denied for %s; grant permission in System Settings > Privacy & Security > Automation (%s)", bName, detail)
	case "js_disabled_chromium":
		return fmt.Errorf("%s has AppleScript JavaScript disabled; enable View > Developer > Allow JavaScript from Apple Events in %s (or call browser_read_page with list_tabs=true, or use ui_inspect)", bName, bName)
	case "js_disabled_safari":
		return fmt.Errorf("%s has AppleScript JavaScript disabled; enable Develop > Allow JavaScript from Apple Events in %s (or use format='text' without selector/include_links, or list_tabs=true)", bName, bName)
	case "internal_page":
		if url != "" {
			return fmt.Errorf("cannot read DOM of internal browser page %q in %s via AppleScript JavaScript; use ui_inspect or ui_screenshot instead", url, bName)
		}
		return fmt.Errorf("cannot read DOM of internal browser page in %s via AppleScript JavaScript; use ui_inspect or ui_screenshot instead", bName)
	case "tab_not_found":
		if detail != "" {
			return errors.New(detail)
		}
		return fmt.Errorf("no matching tab found in %s", bName)
	case "selector_error":
		return fmt.Errorf("invalid CSS selector: %s", detail)
	default:
		if detail != "" {
			return errors.New(detail)
		}
		return fmt.Errorf("failed to read browser page from %s", bName)
	}
}
