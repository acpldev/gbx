package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
)

// CUABackend executes native desktop inspection and input actions for the
// opt-in --enable-computer-use MCP tools. Tests inject a mock implementation.
type CUABackend interface {
	Call(ctx context.Context, op string, params map[string]any) (json.RawMessage, error)
	Close() error
}

// Sensitive macOS & Windows system authentication, UAC, and credential prompts are always
// blocked so computer-use automation cannot tamper with OS permission or password dialogs.
// TestCUABlocklistParityAcrossGoSwiftAndCSharp verifies cua_helper_darwin.swift and
// cua_helper_windows.cs stay strictly in sync with these tables.
var blockedCUABundleIDs = map[string]bool{
	"com.apple.securityagent":               true,
	"com.apple.localauthentication.uiagent": true,
	"com.apple.coreservices.uiagent":        true,
	"com.apple.authkituiservice":            true,
	"com.apple.security.authorizationhost":  true,
	"com.apple.usernotificationcenter":      true,
	"com.apple.loginwindow":                 true,
	"com.apple.screensaver.engine":          true,
	"com.apple.keychainaccess":              true,
	"consent.exe":                           true,
	"credentialuibroker.exe":                true,
	"logonui.exe":                           true,
	"lockapp.exe":                           true,
	"sechealthui.exe":                       true,
	"lsass.exe":                             true,
	"winlogon.exe":                          true,
}

var blockedCUAAppNames = map[string]bool{
	"securityagent":              true,
	"keychain access":            true,
	"coreautha":                  true,
	"coreservicesuiagent":        true,
	"localauthenticationuiagent": true,
	"authkituiservice":           true,
	"usernotificationcenter":     true,
	"screensaverengine":          true,
	"loginwindow":                true,
	"authorizationhost":          true,
	"consent":                    true,
	"consent.exe":                true,
	"credentialuibroker":         true,
	"logonui":                    true,
	"lockapp":                    true,
	"sechealthui":                true,
	"lsass":                      true,
	"winlogon":                   true,
}

var validUIActActions = []string{
	"press", "set_value", "focus", "activate", "raise", "menu",
	"move_window", "resize_window", "minimize_window", "unminimize_window", "close_window",
	"open_app", "quit_app",
	"click", "double_click", "right_click", "move", "drag", "scroll",
	"type", "hotkey", "wait",
}

var validUIActActionSet = func() map[string]bool {
	m := make(map[string]bool, len(validUIActActions))
	for _, a := range validUIActActions {
		m[a] = true
	}
	return m
}()

func cleanAllowedApps(in []string) []string {
	var out []string
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if !seen[key] {
			seen[key] = true
			out = append(out, trimmed)
		}
	}
	return out
}

func isBlockedCUAApp(appName, bundleID string) bool {
	if bundleID != "" && blockedCUABundleIDs[strings.ToLower(strings.TrimSpace(bundleID))] {
		return true
	}
	if appName != "" && blockedCUAAppNames[strings.ToLower(strings.TrimSpace(appName))] {
		return true
	}
	return false
}

func (s *Server) isAppAllowed(appName, bundleName, bundleID string) bool {
	if isBlockedCUAApp(appName, bundleID) || isBlockedCUAApp(bundleName, bundleID) {
		return false
	}
	if len(s.allowedApps) == 0 {
		return true
	}
	aLower := strings.ToLower(strings.TrimSpace(appName))
	nLower := strings.ToLower(strings.TrimSpace(bundleName))
	bLower := strings.ToLower(strings.TrimSpace(bundleID))
	for _, allowed := range s.allowedApps {
		want := strings.ToLower(allowed)
		if (aLower != "" && aLower == want) || (nLower != "" && nLower == want) || (bLower != "" && bLower == want) {
			return true
		}
	}
	return false
}

