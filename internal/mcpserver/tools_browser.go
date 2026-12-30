package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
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

// BrowserTabBackend is optionally implemented alongside BrowserPageBackend to
// open, activate, navigate, reload, go back/forward, and close browser tabs.
type BrowserTabBackend interface {
	TabAction(ctx context.Context, req BrowserTabRequest) (BrowserTabResult, error)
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
	Backend               string              `json:"backend,omitempty"`
	CDPURL                string              `json:"cdp_url,omitempty"`
	TargetID              string              `json:"target_id,omitempty"`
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
	Backend         string              `json:"backend,omitempty"`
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
	Backend               string              `json:"backend,omitempty"`
	CDPURL                string              `json:"cdp_url,omitempty"`
	TargetID              string              `json:"target_id,omitempty"`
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
	Backend         string `json:"backend,omitempty"`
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

// BrowserTabRequest is the normalized request for browser_tab.
type BrowserTabRequest struct {
	Action                string              `json:"action"`
	Browser               string              `json:"browser,omitempty"`
	Backend               string              `json:"backend,omitempty"`
	CDPURL                string              `json:"cdp_url,omitempty"`
	TargetID              string              `json:"target_id,omitempty"`
	Candidates            []BrowserSpec       `json:"candidates,omitempty"`
	Explicit              bool                `json:"explicit,omitempty"`
	WindowID              int                 `json:"window_id,omitempty"`
	BrowserWindowID       string              `json:"browser_window_id,omitempty"`
	WindowIndex           int                 `json:"window_index,omitempty"`
	TabID                 string              `json:"tab_id,omitempty"`
	TabIndex              int                 `json:"tab_index,omitempty"`
	URL                   string              `json:"url,omitempty"`
	Active                *bool               `json:"active,omitempty"`
	IgnoreCache           bool                `json:"ignore_cache,omitempty"`
	WaitUntil             string              `json:"wait_until,omitempty"`
	TimeoutMS             int                 `json:"timeout_ms,omitempty"`
	AutoLaunch            bool                `json:"auto_launch,omitempty"`
	URLContains           string              `json:"url_contains,omitempty"`
	TitleContains         string              `json:"title_contains,omitempty"`
	ExpectedURLContains   string              `json:"expected_url_contains,omitempty"`
	ExpectedTitleContains string              `json:"expected_title_contains,omitempty"`
	AllowActiveTab        bool                `json:"allow_active_tab,omitempty"`
	WindowHints           []BrowserWindowHint `json:"window_hints,omitempty"`
}

// BrowserTabResult is the structured JSON response for browser_tab.
type BrowserTabResult struct {
	Action          string `json:"action"`
	Backend         string `json:"backend,omitempty"`
	Browser         string `json:"browser"`
	BundleID        string `json:"bundle_id"`
	WindowID        int    `json:"window_id,omitempty"`
	BrowserWindowID string `json:"browser_window_id,omitempty"`
	WindowIndex     int    `json:"window_index,omitempty"`
	TabID           string `json:"tab_id,omitempty"`
	TargetID        string `json:"target_id,omitempty"`
	TabIndex        int    `json:"tab_index,omitempty"`
	Active          bool   `json:"active"`
	Closed          bool   `json:"closed,omitempty"`
	Title           string `json:"title,omitempty"`
	URL             string `json:"url,omitempty"`
	Warning         string `json:"warning,omitempty"`
	Hint            string `json:"hint,omitempty"`
}

// BrowserCDPTargetSummary summarizes one debuggable target in a CDP browser.
type BrowserCDPTargetSummary struct {
	TargetID     string `json:"target_id"`
	Type         string `json:"type"`
	Title        string `json:"title"`
	URL          string `json:"url"`
	Attached     bool   `json:"attached"`
	ConsoleCount int    `json:"console_count,omitempty"`
	NetworkCount int    `json:"network_count,omitempty"`
}

// BrowserCDPRequest is the normalized request for browser_cdp.
type BrowserCDPRequest struct {
	Action                string         `json:"action"`
	CDPURL                string         `json:"cdp_url,omitempty"`
	Browser               string         `json:"browser,omitempty"`
	AutoLaunch            bool           `json:"auto_launch,omitempty"`
	Headless              *bool          `json:"headless,omitempty"`
	Ephemeral             bool           `json:"ephemeral,omitempty"`
	UserDataDir           string         `json:"user_data_dir,omitempty"`
	URL                   string         `json:"url,omitempty"`
	TargetID              string         `json:"target_id,omitempty"`
	TabID                 string         `json:"tab_id,omitempty"`
	TabIndex              int            `json:"tab_index,omitempty"`
	URLContains           string         `json:"url_contains,omitempty"`
	TitleContains         string         `json:"title_contains,omitempty"`
	ExpectedURLContains   string         `json:"expected_url_contains,omitempty"`
	ExpectedTitleContains string         `json:"expected_title_contains,omitempty"`
	IncludeAllTargets     bool           `json:"include_all_targets,omitempty"`
	Level                 string         `json:"level,omitempty"`
	Contains              string         `json:"contains,omitempty"`
	Limit                 int            `json:"limit,omitempty"`
	Clear                 *bool          `json:"clear,omitempty"`
	ClearLogs             bool           `json:"-"`
	RequestID             string         `json:"request_id,omitempty"`
	IncludeBody           bool           `json:"include_body,omitempty"`
	IncludeHeaders        bool           `json:"include_headers,omitempty"`
	NetworkURLContains    string         `json:"network_url_contains,omitempty"`
	MethodFilter          string         `json:"method_filter,omitempty"`
	ResourceType          string         `json:"resource_type,omitempty"`
	StatusMin             int            `json:"status_min,omitempty"`
	StatusMax             int            `json:"status_max,omitempty"`
	FailedOnly            bool           `json:"failed_only,omitempty"`
	Script                string         `json:"script,omitempty"`
	Selector              string         `json:"selector,omitempty"`
	Format                string         `json:"format,omitempty"`
	MaxChars              int            `json:"max_chars,omitempty"`
	Offset                int            `json:"offset,omitempty"`
	IncludeLinks          bool           `json:"include_links,omitempty"`
	Quality               int            `json:"quality,omitempty"`
	FullPage              bool           `json:"full_page,omitempty"`
	SaveTemp              bool           `json:"save_temp,omitempty"`
	OutputPath            string         `json:"output_path,omitempty"`
	X                     *float64       `json:"x,omitempty"`
	Y                     *float64       `json:"y,omitempty"`
	Button                string         `json:"button,omitempty"`
	ClickCount            int            `json:"click_count,omitempty"`
	Text                  string         `json:"text,omitempty"`
	PressEnter            bool           `json:"press_enter,omitempty"`
	Key                   string         `json:"key,omitempty"`
	Modifiers             []string       `json:"modifiers,omitempty"`
	State                 string         `json:"state,omitempty"`
	TimeoutMS             int            `json:"timeout_ms,omitempty"`
	Files                 []string       `json:"files,omitempty"`
	Width                 int            `json:"width,omitempty"`
	Height                int            `json:"height,omitempty"`
	DeviceScaleFactor     float64        `json:"device_scale_factor,omitempty"`
	Mobile                bool           `json:"mobile,omitempty"`
	UserAgent             string         `json:"user_agent,omitempty"`
	Reset                 bool           `json:"reset,omitempty"`
	CDPMethod             string         `json:"cdp_method,omitempty"`
	CDPParams             map[string]any `json:"cdp_params,omitempty"`
}

// BrowserCDPResult is the structured JSON response for browser_cdp.
type BrowserCDPResult struct {
	Action            string                    `json:"action"`
	Connected         bool                      `json:"connected"`
	Managed           bool                      `json:"managed,omitempty"`
	ManagedPID        int                       `json:"managed_pid,omitempty"`
	Headless          bool                      `json:"headless,omitempty"`
	UserDataDir       string                    `json:"user_data_dir,omitempty"`
	Browser           string                    `json:"browser,omitempty"`
	ProtocolVersion   string                    `json:"protocol_version,omitempty"`
	HTTPURL           string                    `json:"http_url,omitempty"`
	WSURL             string                    `json:"ws_url,omitempty"`
	Discovered        []discoveredCDPEndpoint   `json:"discovered,omitempty"`
	InstalledBrowsers []string                  `json:"installed_browsers,omitempty"`
	TargetID          string                    `json:"target_id,omitempty"`
	Title             string                    `json:"title,omitempty"`
	URL               string                    `json:"url,omitempty"`
	Targets           []BrowserCDPTargetSummary `json:"targets,omitempty"`
	ConsoleCount      int                       `json:"console_count,omitempty"`
	Console           []cdpConsoleEntry         `json:"console,omitempty"`
	NetworkCount      int                       `json:"network_count,omitempty"`
	Network           []cdpNetworkEntry         `json:"network,omitempty"`
	Request           *cdpNetworkEntry          `json:"request,omitempty"`
	ResponseBody      string                    `json:"response_body,omitempty"`
	BodyBase64        bool                      `json:"body_base64,omitempty"`
	ResultType        string                    `json:"result_type,omitempty"`
	Value             any                       `json:"value,omitempty"`
	Raw               string                    `json:"raw,omitempty"`
	Content           string                    `json:"content,omitempty"`
	TotalChars        int                       `json:"total_chars,omitempty"`
	Truncated         bool                      `json:"truncated,omitempty"`
	MatchedCount      *int                      `json:"matched_count,omitempty"`
	Links             []BrowserPageLink         `json:"links,omitempty"`
	ImageWidth        int                       `json:"image_width,omitempty"`
	ImageHeight       int                       `json:"image_height,omitempty"`
	MimeType          string                    `json:"mime_type,omitempty"`
	Bytes             int                       `json:"bytes,omitempty"`
	SavedPath         string                    `json:"saved_path,omitempty"`
	Hint              string                    `json:"hint,omitempty"`
}

type browserReadPageArgs struct {
	Browser               string `json:"browser"`
	Backend               string `json:"backend"`
	CDPURL                string `json:"cdp_url"`
	TargetID              string `json:"target_id"`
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
	Backend               string `json:"backend"`
	CDPURL                string `json:"cdp_url"`
	TargetID              string `json:"target_id"`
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

type browserTabArgs struct {
	Action                string `json:"action"`
	Browser               string `json:"browser"`
	Backend               string `json:"backend"`
	CDPURL                string `json:"cdp_url"`
	TargetID              string `json:"target_id"`
	WindowID              *int   `json:"window_id"`
	BrowserWindowID       string `json:"browser_window_id"`
	WindowIndex           *int   `json:"window_index"`
	TabID                 string `json:"tab_id"`
	TabIndex              *int   `json:"tab_index"`
	URL                   string `json:"url"`
	Active                *bool  `json:"active"`
	IgnoreCache           bool   `json:"ignore_cache"`
	WaitUntil             string `json:"wait_until"`
	TimeoutMS             *int   `json:"timeout_ms"`
	AutoLaunch            bool   `json:"auto_launch"`
	URLContains           string `json:"url_contains"`
	TitleContains         string `json:"title_contains"`
	ExpectedURLContains   string `json:"expected_url_contains"`
	ExpectedTitleContains string `json:"expected_title_contains"`
	AllowActiveTab        bool   `json:"allow_active_tab"`
}

type browserCDPArgs struct {
	Action                string         `json:"action"`
	CDPURL                string         `json:"cdp_url"`
	Browser               string         `json:"browser"`
	AutoLaunch            bool           `json:"auto_launch"`
	Headless              *bool          `json:"headless"`
	Ephemeral             bool           `json:"ephemeral"`
	UserDataDir           string         `json:"user_data_dir"`
	URL                   string         `json:"url"`
	TargetID              string         `json:"target_id"`
	TabID                 string         `json:"tab_id"`
	TabIndex              *int           `json:"tab_index"`
	URLContains           string         `json:"url_contains"`
	TitleContains         string         `json:"title_contains"`
	ExpectedURLContains   string         `json:"expected_url_contains"`
	ExpectedTitleContains string         `json:"expected_title_contains"`
	IncludeAllTargets     bool           `json:"include_all_targets"`
	Level                 string         `json:"level"`
	Contains              string         `json:"contains"`
	Limit                 *int           `json:"limit"`
	Clear                 *bool          `json:"clear"`
	RequestID             string         `json:"request_id"`
	IncludeBody           bool           `json:"include_body"`
	IncludeHeaders        bool           `json:"include_headers"`
	NetworkURLContains    string         `json:"network_url_contains"`
	MethodFilter          string         `json:"method_filter"`
	ResourceType          string         `json:"resource_type"`
	StatusMin             *int           `json:"status_min"`
	StatusMax             *int           `json:"status_max"`
	FailedOnly            bool           `json:"failed_only"`
	Script                string         `json:"script"`
	Selector              string         `json:"selector"`
	Format                string         `json:"format"`
	MaxChars              *int           `json:"max_chars"`
	Offset                *int           `json:"offset"`
	IncludeLinks          bool           `json:"include_links"`
	Quality               *int           `json:"quality"`
	FullPage              bool           `json:"full_page"`
	SaveTemp              bool           `json:"save_temp"`
	OutputPath            string         `json:"output_path"`
	X                     *float64       `json:"x"`
	Y                     *float64       `json:"y"`
	Button                string         `json:"button"`
	ClickCount            *int           `json:"click_count"`
	Text                  string         `json:"text"`
	PressEnter            bool           `json:"press_enter"`
	Key                   string         `json:"key"`
	Modifiers             []string       `json:"modifiers"`
	State                 string         `json:"state"`
	TimeoutMS             *int           `json:"timeout_ms"`
	Files                 []string       `json:"files"`
	Width                 *int           `json:"width"`
	Height                *int           `json:"height"`
	DeviceScaleFactor     *float64       `json:"device_scale_factor"`
	Mobile                bool           `json:"mobile"`
	UserAgent             string         `json:"user_agent"`
	Reset                 bool           `json:"reset"`
	CDPMethod             string         `json:"cdp_method"`
	CDPParams             map[string]any `json:"cdp_params"`
}

var validBrowserTabActions = []string{"open", "activate", "navigate", "reload", "back", "forward", "close"}

var validBrowserCDPActions = []string{
	"status", "connect", "launch", "close_browser",
	"targets", "attach",
	"console", "network",
	"eval", "read_page", "screenshot",
	"click", "fill", "type", "press_key", "wait_for", "set_files", "emulate", "send",
}

func (s *Server) registerBrowserTools() {
	s.addTool(ToolDef{
		Name:        "browser_read_page",
		Description: "Read rendered webpage content (text, markdown, or HTML) or list open windows and tabs from a desktop browser in the background without stealing focus or mutating the page. Uses AppleScript on macOS (Google Chrome, Safari, Arc, Brave, Edge, Chromium, Vivaldi, Opera, Orion — zero debug port needed, correlates AX window_id <-> browser_window_id <-> tab_id) and routes automatically to native Chrome DevTools Protocol (CDP) on Windows/Linux or whenever backend='cdp', cdp_url, or target_id is specified. Redacts password inputs and never reads cookies or storage.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"browser": {
				Type:        "string",
				Description: "Optional target browser name or bundle ID (e.g. 'Google Chrome', 'chrome', 'Safari', 'Arc', 'Brave Browser', 'Microsoft Edge'). Omit to auto-detect from window_id or the frontmost running supported browser.",
			},
			"backend": {
				Type:        "string",
				Description: "Optional backend override: 'auto' (default: macOS AppleScript unless cdp_url/target_id is provided or on Windows/Linux), 'applescript', or 'cdp'.",
				Enum:        []string{"auto", "applescript", "cdp"},
			},
			"cdp_url": {
				Type:        "string",
				Description: "Optional loopback CDP endpoint (e.g. 'http://127.0.0.1:9222') to read directly via native Chrome DevTools Protocol (cross-platform).",
			},
			"target_id": {
				Type:        "string",
				Description: "Optional CDP target ID (from browser_cdp targets or browser_tab); routes the read via native CDP.",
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
		Description: "Evaluate JavaScript in a pinned desktop browser tab in the background without stealing focus (works under --background-only). Uses macOS AppleScript (synchronous) for everyday Chrome/Safari/Arc tabs and routes automatically to native Chrome DevTools Protocol (CDP, with full async/await Promise support!) on Windows/Linux or whenever backend='cdp', cdp_url, or target_id is specified. Refuses to run blindly against an unverified active tab unless you pass a tab target, expected_url_contains/expected_title_contains guard, or explicit allow_active_tab=true.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"script": {
				Type:        "string",
				Description: "JavaScript expression (e.g. 'document.title', '({w: innerWidth, h: innerHeight})') or function body with 'return' (supports top-level await over CDP). Runs inside a CSP-safe IIFE without polluting globals.",
			},
			"browser": {
				Type:        "string",
				Description: "Optional target browser name or bundle ID (e.g. 'Google Chrome', 'Safari'). Omit to auto-detect from window_id or across permitted running browsers.",
			},
			"backend": {
				Type:        "string",
				Description: "Optional backend override: 'auto' (default), 'applescript', or 'cdp'.",
				Enum:        []string{"auto", "applescript", "cdp"},
			},
			"cdp_url": {
				Type:        "string",
				Description: "Optional loopback CDP endpoint (e.g. 'http://127.0.0.1:9222') to evaluate JS (including async Promises) via native CDP.",
			},
			"target_id": {
				Type:        "string",
				Description: "Optional CDP target ID (from browser_cdp targets or browser_tab); routes evaluation via native CDP.",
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

	s.addTool(ToolDef{
		Name:        "browser_tab",
		Description: "Manage desktop browser tab lifecycle in the background without stealing focus: open a new tab, activate/switch tabs, navigate to a URL, reload, go back/forward in history, or close a pinned tab. Works via macOS AppleScript for existing Chrome/Safari/Arc/Brave/Edge windows (zero debug flag needed) and automatically via native Chrome DevTools Protocol (CDP) on Windows/Linux or whenever backend='cdp', cdp_url, or target_id is specified. Enforces expected_url_contains/expected_title_contains pre-flight guards and refuses to blindly close an unverified active tab unless explicitly targeted or allow_active_tab=true.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"action": {
				Type:        "string",
				Description: "Tab lifecycle action: 'open', 'activate', 'navigate', 'reload', 'back', 'forward', or 'close'.",
				Enum:        append([]string(nil), validBrowserTabActions...),
			},
			"url": {
				Type:        "string",
				Description: "Target URL for action='open' or action='navigate' (http://, https://, or about:blank).",
			},
			"browser": {
				Type:        "string",
				Description: "Optional target browser name or bundle ID (e.g. 'Google Chrome', 'Safari', 'Arc', 'Microsoft Edge').",
			},
			"backend": {
				Type:        "string",
				Description: "Optional backend override: 'auto' (default), 'applescript', or 'cdp'.",
				Enum:        []string{"auto", "applescript", "cdp"},
			},
			"cdp_url": {
				Type:        "string",
				Description: "Optional loopback CDP endpoint (e.g. 'http://127.0.0.1:9222') to perform tab actions over native CDP.",
			},
			"target_id": {
				Type:        "string",
				Description: "Optional CDP target ID; routes tab action via native CDP.",
			},
			"window_id": {
				Type:        "integer",
				Description: "Optional macOS AX / CGWindowID from ui_list_windows (correlates to the browser window without index drift).",
			},
			"browser_window_id": {
				Type:        "string",
				Description: "Optional stable AppleScript window ID (from browser_read_page list_tabs=true).",
			},
			"window_index": {
				Type:        "integer",
				Description: "Optional 1-based AppleScript window index.",
			},
			"tab_id": {
				Type:        "string",
				Description: "Optional stable Chromium AppleScript tab ID or CDP target ID.",
			},
			"tab_index": {
				Type:        "integer",
				Description: "Optional 1-based tab index inside the target window.",
			},
			"url_contains": {
				Type:        "string",
				Description: "Optional case-insensitive URL substring to locate the target tab.",
			},
			"title_contains": {
				Type:        "string",
				Description: "Optional case-insensitive title substring to locate the target tab.",
			},
			"expected_url_contains": {
				Type:        "string",
				Description: "Pre-action guard: abort if the resolved tab URL does not contain this case-insensitive substring.",
			},
			"expected_title_contains": {
				Type:        "string",
				Description: "Pre-action guard: abort if the resolved tab title does not contain this case-insensitive substring.",
			},
			"active": {
				Type:        "boolean",
				Description: "For action='open', whether the new tab becomes active (default true; pass false for a background tab).",
			},
			"ignore_cache": {
				Type:        "boolean",
				Description: "For action='reload' over CDP, bypass browser cache (default false).",
			},
			"wait_until": {
				Type:        "string",
				Description: "For CDP 'navigate'/'reload'/'open': 'load' (default), 'domcontentloaded', or 'none'.",
				Enum:        []string{"load", "domcontentloaded", "none"},
			},
			"timeout_ms": {
				Type:        "integer",
				Description: "Timeout in ms when waiting for CDP navigation/reload lifecycle events (default 15000, max 45000).",
			},
			"auto_launch": {
				Type:        "boolean",
				Description: "For CDP action='open', automatically launch a managed local Chromium browser if no CDP endpoint is active (default false).",
			},
			"allow_active_tab": {
				Type:        "boolean",
				Description: "Explicit opt-in for action='close' to close the active tab without tab_id, url_contains, title_contains, expected_url_contains, or window+tab_index (default false).",
			},
		}, "action"),
		Annotations: mutatingAnnotations("Manage Browser Tab", true, false),
	}, s.toolBrowserTab)

	s.addRichTool(ToolDef{
		Name:        "browser_cdp",
		Description: "Zero-install native Chrome DevTools Protocol (CDP) automation & DevTools diagnostics built directly into GBX (no Node.js, npm, Playwright, or external MCP server needed; works on macOS, Windows, and Linux). Connects to any loopback Chromium/Electron/Android WebView CDP endpoint (auto-discovers GBX_CDP_URL, 127.0.0.1:9222, and Chrome 136+ DevToolsActivePort) or launches an isolated local Chrome/Edge/Brave/Chromium instance in one call (action='launch'). Continuously captures real-time Console logs & uncaught JS exceptions (action='console') and Network requests/status/headers/failures/response bodies with sensitive Authorization/Cookie headers redacted (action='network'). Also supports async Promise JS eval (action='eval'), DOM text/markdown/HTML reading (action='read_page'), full-page or CSS-selector screenshots (action='screenshot'), CSS-selector click/fill/type/press_key/wait_for/set_files, responsive viewport emulation (action='emulate'), and raw CDP commands (action='send'; cookie-dump methods blocked).",
		InputSchema: objectSchema(map[string]JSONSchema{
			"action": {
				Type:        "string",
				Description: "CDP action to perform.",
				Enum:        append([]string(nil), validBrowserCDPActions...),
			},
			"cdp_url": {
				Type:        "string",
				Description: "Optional loopback CDP endpoint URL (e.g. 'http://127.0.0.1:9222' or 'ws://127.0.0.1:...'). Non-loopback hosts are rejected.",
			},
			"browser": {
				Type:        "string",
				Description: "For action='launch' (or auto_launch=true), preferred local Chromium browser (e.g. 'chrome', 'edge', 'brave', 'chromium', 'arc'). Omit to auto-pick the first installed browser.",
			},
			"auto_launch": {
				Type:        "boolean",
				Description: "If no local CDP endpoint is active, automatically launch a managed local Chromium browser (default false).",
			},
			"headless": {
				Type:        "boolean",
				Description: "For action='launch', run Chromium headless (--headless=new). Defaults to false normally, or true under --background-only.",
			},
			"ephemeral": {
				Type:        "boolean",
				Description: "For action='launch', use a fresh temporary user-data-dir deleted on close (default false: uses persistent ~/.gbx/cdp-profile).",
			},
			"user_data_dir": {
				Type:        "string",
				Description: "For action='launch', optional explicit absolute profile directory (no '..' or symlinks).",
			},
			"url": {
				Type:        "string",
				Description: "For action='launch', initial URL to open (default 'about:blank').",
			},
			"target_id": {
				Type:        "string",
				Description: "Target page ID from action='targets' or browser_tab.",
			},
			"tab_id": {
				Type:        "string",
				Description: "Alias for target_id.",
			},
			"tab_index": {
				Type:        "integer",
				Description: "Optional 1-based page target index.",
			},
			"url_contains": {
				Type:        "string",
				Description: "Optional case-insensitive URL substring to select a page target.",
			},
			"title_contains": {
				Type:        "string",
				Description: "Optional case-insensitive title substring to select a page target.",
			},
			"expected_url_contains": {
				Type:        "string",
				Description: "Pre-action guard: abort if the resolved target URL does not contain this substring.",
			},
			"expected_title_contains": {
				Type:        "string",
				Description: "Pre-action guard: abort if the resolved target title does not contain this substring.",
			},
			"include_all_targets": {
				Type:        "boolean",
				Description: "For action='targets', include non-page targets such as iframes, service workers, and extensions (default false).",
			},
			"level": {
				Type:        "string",
				Description: "For action='console', filter by level (e.g. 'error', 'warn', 'log', 'info', 'debug', 'exception').",
			},
			"contains": {
				Type:        "string",
				Description: "For action='console', case-insensitive text/URL substring filter.",
			},
			"limit": {
				Type:        "integer",
				Description: "For action='console' or 'network', maximum recent entries to return (default 100, max 500).",
			},
			"clear": {
				Type:        "boolean",
				Description: "For action='console'/'network': clear buffered entries after reading (default false). For action='fill': clear existing field value before typing (default true).",
			},
			"request_id": {
				Type:        "string",
				Description: "For action='network', fetch full details (and optional response body) for one specific request_id.",
			},
			"include_body": {
				Type:        "boolean",
				Description: "For action='network' with request_id, fetch response body via Network.getResponseBody (bounded by max_chars).",
			},
			"include_headers": {
				Type:        "boolean",
				Description: "For action='network' list mode, include redacted request/response headers on every row (default false; single request_id always includes them).",
			},
			"network_url_contains": {
				Type:        "string",
				Description: "For action='network', filter captured requests whose URL contains this case-insensitive substring.",
			},
			"method_filter": {
				Type:        "string",
				Description: "For action='network', filter captured requests by HTTP method (e.g. 'GET', 'POST').",
			},
			"resource_type": {
				Type:        "string",
				Description: "For action='network', filter by CDP resource type (e.g. 'XHR', 'Fetch', 'Document', 'Script', 'Stylesheet', 'Image').",
			},
			"status_min": {
				Type:        "integer",
				Description: "For action='network', minimum HTTP status code filter (e.g. 400 for 4xx/5xx errors).",
			},
			"status_max": {
				Type:        "integer",
				Description: "For action='network', maximum HTTP status code filter.",
			},
			"failed_only": {
				Type:        "boolean",
				Description: "For action='network', return only failed requests (network errors or HTTP status >= 400).",
			},
			"script": {
				Type:        "string",
				Description: "For action='eval', JavaScript expression or async function body (supports await & Promises).",
			},
			"selector": {
				Type:        "string",
				Description: "CSS selector for action='click', 'fill', 'type', 'wait_for', 'set_files', 'read_page', or element 'screenshot'.",
			},
			"format": {
				Type:        "string",
				Description: "For action='read_page': 'text'|'markdown'|'html'. For action='screenshot': 'png'|'jpeg'.",
			},
			"max_chars": {
				Type:        "integer",
				Description: "Maximum text/body characters to return (default 32000, range 200-200000).",
			},
			"offset": {
				Type:        "integer",
				Description: "Character offset for action='read_page' pagination (default 0).",
			},
			"include_links": {
				Type:        "boolean",
				Description: "For action='read_page', include extracted page links (default false).",
			},
			"quality": {
				Type:        "integer",
				Description: "For action='screenshot' with format='jpeg', JPEG quality 1..100 (default 85).",
			},
			"full_page": {
				Type:        "boolean",
				Description: "For action='screenshot', capture full scrollable page beyond the viewport (default false).",
			},
			"save_temp": {
				Type:        "boolean",
				Description: "For action='screenshot', save image to a temp file and return saved_path.",
			},
			"output_path": {
				Type:        "string",
				Description: "For action='screenshot', optional absolute file path to write the captured image.",
			},
			"x":           {Type: "number", Description: "Viewport X coordinate for action='click' when selector is omitted."},
			"y":           {Type: "number", Description: "Viewport Y coordinate for action='click' when selector is omitted."},
			"button":      {Type: "string", Description: "Mouse button for action='click': 'left' (default), 'right', or 'middle'.", Enum: []string{"left", "right", "middle"}},
			"click_count": {Type: "integer", Description: "Click count for action='click' (1 = single click, 2 = double click)."},
			"text":        {Type: "string", Description: "Text payload for action='fill'/'type' (supports UTF-8/CJK) or visible text needle for action='wait_for'."},
			"press_enter": {Type: "boolean", Description: "Send Enter key after action='fill' or 'type'."},
			"key":         {Type: "string", Description: "Key name for action='press_key' (e.g. 'Enter', 'Escape', 'Tab', 'Backspace', 'ArrowDown', or single character)."},
			"modifiers": {
				Type:        "array",
				Description: "Optional modifier keys for action='press_key' (e.g. ['ctrl'], ['cmd'], ['shift'], ['alt']).",
				Items:       &JSONSchema{Type: "string"},
			},
			"state": {
				Type:        "string",
				Description: "For action='wait_for': 'visible' (default), 'attached', 'hidden', or 'detached'.",
				Enum:        []string{"visible", "attached", "hidden", "detached"},
			},
			"timeout_ms": {Type: "integer", Description: "Timeout in ms for action='wait_for' (default 5000, max 30000)."},
			"files": {
				Type:        "array",
				Description: "For action='set_files', absolute paths to local files to attach to <input type='file'>.",
				Items:       &JSONSchema{Type: "string"},
			},
			"width":               {Type: "integer", Description: "Viewport/window width in pixels for action='emulate' or 'launch'."},
			"height":              {Type: "integer", Description: "Viewport/window height in pixels for action='emulate' or 'launch'."},
			"device_scale_factor": {Type: "number", Description: "Device pixel ratio for action='emulate' (default 1)."},
			"mobile":              {Type: "boolean", Description: "Enable mobile viewport emulation for action='emulate'."},
			"user_agent":          {Type: "string", Description: "Optional User-Agent override for action='emulate'."},
			"reset":               {Type: "boolean", Description: "For action='emulate', clear device metrics override."},
			"cdp_method":          {Type: "string", Description: "For action='send', raw Chrome DevTools Protocol method name (e.g. 'Performance.getMetrics', 'Emulation.setEmulatedMedia')."},
			"cdp_params":          {Type: "object", Description: "For action='send', JSON parameters object for cdp_method."},
		}, "action"),
		Annotations: mutatingAnnotations("Native Chrome DevTools Protocol (CDP)", true, false),
	}, s.toolBrowserCDP)
}

func (s *Server) shouldRouteBrowserToCDP(backendArg, cdpURL, targetID, tabID string, windowID int, browserWinID string) (bool, error) {
	mode := strings.ToLower(strings.TrimSpace(backendArg))
	switch mode {
	case "", "auto":
	case "cdp":
		if s.browserCDP == nil {
			return false, errors.New("native CDP backend is not initialized")
		}
		return true, nil
	case "applescript":
		return false, nil
	default:
		return false, fmt.Errorf("invalid backend %q; expected 'auto', 'applescript', or 'cdp'", backendArg)
	}
	if strings.TrimSpace(cdpURL) != "" || strings.TrimSpace(targetID) != "" {
		return true, nil
	}
	if strings.TrimSpace(tabID) != "" && s.browserCDP != nil && s.browserCDP.HasTarget(tabID) {
		return true, nil
	}
	if runtime.GOOS != "darwin" && s.browserCDP != nil && windowID <= 0 && strings.TrimSpace(browserWinID) == "" {
		// On Windows/Linux, route default browser tools to native CDP unless a test
		// explicitly injected a custom BrowserPageBackend.
		if s.cfg.BrowserPageBackend == nil {
			return true, nil
		}
	}
	return false, nil
}

func shouldFallbackAppleScriptErrorToCDP(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "no running supported macos browser") ||
		strings.Contains(lower, "is not running") ||
		strings.Contains(lower, "has no open browser windows")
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
	if s.browserPage == nil && s.browserCDP == nil {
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
	useCDP, err := s.shouldRouteBrowserToCDP(args.Backend, args.CDPURL, args.TargetID, args.TabID, windowID, args.BrowserWindowID)
	if err != nil {
		return "", err
	}

	req := BrowserReadPageRequest{
		Backend:               strings.ToLower(strings.TrimSpace(args.Backend)),
		CDPURL:                strings.TrimSpace(args.CDPURL),
		TargetID:              strings.TrimSpace(args.TargetID),
		WindowID:              windowID,
		BrowserWindowID:       strings.TrimSpace(args.BrowserWindowID),
		WindowIndex:           derefInt(args.WindowIndex),
		TabID:                 strings.TrimSpace(args.TabID),
		TabIndex:              derefInt(args.TabIndex),
		URLContains:           strings.TrimSpace(args.URLContains),
		TitleContains:         strings.TrimSpace(args.TitleContains),
		ExpectedURLContains:   strings.TrimSpace(args.ExpectedURLContains),
		ExpectedTitleContains: strings.TrimSpace(args.ExpectedTitleContains),
		Selector:              selector,
		Format:                format,
		MaxChars:              maxChars,
		Offset:                derefInt(args.Offset),
		IncludeLinks:          args.IncludeLinks != nil && *args.IncludeLinks,
		ListTabs:              args.ListTabs,
	}

	var res BrowserReadPageResult
	if useCDP {
		if s.browserCDP == nil {
			return "", errors.New("native CDP backend is not initialized")
		}
		res, err = s.browserCDP.ReadPage(ctx, req)
		if err != nil {
			return "", err
		}
	} else {
		candidates, explicit, hints, cerr := s.resolveBrowserCandidatesAndHints(args.Browser, windowID)
		if cerr != nil {
			return "", cerr
		}
		req.Candidates = candidates
		req.Explicit = explicit
		req.WindowHints = hints
		res, err = s.browserPage.ReadPage(ctx, req)
		if err != nil {
			if strings.TrimSpace(args.Backend) == "" && s.browserCDP != nil && s.browserCDP.IsConnected() && shouldFallbackAppleScriptErrorToCDP(err) {
				if cdpRes, cdpErr := s.browserCDP.ReadPage(ctx, req); cdpErr == nil {
					res = cdpRes
					err = nil
				}
			}
			if err != nil {
				return "", err
			}
		}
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
	if s.browserPage == nil && s.browserCDP == nil {
		return "", errors.New("browser backend is not initialized")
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
	targetID := strings.TrimSpace(args.TargetID)
	tabIdx := derefInt(args.TabIndex)
	urlContains := strings.TrimSpace(args.URLContains)
	titleContains := strings.TrimSpace(args.TitleContains)
	expectedURL := strings.TrimSpace(args.ExpectedURLContains)
	expectedTitle := strings.TrimSpace(args.ExpectedTitleContains)

	hasWindowPin := windowID > 0 || browserWinID != "" || windowIdx > 0
	hasExplicitTabTarget := tabID != "" || targetID != "" || urlContains != "" || titleContains != "" || (tabIdx > 0 && (hasWindowPin || strings.TrimSpace(args.CDPURL) != "" || strings.EqualFold(strings.TrimSpace(args.Backend), "cdp")))
	hasPreExecGuard := expectedURL != "" || expectedTitle != ""

	// Anti-footgun guard: never silently execute JS against an unverified active tab.
	if !hasExplicitTabTarget && !hasPreExecGuard && !args.AllowActiveTab {
		return "", errors.New("browser_eval refuses to execute blindly against an unverified active tab; specify tab_id, target_id, url_contains, title_contains, expected_url_contains, expected_title_contains, window_id+tab_index, or set allow_active_tab=true explicitly")
	}

	useCDP, err := s.shouldRouteBrowserToCDP(args.Backend, args.CDPURL, targetID, tabID, windowID, browserWinID)
	if err != nil {
		return "", err
	}

	req := BrowserEvalRequest{
		Backend:               strings.ToLower(strings.TrimSpace(args.Backend)),
		CDPURL:                strings.TrimSpace(args.CDPURL),
		TargetID:              targetID,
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
		Script:                script,
		MaxChars:              maxChars,
	}

	var res BrowserEvalResult
	if useCDP {
		if s.browserCDP == nil {
			return "", errors.New("native CDP backend is not initialized")
		}
		res, err = s.browserCDP.EvalJS(ctx, req)
		if err != nil {
			return "", err
		}
	} else {
		evalBackend, ok := s.browserPage.(BrowserEvalBackend)
		if !ok {
			return "", errors.New("browser JavaScript evaluation (browser_eval) is not supported by the active backend")
		}
		candidates, explicit, hints, cerr := s.resolveBrowserCandidatesAndHints(args.Browser, windowID)
		if cerr != nil {
			return "", cerr
		}
		req.Candidates = candidates
		req.Explicit = explicit
		req.WindowHints = hints
		res, err = evalBackend.EvalJS(ctx, req)
		if err != nil {
			if strings.TrimSpace(args.Backend) == "" && s.browserCDP != nil && s.browserCDP.IsConnected() && shouldFallbackAppleScriptErrorToCDP(err) {
				if cdpRes, cdpErr := s.browserCDP.EvalJS(ctx, req); cdpErr == nil {
					res = cdpRes
					err = nil
				}
			}
			if err != nil {
				return "", err
			}
		}
	}
	if args.AllowActiveTab && !hasExplicitTabTarget && !hasPreExecGuard && res.Warning == "" {
		res.Warning = fmt.Sprintf("executed against active tab %q (%s) without tab_id or expected_url_contains guard; pass tab_id or expected_url_contains to prevent targeting the wrong tab", res.Title, res.URL)
	}
	return marshalToolJSON(res)
}

func (s *Server) toolBrowserTab(ctx context.Context, raw json.RawMessage) (string, error) {
	if s.browserPage == nil && s.browserCDP == nil {
		return "", errors.New("browser backend is not initialized")
	}
	var args browserTabArgs
	if err := decodeStrictCUAArgs(raw, &args); err != nil {
		return "", err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	validAction := false
	for _, a := range validBrowserTabActions {
		if a == action {
			validAction = true
			break
		}
	}
	if !validAction {
		return "", fmt.Errorf("invalid browser_tab action %q; expected one of: %s", args.Action, strings.Join(validBrowserTabActions, ", "))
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
	if args.TimeoutMS != nil && *args.TimeoutMS <= 0 {
		return "", fmt.Errorf("timeout_ms must be a positive integer, got %d", *args.TimeoutMS)
	}
	waitUntil := strings.ToLower(strings.TrimSpace(args.WaitUntil))
	switch waitUntil {
	case "", "load", "domcontentloaded", "none":
	default:
		return "", fmt.Errorf("invalid wait_until %q; expected 'load', 'domcontentloaded', or 'none'", args.WaitUntil)
	}

	targetURL := strings.TrimSpace(args.URL)
	if action == "open" || action == "navigate" {
		if err := validateBrowserNavigationURL(targetURL); err != nil {
			return "", err
		}
	}

	windowID := derefInt(args.WindowID)
	browserWinID := strings.TrimSpace(args.BrowserWindowID)
	windowIdx := derefInt(args.WindowIndex)
	tabID := strings.TrimSpace(args.TabID)
	targetID := strings.TrimSpace(args.TargetID)
	tabIdx := derefInt(args.TabIndex)
	urlContains := strings.TrimSpace(args.URLContains)
	titleContains := strings.TrimSpace(args.TitleContains)
	expectedURL := strings.TrimSpace(args.ExpectedURLContains)
	expectedTitle := strings.TrimSpace(args.ExpectedTitleContains)

	// Anti-footgun guard for destructive close: refuse to close an unverified active tab.
	if action == "close" {
		hasWindowPin := windowID > 0 || browserWinID != "" || windowIdx > 0
		hasExplicitTarget := tabID != "" || targetID != "" || urlContains != "" || titleContains != "" || (tabIdx > 0 && (hasWindowPin || strings.TrimSpace(args.CDPURL) != "" || strings.EqualFold(strings.TrimSpace(args.Backend), "cdp")))
		hasGuard := expectedURL != "" || expectedTitle != ""
		if !hasExplicitTarget && !hasGuard && !args.AllowActiveTab {
			return "", errors.New("browser_tab action='close' refuses to close an unverified active tab; specify tab_id, target_id, url_contains, title_contains, expected_url_contains, window_id+tab_index, or set allow_active_tab=true explicitly")
		}
	}

	useCDP, err := s.shouldRouteBrowserToCDP(args.Backend, args.CDPURL, targetID, tabID, windowID, browserWinID)
	if err != nil {
		return "", err
	}

	req := BrowserTabRequest{
		Action:                action,
		Browser:               strings.TrimSpace(args.Browser),
		Backend:               strings.ToLower(strings.TrimSpace(args.Backend)),
		CDPURL:                strings.TrimSpace(args.CDPURL),
		TargetID:              targetID,
		WindowID:              windowID,
		BrowserWindowID:       browserWinID,
		WindowIndex:           windowIdx,
		TabID:                 tabID,
		TabIndex:              tabIdx,
		URL:                   targetURL,
		Active:                args.Active,
		IgnoreCache:           args.IgnoreCache,
		WaitUntil:             waitUntil,
		TimeoutMS:             derefInt(args.TimeoutMS),
		AutoLaunch:            args.AutoLaunch,
		URLContains:           urlContains,
		TitleContains:         titleContains,
		ExpectedURLContains:   expectedURL,
		ExpectedTitleContains: expectedTitle,
		AllowActiveTab:        args.AllowActiveTab,
	}

	var res BrowserTabResult
	if useCDP {
		if s.browserCDP == nil {
			return "", errors.New("native CDP backend is not initialized")
		}
		res, err = s.browserCDP.TabAction(ctx, req)
		if err != nil {
			return "", err
		}
	} else {
		tabBackend, ok := s.browserPage.(BrowserTabBackend)
		if !ok {
			if s.browserCDP != nil {
				res, err = s.browserCDP.TabAction(ctx, req)
				if err != nil {
					return "", err
				}
				return marshalToolJSON(res)
			}
			return "", errors.New("browser_tab is not supported by the active backend")
		}
		candidates, explicit, hints, cerr := s.resolveBrowserCandidatesAndHints(args.Browser, windowID)
		if cerr != nil {
			return "", cerr
		}
		req.Candidates = candidates
		req.Explicit = explicit
		req.WindowHints = hints
		res, err = tabBackend.TabAction(ctx, req)
		if err != nil {
			if strings.TrimSpace(args.Backend) == "" && s.browserCDP != nil && (s.browserCDP.IsConnected() || (action == "open" && args.AutoLaunch)) && shouldFallbackAppleScriptErrorToCDP(err) {
				if cdpRes, cdpErr := s.browserCDP.TabAction(ctx, req); cdpErr == nil {
					res = cdpRes
					err = nil
				}
			}
			if err != nil {
				return "", err
			}
		}
	}
	return marshalToolJSON(res)
}

func (s *Server) toolBrowserCDP(ctx context.Context, raw json.RawMessage) (toolOutput, error) {
	if s.browserCDP == nil {
		return toolOutput{}, errors.New("native CDP backend is not initialized")
	}
	var args browserCDPArgs
	if err := decodeStrictCUAArgs(raw, &args); err != nil {
		return toolOutput{}, err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	valid := false
	for _, a := range validBrowserCDPActions {
		if a == action {
			valid = true
			break
		}
	}
	if !valid {
		return toolOutput{}, fmt.Errorf("invalid browser_cdp action %q; expected one of: %s", args.Action, strings.Join(validBrowserCDPActions, ", "))
	}
	if args.TabIndex != nil && *args.TabIndex <= 0 {
		return toolOutput{}, fmt.Errorf("tab_index must be a positive 1-based integer, got %d", *args.TabIndex)
	}
	if args.Limit != nil && *args.Limit <= 0 {
		return toolOutput{}, fmt.Errorf("limit must be a positive integer, got %d", *args.Limit)
	}
	if args.Offset != nil && *args.Offset < 0 {
		return toolOutput{}, fmt.Errorf("offset must be >= 0, got %d", *args.Offset)
	}
	if args.MaxChars != nil && *args.MaxChars <= 0 {
		return toolOutput{}, fmt.Errorf("max_chars must be a positive integer, got %d", *args.MaxChars)
	}
	if len(args.Script) > maxBrowserScriptLength {
		return toolOutput{}, fmt.Errorf("script exceeds maximum length of %d bytes", maxBrowserScriptLength)
	}
	if len(args.Selector) > maxBrowserSelectorLength {
		return toolOutput{}, fmt.Errorf("selector exceeds maximum length of %d characters", maxBrowserSelectorLength)
	}

	req := BrowserCDPRequest{
		Action:                action,
		CDPURL:                strings.TrimSpace(args.CDPURL),
		Browser:               strings.TrimSpace(args.Browser),
		AutoLaunch:            args.AutoLaunch,
		Headless:              args.Headless,
		Ephemeral:             args.Ephemeral,
		UserDataDir:           strings.TrimSpace(args.UserDataDir),
		URL:                   strings.TrimSpace(args.URL),
		TargetID:              strings.TrimSpace(args.TargetID),
		TabID:                 strings.TrimSpace(args.TabID),
		TabIndex:              derefInt(args.TabIndex),
		URLContains:           strings.TrimSpace(args.URLContains),
		TitleContains:         strings.TrimSpace(args.TitleContains),
		ExpectedURLContains:   strings.TrimSpace(args.ExpectedURLContains),
		ExpectedTitleContains: strings.TrimSpace(args.ExpectedTitleContains),
		IncludeAllTargets:     args.IncludeAllTargets,
		Level:                 strings.TrimSpace(args.Level),
		Contains:              strings.TrimSpace(args.Contains),
		Limit:                 derefInt(args.Limit),
		Clear:                 args.Clear,
		ClearLogs:             args.Clear != nil && *args.Clear,
		RequestID:             strings.TrimSpace(args.RequestID),
		IncludeBody:           args.IncludeBody,
		IncludeHeaders:        args.IncludeHeaders,
		NetworkURLContains:    strings.TrimSpace(args.NetworkURLContains),
		MethodFilter:          strings.TrimSpace(args.MethodFilter),
		ResourceType:          strings.TrimSpace(args.ResourceType),
		StatusMin:             derefInt(args.StatusMin),
		StatusMax:             derefInt(args.StatusMax),
		FailedOnly:            args.FailedOnly,
		Script:                strings.TrimSpace(args.Script),
		Selector:              strings.TrimSpace(args.Selector),
		Format:                strings.TrimSpace(args.Format),
		MaxChars:              derefInt(args.MaxChars),
		Offset:                derefInt(args.Offset),
		IncludeLinks:          args.IncludeLinks,
		Quality:               derefInt(args.Quality),
		FullPage:              args.FullPage,
		SaveTemp:              args.SaveTemp,
		OutputPath:            strings.TrimSpace(args.OutputPath),
		X:                     args.X,
		Y:                     args.Y,
		Button:                strings.TrimSpace(args.Button),
		ClickCount:            derefInt(args.ClickCount),
		Text:                  args.Text,
		PressEnter:            args.PressEnter,
		Key:                   strings.TrimSpace(args.Key),
		Modifiers:             args.Modifiers,
		State:                 strings.TrimSpace(args.State),
		TimeoutMS:             derefInt(args.TimeoutMS),
		Files:                 args.Files,
		Width:                 derefInt(args.Width),
		Height:                derefInt(args.Height),
		DeviceScaleFactor:     derefFloat(args.DeviceScaleFactor),
		Mobile:                args.Mobile,
		UserAgent:             strings.TrimSpace(args.UserAgent),
		Reset:                 args.Reset,
		CDPMethod:             strings.TrimSpace(args.CDPMethod),
		CDPParams:             args.CDPParams,
	}

	res, images, err := s.browserCDP.HandleAction(ctx, req)
	if err != nil {
		return toolOutput{}, err
	}
	text, err := marshalToolJSON(res)
	if err != nil {
		return toolOutput{}, err
	}
	return toolOutput{Text: text, Images: images}, nil
}

func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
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