type cuaWindowInfo struct {
	WindowID     int     `json:"window_id"`
	PID          int     `json:"pid"`
	App          string  `json:"app"`
	BundleName   string  `json:"bundle_name,omitempty"`
	BundleID     string  `json:"bundle_id"`
	Title        string  `json:"title"`
	Frontmost    bool    `json:"frontmost"`
	IsOnScreen   bool    `json:"is_on_screen"`
	Layer        int     `json:"layer"`
	DisplayScale float64 `json:"display_scale"`
	Bounds       struct {
		X      float64 `json:"x"`
		Y      float64 `json:"y"`
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"bounds"`
}

// Strict typed request schemas for CUA tools so malformed types or unknown
// parameters fail fast instead of silently coercing window_id/pid to 0.
type uiListWindowsArgs struct {
	App              string `json:"app"`
	IncludeOffscreen bool   `json:"include_offscreen"`
	IncludeSmall     bool   `json:"include_small"`
}

type uiInspectArgs struct {
	Scope              string `json:"scope"`
	WindowID           *int   `json:"window_id"`
	App                string `json:"app"`
	PID                *int   `json:"pid"`
	Query              string `json:"query"`
	InteractiveOnly    *bool  `json:"interactive_only"`
	IncludeMenus       *bool  `json:"include_menus"`
	MaxDepth           *int   `json:"max_depth"`
	MaxNodes           *int   `json:"max_nodes"`
	MaxTextLength      *int   `json:"max_text_length"`
	SubroleRoot        string `json:"subrole_root"`
	RoleRoot           string `json:"role_root"`
	WebOnly            *bool  `json:"web_only"`
	RecordSnapshot     *bool  `json:"record_snapshot"`
	PreserveLatestRefs *bool  `json:"preserve_latest_refs"`
}

type uiRegionArg struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type uiScreenshotArgs struct {
	WindowID        *int         `json:"window_id"`
	App             string       `json:"app"`
	PID             *int         `json:"pid"`
	FullScreen      bool         `json:"full_screen"`
	Annotate        bool         `json:"annotate"`
	InteractiveOnly *bool        `json:"interactive_only"`
	Query           string       `json:"query"`
	MaxNodes        *int         `json:"max_nodes"`
	Region          *uiRegionArg `json:"region"`
	MaxDim          *int         `json:"max_dim"`
	Format          string       `json:"format"`
	Quality         *float64     `json:"quality"`
	BackgroundOnly  *bool        `json:"background_only"`
}

type uiActArgs struct {
	Action          string   `json:"action"`
	Ref             string   `json:"ref"`
	WindowID        *int     `json:"window_id"`
	PID             *int     `json:"pid"`
	App             string   `json:"app"`
	CoordSpace      string   `json:"coord_space"`
	X               *float64 `json:"x"`
	Y               *float64 `json:"y"`
	Width           *float64 `json:"width"`
	Height          *float64 `json:"height"`
	FromX           *float64 `json:"from_x"`
	FromY           *float64 `json:"from_y"`
	ToX             *float64 `json:"to_x"`
	ToY             *float64 `json:"to_y"`
	DX              *float64 `json:"dx"`
	DY              *float64 `json:"dy"`
	Text            string   `json:"text"`
	Method          string   `json:"method"`
	Clear           *bool    `json:"clear"`
	PressEnter      *bool    `json:"press_enter"`
	Keys            []string `json:"keys"`
	Modifiers       []string `json:"modifiers"`
	MenuPath        []string `json:"menu_path"`
	Background      *bool    `json:"background"`
	BackgroundOnly  *bool    `json:"background_only"`
	Activate        *bool    `json:"activate"`
	RestoreFocus    *bool    `json:"restore_focus"`
	RestoreCursor   *bool    `json:"restore_cursor"`
	FallbackClick   *bool    `json:"fallback_click"`
	HoldMS          *int     `json:"hold_ms"`
	DurationMS      *int     `json:"duration_ms"`
	WaitMS          *int     `json:"wait_ms"`
	WaitForQuery    string   `json:"wait_for_query"`
	WaitUntil       string   `json:"wait_until"`
	TimeoutMS       *int     `json:"timeout_ms"`
	InspectAfter    bool     `json:"inspect_after"`
	ScreenshotAfter bool     `json:"screenshot_after"`
	FullScreen      bool     `json:"full_screen"`
}

func decodeStrictCUAArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("invalid arguments: unexpected trailing JSON data")
	}
	return nil
}

func (s *Server) registerCUATools() {
	s.addTool(ToolDef{
		Name:        "ui_list_windows",
		Description: "List visible macOS / Windows desktop windows (with window_id, app, bundle_id, title, bounds, display_scale) and check Accessibility / UI Automation permission status. Always start desktop automation here.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"app": {
				Type:        "string",
				Description: "Optional case-insensitive app name, bundle_id, or title filter.",
			},
			"include_offscreen": {
				Type:        "boolean",
				Description: "Include off-screen / minimized windows (default false).",
			},
			"include_small": {
				Type:        "boolean",
				Description: "Include small utility/popover windows under 30x30 points (default false).",
			},
		}),
		Annotations: readOnlyAnnotations("List Desktop Windows"),
	}, s.toolUIListWindows)

	s.addTool(ToolDef{
		Name:        "ui_inspect",
		Description: "Inspect a macOS / Windows window's pruned Accessibility / UI Automation semantic tree (or scope='menubar' / scope='dock' for menu bar / system tray and Dock / Taskbar items) and assign generation-qualified handles (s1:e1, s1:e2, ...) for reliable background interaction without blind pixel clicking. Automatically unlocks Chromium/Electron Accessibility trees and redacts password fields. For browser/Electron pages, pass web_only=true (or role_root='AXWebArea'|'Document') and optional max_text_length (up to 4000) / max_nodes (up to 1000) to skip outer browser chrome and inspect web_url/web_title directly.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"scope": {
				Type:        "string",
				Description: "Inspection target: 'window' (default), 'menubar' (macOS status bar extras / Windows system tray), or 'dock' (macOS Dock / Windows Taskbar).",
				Enum:        []string{"window", "menubar", "dock"},
			},
			"window_id": {
				Type:        "integer",
				Description: "Target window_id from ui_list_windows.",
			},
			"app": {
				Type:        "string",
				Description: "Target application name or bundle_id when window_id is omitted.",
			},
			"pid": {
				Type:        "integer",
				Description: "Target process ID when window_id is omitted.",
			},
			"query": {
				Type:        "string",
				Description: "Optional case-insensitive text filter to locate specific controls (e.g. 'Save', 'Search').",
			},
			"interactive_only": {
				Type:        "boolean",
				Description: "Return only interactive controls (buttons, fields, menus, tabs, etc.).",
			},
			"include_menus": {
				Type:        "boolean",
				Description: "Also include top-level application menu bar items for menu-based automation.",
			},
			"max_depth": {
				Type:        "integer",
				Description: "Maximum tree traversal depth (default 14, max 30).",
			},
			"max_nodes": {
				Type:        "integer",
				Description: "Maximum returned nodes (default 200, max 1000).",
			},
			"max_text_length": {
				Type:        "integer",
				Description: "Maximum character length per node text field (title/description/value; default 180 on macOS / 160 on Windows, range 40-4000). Increase when reading long webpage text.",
			},
			"subrole_root": {
				Type:        "string",
				Description: "Optional Accessibility subrole subtree root (e.g. 'iOSContentGroup').",
			},
			"role_root": {
				Type:        "string",
				Description: "Optional Accessibility / UIA role subtree root (e.g. 'AXWebArea' on macOS, 'Document' on Windows, or portable 'web') to skip outer browser chrome and inspect the largest matching subtree directly.",
			},
			"web_only": {
				Type:        "boolean",
				Description: "Shortcut for browser/Electron windows: jump straight to the largest visible webpage subtree (AXWebArea on macOS, Document on Windows), skip browser chrome, and return web_url/web_title when available.",
			},
		}),
		Annotations: readOnlyAnnotations("Inspect Window UI Tree"),
	}, s.toolUIInspect)

	s.addRichTool(ToolDef{
		Name:        "ui_screenshot",
		Description: "Silently capture a fast background macOS (ScreenCaptureKit) or Windows (PrintWindow) window screenshot without stealing focus, returning an image content block plus exact bounds and scale_x/scale_y (supports coord_space='image' in ui_act). Set annotate=true to overlay Set-of-Marks numbered bounding boxes (s1:e1, s1:e2, ...) directly onto the image with live clickable handles; full_screen automatically redacts sensitive system auth/UAC windows.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"window_id": {
				Type:        "integer",
				Description: "Target window_id from ui_list_windows (preferred; captures silently in background).",
			},
			"app": {
				Type:        "string",
				Description: "Target application name or bundle_id when window_id is omitted.",
			},
			"pid": {
				Type:        "integer",
				Description: "Target process ID when window_id is omitted.",
			},
			"full_screen": {
				Type:        "boolean",
				Description: "Capture the main display instead of a single window (disabled when --allow-app restricts apps; automatically masks visible sensitive system/auth windows).",
			},
			"annotate": {
				Type:        "boolean",
				Description: "Overlay color-coded Set-of-Marks bounding boxes and ref badges (s1:e1, ...) directly onto the screenshot and return a compact element legend.",
			},
			"interactive_only": {
				Type:        "boolean",
				Description: "When annotate=true, annotate only interactive controls (default true).",
			},
			"query": {
				Type:        "string",
				Description: "When annotate=true, optionally filter overlaid elements by substring.",
			},
			"max_nodes": {
				Type:        "integer",
				Description: "When annotate=true, maximum overlaid elements (default 100, range 10-200).",
			},
			"region": {
				Type:        "object",
				Description: "Optional window-relative logical crop rectangle for 1:1 zoomed inspection.",
				Properties: map[string]JSONSchema{
					"x":      {Type: "number"},
					"y":      {Type: "number"},
					"width":  {Type: "number"},
					"height": {Type: "number"},
				},
			},
			"max_dim": {
				Type:        "integer",
				Description: "Maximum pixel width or height after downscaling (default 1280, range 320-2048).",
			},
			"format": {
				Type:        "string",
				Description: "Image encoding format: 'png' (default, sharp UI text) or 'jpeg' (smaller payload).",
				Enum:        []string{"png", "jpeg"},
			},
			"quality": {
				Type:        "number",
				Description: "JPEG encoding quality between 0.3 and 1.0 (default 0.85).",
			},
			"background_only": {
				Type:        "boolean",
				Description: "Require strictly background capture for this call (cannot disable server --background-only).",
			},
		}),
		Annotations: readOnlyAnnotations("Capture Window Screenshot"),
	}, s.toolUIScreenshot)

	s.addRichTool(ToolDef{
		Name:        "ui_act",
		Description: "Perform a desktop UI action on macOS or Windows. Background-first by default: prefers Accessibility / UI Automation actions ('press', 'set_value', 'menu', 'focus', 'move_window', 'resize_window', 'minimize_window', 'unminimize_window', 'close_window') using ref handles (prefer sN:eM) or window_id, background AX/UIA hit-testing for coordinate 'click' (with automatic overlapping renderer PID discovery and one-shot tree-rebuild retry; on macOS, custom-drawn points without an AX element return an actionable error instead of silently dropping cg_pid mouse events), background menu shortcuts for 'hotkey', and PID/window-targeted 'type'/'scroll'. Pass background_only=true per call (or server --background-only) to strictly forbid foreground activation/HID. Actions requiring foreground HID ('drag', 'move', or background=false/activate=true) report foreground_required=true and automatically restore focus/cursor by default. Supports 'drag' with either (from_x, from_y, to_x, to_y) or (x, y, dx, dy), plus screenshot_after/inspect_after.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"action": {
				Type:        "string",
				Description: "Action to perform.",
				Enum:        append([]string(nil), validUIActActions...),
			},
			"ref": {
				Type:        "string",
				Description: "Element handle from ui_inspect or ui_screenshot(annotate=true) (prefer generation-qualified 's1:e12'; bare 'e12' also accepted) for press, set_value, focus, click, scroll, or type.",
			},
			"window_id": {
				Type:        "integer",
				Description: "Target window_id from ui_list_windows (always takes precedence for bounds, occlusion, and screenshot_after).",
			},
			"pid": {
				Type:        "integer",
				Description: "Target process ID when window_id is omitted, or optional child renderer PID paired with window_id for AX hit-testing.",
			},
			"app": {
				Type:        "string",
				Description: "Target application name or bundle_id.",
			},
			"coord_space": {
				Type:        "string",
				Description: "Coordinate system for x/y: 'window' (default when window_id/app set), 'image' (pixels on last ui_screenshot; rejected if window moved/resized), or 'screen' (global logical points).",
				Enum:        []string{"window", "image", "screen"},
			},
			"x": {
				Type:        "number",
				Description: "X coordinate in coord_space (or target screen X for move_window/resize_window, or drag start X when paired with dx/dy).",
			},
			"y": {
				Type:        "number",
				Description: "Y coordinate in coord_space (or target screen Y for move_window/resize_window, or drag start Y when paired with dx/dy).",
			},
			"width":  {Type: "number", Description: "Target window width in logical points for resize_window."},
			"height": {Type: "number", Description: "Target window height in logical points for resize_window."},
			"from_x": {Type: "number", Description: "Drag start X in coord_space."},
			"from_y": {Type: "number", Description: "Drag start Y in coord_space."},
			"to_x":   {Type: "number", Description: "Drag end X in coord_space."},
			"to_y":   {Type: "number", Description: "Drag end Y in coord_space."},
			"dx":     {Type: "number", Description: "Horizontal scroll lines (for action='scroll') or drag X delta (for action='drag' with x/y)."},
			"dy":     {Type: "number", Description: "Vertical scroll lines (negative = scroll down, positive = scroll up) or drag Y delta (for action='drag' with x/y)."},
			"text":   {Type: "string", Description: "UTF-8/CJK text for 'set_value' or 'type'."},
			"method": {
				Type:        "string",
				Description: "Text entry strategy for 'type': 'auto' (default: AX/UIA value -> PID/WM_CHAR unicode keystrokes in background, or paste in foreground), 'keystrokes', or 'paste' (foreground clipboard paste; blocked in --background-only mode).",
				Enum:        []string{"auto", "keystrokes", "paste"},
			},
			"clear":       {Type: "boolean", Description: "Clear existing text before typing/setting value."},
			"press_enter": {Type: "boolean", Description: "Send Enter/Confirm after setting value or typing."},
			"keys": {
				Type:        "array",
				Description: "Key chord for 'hotkey', e.g. ['cmd','l'], ['cmd','shift','g'], ['enter'], ['escape'].",
				Items:       &JSONSchema{Type: "string"},
			},
			"modifiers": {
				Type:        "array",
				Description: "Optional modifier keys held during click (e.g. ['cmd'], ['shift']).",
				Items:       &JSONSchema{Type: "string"},
			},
			"menu_path": {
				Type:        "array",
				Description: "Menu bar path for action='menu', e.g. ['File', 'New Window'].",
				Items:       &JSONSchema{Type: "string"},
			},
			"background": {
				Type:        "boolean",
				Description: "Run in background without stealing focus or moving the physical mouse (default true). Set false or activate=true when targeting custom-drawn surfaces without AX elements.",
			},
			"background_only": {
				Type:        "boolean",
				Description: "Enforce strict background-only mode for this call (blocks activate/raise/drag/move/paste/foreground fallback; cannot weaken server --background-only).",
			},
			"activate": {
				Type:        "boolean",
				Description: "Explicitly bring the target app to the foreground before acting (default false; blocked in --background-only mode).",
			},
			"restore_focus": {
				Type:        "boolean",
				Description: "Restore the previously active application after a foreground action finishes (default true when foreground activation occurs, except for activate/raise/open_app).",
			},
			"restore_cursor": {
				Type:        "boolean",
				Description: "Restore physical mouse pointer after foreground coordinate actions (default true).",
			},
			"fallback_click": {
				Type:        "boolean",
				Description: "For action='press', allow coordinate click fallback when AXPress fails (default true).",
			},
			"hold_ms": {
				Type:        "integer",
				Description: "Mouse button hold duration in ms for click actions (default 30, range 20-5000).",
			},
			"duration_ms": {
				Type:        "integer",
				Description: "Drag gesture duration in ms for action='drag' (default 250, range 50-3000).",
			},
			"wait_ms": {
				Type:        "integer",
				Description: "Wait duration in ms (for action='wait', max 10000; or post-action settle delay, default 120).",
			},
			"wait_for_query": {
				Type:        "string",
				Description: "For action='wait', poll UI tree until an element matching this substring appears (or disappears).",
			},
			"wait_until": {
				Type:        "string",
				Description: "Condition for wait_for_query: 'present' (default) or 'gone'.",
				Enum:        []string{"present", "gone"},
			},
			"timeout_ms":       {Type: "integer", Description: "Timeout in ms for wait_for_query (default 5000, max 15000)."},
			"inspect_after":    {Type: "boolean", Description: "Return updated ui_inspect nodes after the action."},
			"screenshot_after": {Type: "boolean", Description: "Capture and return updated window screenshot after the action."},
			"full_screen":      {Type: "boolean", Description: "When screenshot_after=true, capture full screen (disabled under --allow-app)."},
		}, "action"),
		Annotations: mutatingAnnotations("Perform Desktop UI Action", true, false),
	}, s.toolUIAct)

	s.registerBrowserTools()
	s.registerMobileTools()
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return in
}

func (s *Server) cuaGeneration() uint64 {
	if gp, ok := s.cua.(cuaGenerationProvider); ok {
		return gp.Generation()
	}
	return 0
}

func (s *Server) callCUA(ctx context.Context, op string, params map[string]any) (json.RawMessage, error) {
	if _, wrapped := s.cua.(*policyCUABackend); wrapped {
		return s.cua.Call(ctx, op, params)
	}
	merged := make(map[string]any, len(params)+2)
	for k, v := range params {
		merged[k] = v
	}
	merged["allowed_apps"] = nonNilStrings(s.allowedApps)
	if s.backgroundOnly {
		merged["background_only"] = true
	} else if _, exists := merged["background_only"]; !exists {
		merged["background_only"] = false
	}
	return s.cua.Call(ctx, op, merged)
}

func (s *Server) recordFilteredSnapshotRefs(snapID int, blocked map[string]string) {
	s.refGuard.Record(s.cuaGeneration(), snapID, blocked)
}

func (s *Server) isSnapshotRefBlocked(ref string) bool {
	return s.refGuard.IsBlocked(s.cuaGeneration(), ref)
}

func (s *Server) ensureTargetWindowAllowed(ctx context.Context, windowID int, app string, pid int) (*cuaWindowInfo, error) {
	// Reject explicitly blocked app names up front.
	if app != "" && isBlockedCUAApp(app, app) {
		return nil, fmt.Errorf("access to sensitive system application %q is blocked", app)
	}
	raw, err := s.callCUA(ctx, "list_windows", map[string]any{"include_offscreen": true})
	if err != nil {
		return nil, err
	}
	var listed struct {
		Windows []cuaWindowInfo `json:"windows"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		return nil, err
	}
	var target *cuaWindowInfo
	switch {
	case windowID > 0:
		for i := range listed.Windows {
			if listed.Windows[i].WindowID == windowID {
				target = &listed.Windows[i]
				break
			}
		}
		if target == nil {
			return nil, fmt.Errorf("window_id %d not found (window may have closed or rebuilt; call ui_list_windows to refresh)", windowID)
		}
	case pid > 0:
		for i := range listed.Windows {
			if listed.Windows[i].PID == pid && (target == nil || listed.Windows[i].IsOnScreen) {
				target = &listed.Windows[i]
				if target.IsOnScreen {
					break
				}
			}
		}
		if target == nil {
			return nil, fmt.Errorf("no window found for pid %d", pid)
		}
	case strings.TrimSpace(app) != "":
		lower := strings.ToLower(strings.TrimSpace(app))
		for i := range listed.Windows {
			w := &listed.Windows[i]
			if strings.ToLower(w.App) == lower || strings.ToLower(w.BundleName) == lower || strings.ToLower(w.BundleID) == lower {
				target = w
				if w.IsOnScreen {
					break
				}
			}
		}
		if target == nil {
			for i := range listed.Windows {
				w := &listed.Windows[i]
				if strings.Contains(strings.ToLower(w.App), lower) || strings.Contains(strings.ToLower(w.BundleName), lower) || strings.Contains(strings.ToLower(w.BundleID), lower) {
					target = w
					if w.IsOnScreen {
						break
					}
				}
			}
		}
		if target == nil {
			return nil, fmt.Errorf("no window found matching app %q", app)
		}
	default:
		for i := range listed.Windows {
			if listed.Windows[i].Frontmost && listed.Windows[i].IsOnScreen {
				target = &listed.Windows[i]
				break
			}
		}
		if target == nil && len(listed.Windows) > 0 {
			target = &listed.Windows[0]
		}
	}

	if target != nil {
		if isBlockedCUAApp(target.App, target.BundleID) || isBlockedCUAApp(target.BundleName, target.BundleID) {
			return nil, fmt.Errorf("access to sensitive system application %q (%s) is blocked", target.App, target.BundleID)
		}
		if !s.isAppAllowed(target.App, target.BundleName, target.BundleID) {
			return nil, fmt.Errorf("application %q (%s) is not permitted by --allow-app (%s)", target.App, target.BundleID, strings.Join(s.allowedApps, ", "))
		}
	} else if len(s.allowedApps) > 0 {
		return nil, fmt.Errorf("no permitted window found for --allow-app (%s)", strings.Join(s.allowedApps, ", "))
	}
	return target, nil
}

func (s *Server) toolUIListWindows(ctx context.Context, raw json.RawMessage) (string, error) {
	var args uiListWindowsArgs
	if err := decodeStrictCUAArgs(raw, &args); err != nil {
		return "", err
	}
	params := map[string]any{
		"app":               strings.TrimSpace(args.App),
		"include_offscreen": args.IncludeOffscreen,
	}
	if args.IncludeSmall {
		params["include_small"] = true
	}
	respRaw, err := s.callCUA(ctx, "list_windows", params)
	if err != nil {
		return "", err
	}
	var parsed struct {
		Accessibility   bool            `json:"accessibility"`
		ScreenRecording bool            `json:"screen_recording"`
		Windows         []cuaWindowInfo `json:"windows"`
	}
	if err := json.Unmarshal(respRaw, &parsed); err != nil {
		return "", err
	}
	filtered := make([]cuaWindowInfo, 0, len(parsed.Windows))
	for _, w := range parsed.Windows {
		if s.isAppAllowed(w.App, w.BundleName, w.BundleID) {
			filtered = append(filtered, w)
		}
	}
	return marshalToolJSON(map[string]any{
		"accessibility":    parsed.Accessibility,
		"screen_recording": parsed.ScreenRecording,
		"background_only":  s.backgroundOnly,
		"allowed_apps":     nonNilStrings(s.allowedApps),
		"windows":          filtered,
	})
}

func (a *uiInspectArgs) toParams() map[string]any {
	params := map[string]any{}
	if s := strings.TrimSpace(a.Scope); s != "" {
		params["scope"] = strings.ToLower(s)
	}
	if a.WindowID != nil {
		params["window_id"] = *a.WindowID
	}
	if s := strings.TrimSpace(a.App); s != "" {
		params["app"] = s
	}
	if a.PID != nil {
		params["pid"] = *a.PID
	}
	if a.Query != "" {
		params["query"] = a.Query
	}
	if a.InteractiveOnly != nil {
		params["interactive_only"] = *a.InteractiveOnly
	}
	if a.IncludeMenus != nil {
		params["include_menus"] = *a.IncludeMenus
	}
	if a.MaxDepth != nil {
		params["max_depth"] = *a.MaxDepth
	}
	if a.MaxNodes != nil {
		params["max_nodes"] = *a.MaxNodes
	}
	if a.MaxTextLength != nil {
		params["max_text_length"] = *a.MaxTextLength
	}
	if s := strings.TrimSpace(a.SubroleRoot); s != "" {
		params["subrole_root"] = s
	}
	if s := strings.TrimSpace(a.RoleRoot); s != "" {
		params["role_root"] = s
	}
	if a.WebOnly != nil {
		params["web_only"] = *a.WebOnly
	}
	if a.RecordSnapshot != nil {
		params["record_snapshot"] = *a.RecordSnapshot
	}
	if a.PreserveLatestRefs != nil {
		params["preserve_latest_refs"] = *a.PreserveLatestRefs
	}
	return params
}

func (s *Server) toolUIInspect(ctx context.Context, raw json.RawMessage) (string, error) {
	var args uiInspectArgs
	if err := decodeStrictCUAArgs(raw, &args); err != nil {
		return "", err
	}
	scope := strings.ToLower(strings.TrimSpace(args.Scope))
	if scope != "" && scope != "window" && scope != "dock" && scope != "menubar" {
		return "", fmt.Errorf("invalid scope %q; expected 'window', 'dock', or 'menubar'", args.Scope)
	}
	if args.WindowID != nil && *args.WindowID <= 0 {
		return "", fmt.Errorf("window_id must be a positive integer, got %d", *args.WindowID)
	}
	if args.PID != nil && *args.PID <= 0 {
		return "", fmt.Errorf("pid must be a positive integer, got %d", *args.PID)
	}
	if args.MaxDepth != nil && *args.MaxDepth <= 0 {
		return "", fmt.Errorf("max_depth must be a positive integer, got %d", *args.MaxDepth)
	}
	if args.MaxNodes != nil && *args.MaxNodes <= 0 {
		return "", fmt.Errorf("max_nodes must be a positive integer, got %d", *args.MaxNodes)
	}
	if args.MaxTextLength != nil && *args.MaxTextLength <= 0 {
		return "", fmt.Errorf("max_text_length must be a positive integer, got %d", *args.MaxTextLength)
	}
	if strings.TrimSpace(args.SubroleRoot) != "" && (strings.TrimSpace(args.RoleRoot) != "" || (args.WebOnly != nil && *args.WebOnly)) {
		return "", errors.New("subrole_root cannot be combined with role_root or web_only")
	}

	params := args.toParams()
	if scope == "dock" || scope == "menubar" {
		respRaw, err := s.callCUA(ctx, "inspect", params)
		if err != nil {
			return "", err
		}
		var obj map[string]any
		if err := json.Unmarshal(respRaw, &obj); err != nil {
			return string(respRaw), nil
		}
		blockedRefs := s.filterScopeInspectNodes(scope, obj)
		s.recordFilteredSnapshotRefs(respInt(obj["snapshot"]), blockedRefs)
		return marshalToolJSON(obj)
	}

	wid := derefInt(args.WindowID)
	pid := derefInt(args.PID)
	target, err := s.ensureTargetWindowAllowed(ctx, wid, args.App, pid)
	if err != nil {
		return "", err
	}
	if target != nil && wid == 0 {
		params["window_id"] = target.WindowID
	}
	respRaw, err := s.callCUA(ctx, "inspect", params)
	if err != nil {
		return "", err
	}
	var obj map[string]any
	if err := json.Unmarshal(respRaw, &obj); err != nil {
		return string(respRaw), nil
	}
	s.recordFilteredSnapshotRefs(respInt(obj["snapshot"]), nil)
	return marshalToolJSON(obj)
}

func firstNonEmptyCUA(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func (a *uiScreenshotArgs) toParams() map[string]any {
	params := map[string]any{}
	if a.WindowID != nil {
		params["window_id"] = *a.WindowID
	}
	if s := strings.TrimSpace(a.App); s != "" {
		params["app"] = s
	}
	if a.PID != nil {
		params["pid"] = *a.PID
	}
	if a.FullScreen {
		params["full_screen"] = true
	}
	if a.Annotate {
		params["annotate"] = true
	}
	if a.InteractiveOnly != nil {
		params["interactive_only"] = *a.InteractiveOnly
	}
	if a.Query != "" {
		params["query"] = a.Query
	}
	if a.MaxNodes != nil {
		params["max_nodes"] = *a.MaxNodes
	}
	if a.Region != nil {
		params["region"] = map[string]any{
			"x":      a.Region.X,
			"y":      a.Region.Y,
			"width":  a.Region.Width,
			"height": a.Region.Height,
		}
	}
	if a.MaxDim != nil {
		params["max_dim"] = *a.MaxDim
	}
	if s := strings.TrimSpace(a.Format); s != "" {
		params["format"] = strings.ToLower(s)
	}
	if a.Quality != nil {
		params["quality"] = *a.Quality
	}
	if a.BackgroundOnly != nil {
		params["background_only"] = *a.BackgroundOnly
	}
	return params
}

func (s *Server) toolUIScreenshot(ctx context.Context, raw json.RawMessage) (toolOutput, error) {
	var args uiScreenshotArgs
	if err := decodeStrictCUAArgs(raw, &args); err != nil {
		return toolOutput{}, err
	}
	if s.backgroundOnly && args.BackgroundOnly != nil && !*args.BackgroundOnly {
		return toolOutput{}, errors.New("background_only=false cannot override server --background-only mode")
	}
	if args.WindowID != nil && *args.WindowID <= 0 {
		return toolOutput{}, fmt.Errorf("window_id must be a positive integer, got %d", *args.WindowID)
	}
	if args.PID != nil && *args.PID <= 0 {
		return toolOutput{}, fmt.Errorf("pid must be a positive integer, got %d", *args.PID)
	}
	params := args.toParams()
	if args.FullScreen {
		if len(s.allowedApps) > 0 {
			return toolOutput{}, errors.New("full_screen capture is disabled when --allow-app restricts target apps; specify window_id or app")
		}
	} else {
		wid := derefInt(args.WindowID)
		pid := derefInt(args.PID)
		target, err := s.ensureTargetWindowAllowed(ctx, wid, args.App, pid)
		if err != nil {
			return toolOutput{}, err
		}
		if target != nil && wid == 0 {
			params["window_id"] = target.WindowID
		}
	}

	respRaw, err := s.callCUA(ctx, "screenshot", params)
	if err != nil {
		return toolOutput{}, err
	}
	if args.Annotate {
		var m map[string]any
		if json.Unmarshal(respRaw, &m) == nil {
			if snap := respInt(m["snapshot"]); snap > 0 {
				s.recordFilteredSnapshotRefs(snap, nil)
			}
		}
	}
	return extractScreenshotOutput(respRaw)
}

func extractScreenshotOutput(respRaw json.RawMessage) (toolOutput, error) {
	var m map[string]any
	if err := json.Unmarshal(respRaw, &m); err != nil {
		return toolOutput{}, err
	}
	b64, _ := m["image_base64"].(string)
	mime, _ := m["mime_type"].(string)
	delete(m, "image_base64")
	txt, err := marshalToolJSON(m)
	if err != nil {
		return toolOutput{}, err
	}
	var imgs []imageContent
	if b64 != "" {
		if mime == "" {
			mime = "image/png"
		}
		imgs = append(imgs, imageContent{Data: b64, MimeType: mime})
	}
	return toolOutput{Text: txt, Images: imgs}, nil
}

func (a *uiActArgs) toParams(action string) (map[string]any, error) {
	params := map[string]any{"action": action}
	if s := strings.TrimSpace(a.Ref); s != "" {
		params["ref"] = s
	}
	if a.WindowID != nil {
		params["window_id"] = *a.WindowID
	}
	if a.PID != nil {
		params["pid"] = *a.PID
	}
	if s := strings.TrimSpace(a.App); s != "" {
		params["app"] = s
	}
	if s := strings.TrimSpace(a.CoordSpace); s != "" {
		params["coord_space"] = strings.ToLower(s)
	}
	if a.X != nil {
		params["x"] = *a.X
	}
	if a.Y != nil {
		params["y"] = *a.Y
	}
	if a.Width != nil {
		params["width"] = *a.Width
	}
	if a.Height != nil {
		params["height"] = *a.Height
	}
	if action == "drag" {
		hasFromTo := a.FromX != nil && a.FromY != nil && a.ToX != nil && a.ToY != nil
		hasXYDelta := a.X != nil && a.Y != nil && (a.DX != nil || a.DY != nil)
		if hasFromTo {
			params["from_x"] = *a.FromX
			params["from_y"] = *a.FromY
			params["to_x"] = *a.ToX
			params["to_y"] = *a.ToY
		} else if hasXYDelta {
			dx := 0.0
			dy := 0.0
			if a.DX != nil {
				dx = *a.DX
			}
			if a.DY != nil {
				dy = *a.DY
			}
			params["from_x"] = *a.X
			params["from_y"] = *a.Y
			params["to_x"] = *a.X + dx
			params["to_y"] = *a.Y + dy
		} else {
			return nil, errors.New("drag requires either (from_x, from_y, to_x, to_y) or (x, y, dx, dy)")
		}
	} else {
		if a.FromX != nil {
			params["from_x"] = *a.FromX
		}
		if a.FromY != nil {
			params["from_y"] = *a.FromY
		}
		if a.ToX != nil {
			params["to_x"] = *a.ToX
		}
		if a.ToY != nil {
			params["to_y"] = *a.ToY
		}
		if a.DX != nil {
			params["dx"] = int(math.Round(*a.DX))
		}
		if a.DY != nil {
			params["dy"] = int(math.Round(*a.DY))
		}
	}
	if a.Text != "" {
		params["text"] = a.Text
	}
	if s := strings.TrimSpace(a.Method); s != "" {
		params["method"] = strings.ToLower(s)
	}
	if a.Clear != nil {
		params["clear"] = *a.Clear
	}
	if a.PressEnter != nil {
		params["press_enter"] = *a.PressEnter
	}
	if len(a.Keys) > 0 {
		params["keys"] = a.Keys
	}
	if len(a.Modifiers) > 0 {
		params["modifiers"] = a.Modifiers
	}
	if len(a.MenuPath) > 0 {
		params["menu_path"] = a.MenuPath
	}
	if a.Background != nil {
		params["background"] = *a.Background
	}
	if a.BackgroundOnly != nil {
		params["background_only"] = *a.BackgroundOnly
	}
	if a.Activate != nil {
		params["activate"] = *a.Activate
	}
	if a.RestoreFocus != nil {
		params["restore_focus"] = *a.RestoreFocus
	}
	if a.RestoreCursor != nil {
		params["restore_cursor"] = *a.RestoreCursor
	}
	if a.FallbackClick != nil {
		params["fallback_click"] = *a.FallbackClick
	}
	if a.HoldMS != nil {
		params["hold_ms"] = *a.HoldMS
	}
	if a.DurationMS != nil {
		params["duration_ms"] = *a.DurationMS
	}
	if a.WaitMS != nil {
		params["wait_ms"] = *a.WaitMS
	}
	if strings.TrimSpace(a.WaitForQuery) != "" {
		params["wait_for_query"] = a.WaitForQuery
	}
	if s := strings.TrimSpace(a.WaitUntil); s != "" {
		params["wait_until"] = strings.ToLower(s)
	}
	if a.TimeoutMS != nil {
		params["timeout_ms"] = *a.TimeoutMS
	}
	if a.InspectAfter {
		params["inspect_after"] = true
	}
	if a.ScreenshotAfter {
		params["screenshot_after"] = true
	}
	if a.FullScreen {
		params["full_screen"] = true
	}
	return params, nil
}

func unsupportedUIActionError(action string) error {
	hint := ""
	switch action {
	case "key", "shortcut", "press_key":
		hint = ` (did you mean "hotkey"?)`
	case "tap":
		hint = ` (did you mean "press" or "click"?)`
	case "swipe":
		hint = ` (did you mean "drag" or "scroll"?)`
	case "launch", "launch_app", "open":
		hint = ` (did you mean "open_app"?)`
	case "close", "quit", "terminate_app":
		hint = ` (did you mean "close_window" or "quit_app"?)`
	}
	return fmt.Errorf("unsupported action %q%s; valid actions: %s", action, hint, strings.Join(validUIActActions, ", "))
}

func (s *Server) toolUIAct(ctx context.Context, raw json.RawMessage) (toolOutput, error) {
	var args uiActArgs
	if err := decodeStrictCUAArgs(raw, &args); err != nil {
		return toolOutput{}, err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action == "" {
		return toolOutput{}, fmt.Errorf("action is required; valid actions: %s", strings.Join(validUIActActions, ", "))
	}
	if !validUIActActionSet[action] {
		return toolOutput{}, unsupportedUIActionError(action)
	}
	if s.backgroundOnly && args.BackgroundOnly != nil && !*args.BackgroundOnly {
		return toolOutput{}, errors.New("background_only=false cannot override server --background-only mode")
	}
	if args.WindowID != nil && *args.WindowID <= 0 {
		return toolOutput{}, fmt.Errorf("window_id must be a positive integer, got %d", *args.WindowID)
	}
	if args.PID != nil && *args.PID <= 0 {
		return toolOutput{}, fmt.Errorf("pid must be a positive integer, got %d", *args.PID)
	}
	if action == "resize_window" && (args.X != nil) != (args.Y != nil) {
		return toolOutput{}, errors.New("resize_window requires both 'x' and 'y' when repositioning the window origin")
	}

	wid := derefInt(args.WindowID)
	pid := derefInt(args.PID)
	app := args.App
	ref := args.Ref
	coordLower := strings.ToLower(strings.TrimSpace(args.CoordSpace))
	if coordLower != "" && coordLower != "window" && coordLower != "image" && coordLower != "screen" {
		return toolOutput{}, fmt.Errorf("invalid coord_space %q; expected 'window', 'image', or 'screen'", args.CoordSpace)
	}

	if args.FullScreen && args.ScreenshotAfter && len(s.allowedApps) > 0 {
		return toolOutput{}, errors.New("full_screen capture is disabled when --allow-app restricts target apps; specify window_id or app")
	}
	if s.isSnapshotRefBlocked(ref) {
		return toolOutput{}, fmt.Errorf("ui ref %q belongs to a blocked or non-permitted application", strings.TrimSpace(ref))
	}

	effectiveBackgroundOnly := s.backgroundOnly || (args.BackgroundOnly != nil && *args.BackgroundOnly)
	if effectiveBackgroundOnly {
		if action == "activate" || action == "raise" {
			return toolOutput{}, fmt.Errorf("action %q requires foreground activation, which is blocked in --background-only mode", action)
		}
		if action == "drag" || action == "move" {
			return toolOutput{}, fmt.Errorf("action %q requires physical mouse/foreground input, which is blocked in --background-only mode", action)
		}
		if args.Activate != nil && *args.Activate {
			return toolOutput{}, errors.New("activate=true is blocked in --background-only mode")
		}
		if args.Background != nil && !*args.Background {
			return toolOutput{}, errors.New("background=false is blocked in --background-only mode")
		}
		if action == "type" {
			if strings.EqualFold(strings.TrimSpace(args.Method), "paste") {
				return toolOutput{}, errors.New("type with method='paste' modifies the global clipboard and is blocked in --background-only mode; use method='auto' or action='set_value'")
			}
			hasCoords := args.X != nil && args.Y != nil
			if strings.TrimSpace(ref) == "" && wid == 0 && pid == 0 && strings.TrimSpace(app) == "" && !hasCoords {
				return toolOutput{}, errors.New("type in --background-only mode requires ref, window_id, app, pid, or coordinates so text is never sent to the user's active window")
			}
		}
		if action == "hotkey" && wid == 0 && pid == 0 && strings.TrimSpace(app) == "" {
			return toolOutput{}, errors.New("hotkey in --background-only mode requires window_id, app, or pid so keystrokes are never sent to the user's active window")
		}
	}

	params, err := args.toParams(action)
	if err != nil {
		return toolOutput{}, err
	}
	if effectiveBackgroundOnly {
		params["background"] = true
		params["activate"] = false
		params["background_only"] = true
	}

	hasWaitQuery := strings.TrimSpace(args.WaitForQuery) != ""
	validatedTarget := false

	// Enforce app allowlist & sensitive-app blocklist before executing actions.
	if action == "open_app" || action == "quit_app" {
		trimmedApp := strings.TrimSpace(app)
		if trimmedApp == "" {
			return toolOutput{}, fmt.Errorf("%s requires 'app'", action)
		}
		if strings.ContainsAny(trimmedApp, `/\`) || strings.Contains(trimmedApp, "..") {
			return toolOutput{}, fmt.Errorf("invalid application name %q: file paths are not permitted", trimmedApp)
		}
		if isBlockedCUAApp(trimmedApp, trimmedApp) {
			return toolOutput{}, fmt.Errorf("access to sensitive system application %q is blocked", trimmedApp)
		}
		if !s.isAppAllowed(trimmedApp, trimmedApp, trimmedApp) {
			return toolOutput{}, fmt.Errorf("application %q is not permitted by --allow-app (%s)", trimmedApp, strings.Join(s.allowedApps, ", "))
		}
		validatedTarget = true
	} else if action != "wait" || hasWaitQuery {
		if strings.TrimSpace(ref) == "" && coordLower != "image" {
			if coordLower == "screen" && len(s.allowedApps) > 0 && wid == 0 && pid == 0 && strings.TrimSpace(app) == "" {
				return toolOutput{}, errors.New("global coord_space='screen' without window_id/app is disallowed when --allow-app is configured")
			}
			if wid > 0 || pid > 0 || strings.TrimSpace(app) != "" || coordLower != "screen" {
				target, err := s.ensureTargetWindowAllowed(ctx, wid, app, pid)
				if err != nil {
					return toolOutput{}, err
				}
				validatedTarget = true
				if target != nil && wid == 0 && (action == "activate" || action == "raise" || action == "menu" ||
					action == "move_window" || action == "resize_window" || action == "minimize_window" ||
					action == "unminimize_window" || action == "close_window" || coordLower != "screen") {
					params["window_id"] = target.WindowID
					wid = target.WindowID
				}
			}
		} else if coordLower == "image" && (wid > 0 || pid > 0 || strings.TrimSpace(app) != "") {
			if _, err := s.ensureTargetWindowAllowed(ctx, wid, app, pid); err != nil {
				return toolOutput{}, err
			}
			validatedTarget = true
		}
	}

	// Guard post-action inspect_after / screenshot_after even when action='wait' or coord_space='screen'.
	if (args.InspectAfter || (args.ScreenshotAfter && !args.FullScreen)) && !validatedTarget && strings.TrimSpace(ref) == "" && coordLower != "image" {
		target, err := s.ensureTargetWindowAllowed(ctx, wid, app, pid)
		if err != nil {
			return toolOutput{}, err
		}
		if target != nil && wid == 0 {
			params["window_id"] = target.WindowID
		}
	}

	respRaw, err := s.callCUA(ctx, "act", params)
	if err != nil {
		return toolOutput{}, err
	}
	var m map[string]any
	if err := json.Unmarshal(respRaw, &m); err != nil {
		return toolOutput{Text: string(respRaw)}, nil
	}
	if insp, ok := m["inspect"].(map[string]any); ok {
		inspScope, _ := insp["scope"].(string)
		inspScope = strings.ToLower(strings.TrimSpace(inspScope))
		var blocked map[string]string
		if inspScope == "dock" || inspScope == "menubar" {
			blocked = s.filterScopeInspectNodes(inspScope, insp)
		}
		s.recordFilteredSnapshotRefs(respInt(insp["snapshot"]), blocked)
	}
	var imgs []imageContent
	if shot, ok := m["screenshot"].(map[string]any); ok {
		b64, _ := shot["image_base64"].(string)
		mime, _ := shot["mime_type"].(string)
		delete(shot, "image_base64")
		if b64 != "" {
			if mime == "" {
				mime = "image/png"
			}
			imgs = append(imgs, imageContent{Data: b64, MimeType: mime})
		}
	}
	txt, err := marshalToolJSON(m)
	if err != nil {
		return toolOutput{}, err
	}
	return toolOutput{Text: txt, Images: imgs}, nil
}

func (s *Server) filterScopeInspectNodes(scope string, obj map[string]any) map[string]string {
	blockedRefs := map[string]string{}
	rawNodes, ok := obj["nodes"].([]any)
	if !ok {
		return blockedRefs
	}
	filtered := make([]any, 0, len(rawNodes))
	for _, rn := range rawNodes {
		nm, ok := rn.(map[string]any)
		if !ok {
			continue
		}
		ref, _ := nm["ref"].(string)
		appName, _ := nm["app"].(string)
		bundleName, _ := nm["bundle_name"].(string)
		title, _ := nm["title"].(string)
		bid, _ := nm["bundle_id"].(string)
		if bundleName == "" {
			if scope == "dock" {
				bundleName = title
			} else {
				bundleName = appName
			}
		}
		var permitted bool
		if scope == "dock" {
			if isBlockedCUAApp(title, bid) || isBlockedCUAApp(bundleName, bid) {
				permitted = false
			} else if len(s.allowedApps) == 0 {
				permitted = true
			} else {
				permitted = s.isAppAllowed(title, bundleName, bid) || s.isAppAllowed("Dock", "Dock", "com.apple.dock")
			}
		} else {
			permitted = s.isAppAllowed(appName, bundleName, bid)
		}
		if permitted {
			filtered = append(filtered, nm)
		} else if strings.TrimSpace(ref) != "" {
			blockedRefs[strings.TrimSpace(ref)] = firstNonEmptyCUA(title, appName, bid)
		}
	}
	obj["nodes"] = filtered
	obj["node_count"] = len(filtered)
	return blockedRefs
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func respInt(v any) int {
	if n, ok := paramInt(v); ok {
		return n
	}
	return 0
}
