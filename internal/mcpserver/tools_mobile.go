package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var validMobileActActions = []string{"tap", "double_tap", "long_press", "swipe", "touch_down", "touch_move", "touch_up", "touch_cancel", "touch_path", "pinch", "type", "key", "launch_app", "terminate_app", "open_url", "wait", "status", "keep_awake"}

// mobileActionAliasHints maps common desktop/other-framework action names to mobile_act actions.
var mobileActionAliasHints = map[string]string{
	"click":         "tap",
	"press":         "tap",
	"touch":         "tap",
	"double_click":  "double_tap",
	"doubletap":     "double_tap",
	"long_tap":      "long_press",
	"longpress":     "long_press",
	"right_click":   "long_press",
	"scroll":        "swipe",
	"drag":          "swipe",
	"fling":         "swipe",
	"hotkey":        "key",
	"press_key":     "key",
	"keyevent":      "key",
	"input":         "type",
	"type_text":     "type",
	"input_text":    "type",
	"set_value":     "type",
	"sleep":         "wait",
	"delay":         "wait",
	"open_app":      "launch_app",
	"launch":        "launch_app",
	"start_app":     "launch_app",
	"close_app":     "terminate_app",
	"quit_app":      "terminate_app",
	"kill_app":      "terminate_app",
	"stop_app":      "terminate_app",
	"open":          "open_url",
	"deeplink":      "open_url",
	"zoom":          "pinch",
	"move":          "touch_move",
	"mouse_down":    "touch_down",
	"mouse_up":      "touch_up",
	"gesture":       "touch_path",
	"path":          "touch_path",
	"cancel":        "touch_cancel",
	"swipe_up":      "swipe (with direction='up')",
	"swipe_down":    "swipe (with direction='down')",
	"swipe_left":    "swipe (with direction='left')",
	"swipe_right":   "swipe (with direction='right')",
	"press_back":    "key (with key='back')",
	"back":          "key (with key='back')",
	"home":          "key (with key='home')",
	"enter":         "key (with key='enter')",
	"wake":          "key (with key='wakeup')",
	"wakeup":        "key (with key='wakeup')",
	"unlock":        "key (with key='wakeup')",
	"state":         "status",
	"info":          "status",
	"screenshot":    "wait (with screenshot_after=true), or use mobile_screenshot",
	"inspect":       "wait (with inspect_after=true), or use mobile_inspect",
	"wait_for_text": "wait (with wait_for_ocr or wait_for_query)",
}

var mobileCommonFieldHints = map[string]string{
	"device":   "device_id",
	"serial":   "device_id",
	"udid":     "device_id",
	"id":       "device_id",
	"os":       "platform",
	"wda":      "wda_url",
	"offline":  "include_offline",
	"wdaurl":   "wda_url",
	"deviceid": "device_id",
}

var mobileInspectFieldHints = mergeMobileHints(mobileCommonFieldHints, map[string]string{
	"filter":        "query",
	"text":          "query",
	"limit":         "max_nodes",
	"max":           "max_nodes",
	"interactive":   "interactive_only",
	"ocr":           "ocr_fallback",
	"ocr_language":  "ocr_languages",
	"languages":     "ocr_languages",
	"annotate":      "(not supported here; use mobile_screenshot(annotate=true))",
	"detect_visual": "(not supported here; use mobile_screenshot(detect_visual=true))",
})

var mobileScreenshotFieldHints = mergeMobileHints(mobileCommonFieldHints, map[string]string{
	"ocr_fallback":   "ocr",
	"ocr_language":   "ocr_languages",
	"languages":      "ocr_languages",
	"crop":           "region",
	"rect":           "region",
	"max_size":       "max_dim",
	"max_width":      "max_dim",
	"size":           "max_dim",
	"image_format":   "format",
	"quality":        "format (png|jpeg)",
	"save":           "save_temp",
	"save_path":      "output_path",
	"file_path":      "output_path",
	"path":           "output_path",
	"colors":         "find_colors",
	"points":         "sample_points",
	"samples":        "sample_points",
	"probe_points":   "sample_points",
	"no_image":       "include_image=false",
	"som":            "annotate",
	"visual":         "detect_visual",
	"detect":         "detect_visual",
	"show_grid":      "grid",
	"interactive":    "interactive_only",
	"screenshot_max": "max_dim",
})

var mobileActFieldHints = mergeMobileHints(mobileCommonFieldHints, map[string]string{
	"end_x":             "to_x",
	"end_y":             "to_y",
	"start_x":           "from_x",
	"start_y":           "from_y",
	"x1":                "from_x",
	"y1":                "from_y",
	"x2":                "to_x",
	"y2":                "to_y",
	"target_x":          "to_x",
	"target_y":          "to_y",
	"delta_x":           "dx",
	"delta_y":           "dy",
	"offset_x":          "dx",
	"offset_y":          "dy",
	"duration":          "duration_ms",
	"durationms":        "duration_ms",
	"hold_ms":           "duration_ms (long_press) or hold_end_ms (swipe)",
	"delay_ms":          "wait_ms",
	"sleep_ms":          "wait_ms",
	"settle_ms":         "wait_ms",
	"wait":              "wait_ms",
	"waitms":            "wait_ms",
	"timeout":           "timeout_ms",
	"keycode":           "key",
	"keys":              "key",
	"hotkey":            "key",
	"package":           "app",
	"package_name":      "app",
	"bundle_id":         "app",
	"bundle":            "app",
	"activity":          "app",
	"link":              "url",
	"deeplink":          "url",
	"element":           "ref",
	"handle":            "ref",
	"element_id":        "ref",
	"value":             "text",
	"input":             "text",
	"submit":            "press_enter",
	"enter":             "press_enter",
	"clear_text":        "clear",
	"clear_first":       "clear",
	"coordinate_space":  "coord_space",
	"coords":            "coord_space",
	"space":             "coord_space",
	"dir":               "direction",
	"zoom":              "scale",
	"screenshot":        "screenshot_after",
	"inspect":           "inspect_after",
	"query":             "wait_for_query (action='wait') or selector",
	"text_query":        "wait_for_query",
	"wait_for_text":     "wait_for_ocr",
	"ocr":               "ocr_text",
	"ocr_query":         "ocr_text",
	"tap_text":          "ocr_text",
	"ocr_language":      "ocr_languages",
	"languages":         "ocr_languages",
	"until":             "until_selector (swipe) or wait_until (wait)",
	"pointer":           "pointer_id",
	"finger":            "pointer_id",
	"path":              "points",
	"waypoints":         "points",
	"stable":            "wait_for='stable'",
	"settle":            "wait_for='settle'",
	"stay_awake":        "enable (with action='keep_awake')",
	"stay_on":           "enable (with action='keep_awake')",
	"input_method":      "method",
	"interval_ms":       "poll_ms",
	"repeat":            "(not supported; use run_batch)",
	"background":        "(not applicable to mobile_act)",
	"window_id":         "(desktop-only; use ui_act)",
	"on_occluded":       "(desktop-only; use ui_act)",
	"screenshot_scale":  "screenshot_max_dim",
	"screenshot_size":   "screenshot_max_dim",
	"screenshot_jpeg":   "screenshot_format",
	"screenshot_region": "(not supported; call mobile_screenshot with region)",
})

func mergeMobileHints(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

var reJSONUnknownField = regexp.MustCompile(`unknown field "([^"]+)"`)

// decodeStrictMobileArgs decodes mobile_* tool arguments with DisallowUnknownFields and
// attaches a targeted "did you mean" hint for common argument-name aliases.
func decodeStrictMobileArgs(raw json.RawMessage, dst any, hints map[string]string) error {
	err := decodeStrictCUAArgs(raw, dst)
	if err == nil {
		return nil
	}
	if m := reJSONUnknownField.FindStringSubmatch(err.Error()); len(m) == 2 {
		field := m[1]
		key := strings.ToLower(strings.TrimSpace(field))
		if hint, ok := hints[key]; ok {
			if strings.HasPrefix(hint, "(") {
				return fmt.Errorf("invalid arguments: unknown field %q %s", field, hint)
			}
			if strings.ContainsAny(hint, " ='") {
				return fmt.Errorf("invalid arguments: unknown field %q (did you mean %s?)", field, hint)
			}
			return fmt.Errorf("invalid arguments: unknown field %q (did you mean %q?)", field, hint)
		}
		return fmt.Errorf("invalid arguments: unknown field %q; see the tool's input schema for accepted fields", field)
	}
	return err
}

func validateMobileActAction(raw string) error {
	action := strings.ToLower(strings.TrimSpace(raw))
	if action == "" {
		return errors.New("action is required")
	}
	for _, a := range validMobileActActions {
		if a == action {
			return nil
		}
	}
	if hint, ok := mobileActionAliasHints[action]; ok {
		return fmt.Errorf("unsupported mobile_act action %q (did you mean %s?)", raw, hint)
	}
	valid := append([]string(nil), validMobileActActions...)
	sort.Strings(valid)
	return fmt.Errorf("unsupported mobile_act action %q (expected one of: %s)", raw, strings.Join(valid, ", "))
}

func (s *Server) registerMobileTools() {
	s.addTool(ToolDef{
		Name:        "mobile_list_devices",
		Description: "List connected Android (adb real devices & emulators) and iOS (Xcode simulators & connected physical devices via simctl/devicectl) targets along with detected capabilities (adb, simctl, devicectl, idb, WDA, Xcode DeviceHub/Simulator, iPhone Mirroring). Always start mobile automation here.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"platform": {
				Type:        "string",
				Description: "Filter by platform: 'all' (default), 'android', or 'ios'.",
				Enum:        []string{"all", "android", "ios"},
			},
			"include_offline": {
				Type:        "boolean",
				Description: "Also include shutdown simulators, offline devices, and stopped Android AVDs (default false).",
			},
			"wda_url": {
				Type:        "string",
				Description: "Optional WebDriverAgent URL (e.g. 'http://127.0.0.1:8100'; falls back to GBX_WDA_URL).",
			},
		}),
		Annotations: readOnlyAnnotations("List Mobile Devices"),
	}, s.toolMobileListDevices)

	s.addTool(ToolDef{
		Name:        "mobile_inspect",
		Description: "Inspect an Android or iOS device's semantic Accessibility UI tree (buttons, inputs, labels, resource IDs, device-pixel bounds) and assign short handles (e1, e2, ...) for reliable mobile_act tapping/typing without blind coordinates. Automatically redacts password fields. Uses adb uiautomator on Android, and WDA / idb / macOS Xcode DeviceHub or Simulator iOSContentGroup on iOS.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"device_id": {
				Type:        "string",
				Description: "Target device_id or name from mobile_list_devices (optional when only one active device exists).",
			},
			"platform": {
				Type:        "string",
				Description: "Optional platform disambiguator: 'android' or 'ios'.",
				Enum:        []string{"android", "ios"},
			},
			"query": {
				Type:        "string",
				Description: "Optional case-insensitive filter across role, resource_id, text, and description.",
			},
			"interactive_only": {
				Type:        "boolean",
				Description: "Return only interactive controls (buttons, text fields, switches, cells).",
			},
			"max_nodes": {
				Type:        "integer",
				Description: "Maximum returned nodes (default 150, max 400).",
			},
			"ocr_fallback": {
				Type:        "boolean",
				Description: "When the Accessibility tree is sparse/empty (WebViews, mini-programs, canvases), run host-native OCR (Apple Vision via the GBX macOS desktop helper) and return recognized text boxes as ocr_elements with refs t1, t2... usable in mobile_act(ref='t1').",
			},
			"ocr_languages": {
				Type:        "array",
				Description: "OCR recognition languages (default ['zh-Hans', 'en-US']).",
				Items:       &JSONSchema{Type: "string"},
			},
			"wda_url": {
				Type:        "string",
				Description: "Optional WebDriverAgent URL for physical iOS / Simulator.",
			},
		}),
		Annotations: readOnlyAnnotations("Inspect Mobile UI Tree"),
	}, s.toolMobileInspect)

	s.addRichTool(ToolDef{
		Name:        "mobile_screenshot",
		Description: "Silently capture a background screenshot from an Android (fast raw USB / Wi-Fi gzip / Android CLI CV) or iOS (simctl / devicectl / WDA / iPhone Mirroring) device without stealing macOS focus. Returns an image content block plus exact device_width/device_height, orientation, and scale_x/scale_y for zero-drift coord_space='image' actions in mobile_act. Set annotate=true for Accessibility Set-of-Marks badges (e1, e2...), detect_visual=true for computer-vision UI/object boxes with clickable refs (v1, v2... via Google Android CLI CV when installed or pure-Go CV fallback on Android/iOS), find_colors for color-blob centroids, or grid=true for coordinate grids. Held touch pointers are marked as T0/T1.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"device_id": {
				Type:        "string",
				Description: "Target device_id or name from mobile_list_devices (optional when only one active device exists).",
			},
			"platform": {
				Type:        "string",
				Description: "Optional platform disambiguator: 'android' or 'ios'.",
				Enum:        []string{"android", "ios"},
			},
			"annotate": {
				Type:        "boolean",
				Description: "Overlay color-coded Set-of-Marks bounding boxes and ref badges (e1, e2, ...) from Accessibility inspection onto the mobile screenshot and return a compact element legend.",
			},
			"detect_visual": {
				Type:        "boolean",
				Description: "Run computer-vision element detection (Google Android CLI `android screen capture --annotate` when installed, or built-in pure-Go edge/shape detector on iOS/Android) to detect UI icons/buttons/objects on sparse canvases (WebViews, Flutter, Unity, games) and register clickable refs (v1, v2...) usable directly in mobile_act(ref='v1').",
			},
			"min_round": {
				Type:        "number",
				Description: "Optional circularity filter (0..1, e.g. 0.7 for circular icons/targets) when detect_visual=true.",
			},
			"interactive_only": {
				Type:        "boolean",
				Description: "When annotate=true, annotate only interactive controls (default true).",
			},
			"query": {
				Type:        "string",
				Description: "When annotate=true, optionally filter overlaid elements by substring.",
			},
			"grid": {
				Type:        "boolean",
				Description: "Overlay a semi-transparent coordinate grid with numbered image-pixel ticks (matching coord_space='image') for high-precision game/canvas targeting.",
			},
			"grid_step": {
				Type:        "integer",
				Description: "Optional pixel spacing between major grid lines when grid=true (range 20-500; auto-chosen if omitted).",
			},
			"markers": {
				Type:        "array",
				Description: "Optional crosshair markers to draw onto the screenshot for visual coordinate verification.",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"x":           {Type: "number"},
						"y":           {Type: "number"},
						"label":       {Type: "string"},
						"color":       {Type: "string"},
						"coord_space": {Type: "string", Enum: []string{"image", "device", "percent", "fraction"}},
					},
					Required: []string{"x", "y"},
				},
			},
			"lines": {
				Type:        "array",
				Description: "Optional reference guide lines to draw onto the screenshot (e.g. geometry/alignment checks).",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"from_x":      {Type: "number"},
						"from_y":      {Type: "number"},
						"to_x":        {Type: "number"},
						"to_y":        {Type: "number"},
						"color":       {Type: "string"},
						"coord_space": {Type: "string", Enum: []string{"image", "device", "percent", "fraction"}},
					},
					Required: []string{"from_x", "from_y", "to_x", "to_y"},
				},
			},
			"show_touches": {
				Type:        "boolean",
				Description: "Draw crosshair indicators (T0/T1) for any currently held touch_down pointers (default true).",
			},
			"find_colors": {
				Type:        "array",
				Description: "Optional pure-Go color-region queries to locate connected color blobs (badges, indicators, sliders, icons, canvas objects) and return exact device & image centroids without external CV dependencies.",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"name":        {Type: "string"},
						"hex":         {Type: "string", Description: "Target RGB hex color (e.g. '#FF3B30')."},
						"tolerance":   {Type: "integer", Description: "Euclidean RGB tolerance (default 28, range 1-200)."},
						"min_area":    {Type: "integer", Description: "Minimum connected device-pixel area (default 12)."},
						"max_results": {Type: "integer", Description: "Maximum matching regions to return (default 5, max 20)."},
						"coord_space": {Type: "string", Description: "Default coord_space for this query's region ('device', 'percent', or 'fraction').", Enum: []string{"device", "percent", "fraction"}},
						"region": {
							Type: "object",
							Properties: map[string]JSONSchema{
								"x":           {Type: "number"},
								"y":           {Type: "number"},
								"width":       {Type: "number"},
								"height":      {Type: "number"},
								"coord_space": {Type: "string", Enum: []string{"device", "percent", "fraction"}},
							},
						},
					},
					Required: []string{"hex"},
				},
			},
			"coord_space": {
				Type:        "string",
				Description: "Default coordinate system ('device', 'percent', or 'fraction') applied to region, find_colors[].region, and sample_points when their own coord_space is omitted.",
				Enum:        []string{"device", "percent", "fraction"},
			},
			"sample_points": {
				Type:        "array",
				Description: "Optional fast pixel RGB probes on the clean full-resolution frame (ideal with include_image=false to avoid base64 image transfer when checking tabs/states).",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"name":        {Type: "string"},
						"x":           {Type: "number"},
						"y":           {Type: "number"},
						"coord_space": {Type: "string", Enum: []string{"device", "percent", "fraction", "image"}},
					},
					Required: []string{"x", "y"},
				},
			},
			"include_image": {
				Type:        "boolean",
				Description: "Return the encoded screenshot image block in the MCP response (default true). Set false to skip image encoding/transfer when only sample_points, find_colors, ocr, or save_temp/output_path metadata is needed.",
			},
			"save_temp": {
				Type:        "boolean",
				Description: "Atomically save the clean, unannotated full-resolution frame under GBX's cache directory (~/.gbx/cache/mobile-frames/<device>-latest.<ext>) and return saved_path, saved_mime_type, saved_width, and saved_height.",
			},
			"output_path": {
				Type:        "string",
				Description: "Optional absolute local file path to atomically save the clean, unannotated full-resolution frame (avoids overwriting the shared -latest cache file).",
			},
			"save_format": {
				Type:        "string",
				Description: "File encoding format for save_temp / output_path: 'png' (default, lossless) or 'jpeg'. Reported in saved_mime_type independently of the inline response 'format'.",
				Enum:        []string{"png", "jpeg"},
			},
			"ocr": {
				Type:        "boolean",
				Description: "Run host-native OCR (Apple Vision via the GBX macOS desktop helper) on the clean frame (or region) and return ocr_elements with exact device/image boxes, text, confidence, and refs t1, t2... usable in mobile_act(ref='t1'). Combine with annotate=true to draw T1..TN boxes. Failures are reported in ocr_error without failing the screenshot.",
			},
			"ocr_languages": {
				Type:        "array",
				Description: "OCR recognition languages (default ['zh-Hans', 'en-US']).",
				Items:       &JSONSchema{Type: "string"},
			},
			"max_dim": {
				Type:        "integer",
				Description: "Maximum pixel width or height after downscaling (default 1280, range 320-2048).",
			},
			"format": {
				Type:        "string",
				Description: "Image encoding format: 'png' (default) or 'jpeg' (faster/smaller for iterative visual loops).",
				Enum:        []string{"png", "jpeg"},
			},
			"region": {
				Type:        "object",
				Description: "Optional crop rectangle (device pixels by default, or coord_space='percent'|'fraction') for zoomed inspection.",
				Properties: map[string]JSONSchema{
					"x":           {Type: "number"},
					"y":           {Type: "number"},
					"width":       {Type: "number"},
					"height":      {Type: "number"},
					"coord_space": {Type: "string", Enum: []string{"device", "percent", "fraction"}},
				},
			},
			"wda_url": {
				Type:        "string",
				Description: "Optional WebDriverAgent URL for physical iOS / Simulator.",
			},
		}),
		Annotations: readOnlyAnnotations("Capture Mobile Screenshot"),
	}, s.toolMobileScreenshot)

	s.addRichTool(ToolDef{
		Name:        "mobile_act",
		Description: "Perform a mobile UI action on Android or iOS. On Android, integrates Google's official Android CLI (semantic selector tap/type/swipe and scroll --until when installed) with GBX's zero-install persistent on-device touch daemon (<5ms stateful touch_down -> touch_move(dx/dy) -> screenshot_after -> touch_up/touch_cancel, 100Hz smooth touch_path with hold_start_ms/hold_end_ms, two-finger pinch, and Android 7-16 CJK/Emoji text via ADBKeyboard IME or sensitive-flagged clipboard paste). Supports Accessibility refs (e1..), visual refs (v1..) from detect_visual=true, and OCR refs (t1..) from ocr=true / ocr_fallback=true, or ocr_text='...' to tap recognized text directly. swipe accepts from_x/from_y/to_x/to_y, x/y + dx/dy, or direction with optional x/y start and distance. type supports x/y focus tap and method='auto'|'paste'|'keystrokes'|'ime'. action='wait' supports fixed sleep, UI query polling (wait_for_query), OCR text polling (wait_for_ocr), or visual frame-diff waiting (wait_for='stable'|'change'|'settle'). action='status' provides fast device state/orientation telemetry; action='keep_awake' toggles Android Stay Awake; key='wakeup' wakes Android screens. Unknown argument names are rejected.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"action": {
				Type:        "string",
				Description: "Action to perform. Platform support: tap/double_tap/long_press/swipe/type/key/launch_app/terminate_app/open_url/wait/status work on Android and iOS; touch_down/touch_move/touch_up/touch_cancel/touch_path are Android (GbxTouchAgent, adb motionevent fallback) and iOS host-window/WDA where supported; pinch needs the Android GbxTouchAgent or iOS WDA; keep_awake and key='wakeup' are Android-only. Use 'status' for a fast screen_on/keyguard_locked/current_app/orientation/width/height probe without a full Accessibility dump (iOS reports online + geometry only), and 'keep_awake' (enable=true|false) to toggle Android Stay Awake (svc power stayon).",
				Enum:        []string{"tap", "double_tap", "long_press", "swipe", "touch_down", "touch_move", "touch_up", "touch_cancel", "touch_path", "pinch", "type", "key", "launch_app", "terminate_app", "open_url", "wait", "status", "keep_awake"},
			},
			"device_id": {
				Type:        "string",
				Description: "Target device_id or name from mobile_list_devices (optional when only one active device exists).",
			},
			"platform": {
				Type:        "string",
				Description: "Optional platform disambiguator: 'android' or 'ios'.",
				Enum:        []string{"android", "ios"},
			},
			"ref": {
				Type:        "string",
				Description: "Element handle from mobile_inspect (e.g. 'e3'), mobile_screenshot(detect_visual=true) (e.g. 'v2'), or OCR (e.g. 't1' from mobile_screenshot(ocr=true) / mobile_inspect(ocr_fallback=true)) for tap, double_tap, long_press, touch_down, or type.",
			},
			"ocr_text": {
				Type:        "string",
				Description: "Locate the target by host-native OCR text (case- and whitespace-insensitive; exact > prefix > substring match) and act on its center. Supported for tap, double_tap, long_press, touch_down, and type (taps the text then types). Optional region restricts OCR. Requires the GBX macOS desktop helper.",
			},
			"wait_for_ocr": {
				Type:        "string",
				Description: "For action='wait', poll capture + host OCR until this text is present (or gone with wait_until='gone'); registers t1..tN refs from the final frame. Honors timeout_ms (default 8000), poll_ms (default 300), and region.",
			},
			"ocr_languages": {
				Type:        "array",
				Description: "OCR recognition languages for ocr_text / wait_for_ocr (default ['zh-Hans', 'en-US']).",
				Items:       &JSONSchema{Type: "string"},
			},
			"selector": {
				Type:        "string",
				Description: "Android CLI semantic UI selector for tap, type, or swipe (e.g. 'text=Submit', 'id=email_input,clickable=true', 'text=/^Save$/i'). Requires Google Android CLI.",
			},
			"until_selector": {
				Type:        "string",
				Description: "Android CLI target selector for action='swipe': scrolls the container (selector or first scrollable=true) until a matching element appears (e.g. 'text=Settings').",
			},
			"match": {
				Type:        "string",
				Description: "Match policy for Android CLI selector: 'single' (default, fails if ambiguous) or 'first'.",
				Enum:        []string{"single", "first"},
			},
			"coord_space": {
				Type:        "string",
				Description: "Coordinate system for x/y, dx/dy, swipe, and touch_path points: 'device' (default, device pixels), 'image' (pixels on last mobile_screenshot), 'percent' (scale chosen once per call: if any value exceeds 1 all values are 0..100, otherwise 0..1), or 'fraction' (always 0..1).",
				Enum:        []string{"device", "image", "percent", "fraction"},
			},
			"x":            {Type: "number", Description: "X coordinate in coord_space (tap target, swipe start, or type focus point)."},
			"y":            {Type: "number", Description: "Y coordinate in coord_space (tap target, swipe start, or type focus point)."},
			"dx":           {Type: "number", Description: "Relative X offset in coord_space for touch_move fine-tuning, or swipe travel from x/y."},
			"dy":           {Type: "number", Description: "Relative Y offset in coord_space for touch_move fine-tuning, or swipe travel from x/y."},
			"pointer_id":   {Type: "integer", Description: "Touch pointer ID (0..9, default 0) for stateful touch_down / touch_move / touch_up."},
			"all_pointers": {Type: "boolean", Description: "For touch_up, lift all currently held pointers at once."},
			"from_x":       {Type: "number", Description: "Swipe start X in coord_space."},
			"from_y":       {Type: "number", Description: "Swipe start Y in coord_space."},
			"to_x":         {Type: "number", Description: "Swipe end X in coord_space."},
			"to_y":         {Type: "number", Description: "Swipe end Y in coord_space."},
			"points": {
				Type:        "array",
				Description: "Ordered waypoints for action='touch_path' (2..64 points; interpolated smoothly at ~100Hz without lifting).",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"x":           {Type: "number"},
						"y":           {Type: "number"},
						"duration_ms": {Type: "integer", Description: "Segment travel duration in ms from previous point."},
						"hold_ms":     {Type: "integer", Description: "Optional pause in ms at this waypoint while keeping finger down."},
					},
					Required: []string{"x", "y"},
				},
			},
			"direction":     {Type: "string", Description: "Directional swipe: 'up', 'down', 'left', or 'right' (from screen center, or from x/y when provided).", Enum: []string{"up", "down", "left", "right"}},
			"distance":      {Type: "number", Description: "Swipe travel ratio of screen dimension (0.1..0.9, default 0.55)."},
			"scale":         {Type: "number", Description: "Zoom scale for action='pinch' (>1 zooms in / spreads fingers, <1 zooms out / pinches inward; default 1.6)."},
			"duration_ms":   {Type: "integer", Description: "Duration in ms for long_press (default 800), swipe (default 300), touch_move glide, touch_path total, or pinch (default 350)."},
			"hold_start_ms": {Type: "integer", Description: "Optional hold pause in ms after initial touch-down before moving (for swipe / touch_path)."},
			"hold_end_ms":   {Type: "integer", Description: "Optional hold pause in ms at the final point before releasing so zero fling velocity is emitted (ideal for sliders / drag-and-drop)."},
			"text":          {Type: "string", Description: "UTF-8/CJK text for action='type'."},
			"method": {
				Type:        "string",
				Description: "Text entry strategy for action='type' on Android: 'auto' (default: keystrokes for short ASCII, sensitive-flagged clipboard paste otherwise), 'paste' (clipboard + KEYCODE_PASTE), 'keystrokes' (virtual keyboard / adb input text, zero clipboard Toast), or 'ime' (ADBKeyboard ADB_INPUT_B64 / ADB_INPUT_TEXT broadcast, zero clipboard Toast).",
				Enum:        []string{"auto", "paste", "keystrokes", "ime"},
			},
			"clear":       {Type: "boolean", Description: "Clear existing field text before typing."},
			"press_enter": {Type: "boolean", Description: "Press Enter/Return after typing."},
			"key": {
				Type:        "string",
				Description: "Hardware/navigation key for action='key' (wakeup = KEYCODE_WAKEUP 224, Android-only; menu Android-only).",
				Enum:        []string{"home", "back", "enter", "delete", "escape", "tab", "recents", "volume_up", "volume_down", "power", "lock", "wakeup", "menu"},
			},
			"keep_awake": {Type: "boolean", Description: "Legacy: for action='status' on Android, also enable (true) or disable (false) Stay Awake. Prefer action='keep_awake' with enable."},
			"enable":     {Type: "boolean", Description: "For action='keep_awake' (Android only): true (default) keeps the screen on while powered (svc power stayon usb on USB serials, true on network adb), false restores normal sleep (svc power stayon false)."},
			"app":        {Type: "string", Description: "Android package (or package/activity) or iOS bundle ID for launch_app / terminate_app."},
			"url":        {Type: "string", Description: "URL or deep link for open_url."},
			"wait_ms":    {Type: "integer", Description: "Wait duration in ms (max 10000): sleep duration for action='wait', or unconditional post-action wait after any other action completes (reported as waited_ms and detail.waited_ms; runs before inspect_after/screenshot_after)."},
			"wait_for": {
				Type:        "string",
				Description: "For action='wait', visual frame-diff wait mode: 'stable' (wait until screen/region stops animating for stable_ms), 'change' (wait until visual change exceeds threshold), or 'settle' (wait for visual change first, then continuous stability for stable_ms). Works across all apps, WebViews, and games.",
				Enum:        []string{"stable", "change", "settle"},
			},
			"wait_for_query": {Type: "string", Description: "For action='wait', poll mobile_inspect until a node matching this substring appears (or disappears)."},
			"wait_until":     {Type: "string", Description: "Condition for wait_for_query / wait_for_ocr: 'present' (default) or 'gone'.", Enum: []string{"present", "gone"}},
			"region": {
				Type:        "object",
				Description: "Optional crop rectangle (device pixels by default, or coord_space='percent'|'fraction') to monitor for wait_for='stable'|'change'|'settle', or to restrict OCR for ocr_text / wait_for_ocr.",
				Properties: map[string]JSONSchema{
					"x":           {Type: "number"},
					"y":           {Type: "number"},
					"width":       {Type: "number"},
					"height":      {Type: "number"},
					"coord_space": {Type: "string", Enum: []string{"device", "percent", "fraction"}},
				},
			},
			"threshold":          {Type: "number", Description: "Normalized RGB frame-diff threshold (0.0005..0.5, default 0.008) for wait_for='stable'|'change'."},
			"stable_ms":          {Type: "integer", Description: "Continuous quiet window in ms required for wait_for='stable' (default 600, range 100-5000)."},
			"poll_ms":            {Type: "integer", Description: "Frame polling interval in ms for visual wait (default 200, range 50-1000) or wait_for_ocr (default 300, range 50-2000)."},
			"timeout_ms":         {Type: "integer", Description: "Timeout in ms for wait_for / wait_for_query / wait_for_ocr (default 5000-8000, max 30000)."},
			"inspect_after":      {Type: "boolean", Description: "Return updated mobile_inspect nodes after the action."},
			"screenshot_after":   {Type: "boolean", Description: "Capture and return updated mobile screenshot after the action (keeps held pointers down for touch_down/touch_move; reuses final frame after wait_for='stable'|'change')."},
			"screenshot_grid":    {Type: "boolean", Description: "When screenshot_after=true, overlay the coordinate grid onto the returned screenshot."},
			"screenshot_format":  {Type: "string", Description: "When screenshot_after=true, image format: 'png' or 'jpeg'.", Enum: []string{"png", "jpeg"}},
			"screenshot_max_dim": {Type: "integer", Description: "When screenshot_after=true, max image dimension (320..2048)."},
			"wda_url":            {Type: "string", Description: "Optional WebDriverAgent URL for physical iOS / Simulator."},
		}, "action"),
		Annotations: mutatingAnnotations("Perform Mobile UI Action", true, false),
	}, s.toolMobileAct)
}

func (s *Server) toolMobileListDevices(ctx context.Context, raw json.RawMessage) (string, error) {
	if s.mobile == nil {
		return "", errors.New("mobile computer-use backend is not enabled")
	}
	var req MobileListRequest
	if err := decodeStrictMobileArgs(raw, &req, mobileCommonFieldHints); err != nil {
		return "", err
	}
	res, err := s.mobile.ListDevices(ctx, req)
	if err != nil {
		return "", err
	}
	return marshalToolJSON(res)
}

func (s *Server) toolMobileInspect(ctx context.Context, raw json.RawMessage) (string, error) {
	if s.mobile == nil {
		return "", errors.New("mobile computer-use backend is not enabled")
	}
	var req MobileInspectRequest
	if err := decodeStrictMobileArgs(raw, &req, mobileInspectFieldHints); err != nil {
		return "", err
	}
	res, err := s.mobile.Inspect(ctx, req)
	if err != nil {
		return "", err
	}
	return marshalToolJSON(res)
}

func (s *Server) toolMobileScreenshot(ctx context.Context, raw json.RawMessage) (toolOutput, error) {
	if s.mobile == nil {
		return toolOutput{}, errors.New("mobile computer-use backend is not enabled")
	}
	var req MobileScreenshotRequest
	if err := decodeStrictMobileArgs(raw, &req, mobileScreenshotFieldHints); err != nil {
		return toolOutput{}, err
	}
	res, err := s.mobile.Screenshot(ctx, req)
	if err != nil {
		return toolOutput{}, err
	}
	var imgs []imageContent
	if res.ImageBase64 != "" {
		mime := res.MimeType
		if mime == "" {
			mime = "image/png"
		}
		imgs = append(imgs, imageContent{Data: res.ImageBase64, MimeType: mime})
		res.ImageBase64 = ""
	}
	txt, err := marshalToolJSON(res)
	if err != nil {
		return toolOutput{}, err
	}
	return toolOutput{Text: txt, Images: imgs}, nil
}

func (s *Server) toolMobileAct(ctx context.Context, raw json.RawMessage) (toolOutput, error) {
	if s.mobile == nil {
		return toolOutput{}, errors.New("mobile computer-use backend is not enabled")
	}
	var req MobileActRequest
	if err := decodeStrictMobileArgs(raw, &req, mobileActFieldHints); err != nil {
		return toolOutput{}, err
	}
	if err := validateMobileActAction(req.Action); err != nil {
		return toolOutput{}, err
	}
	res, err := s.mobile.Act(ctx, req)
	if err != nil {
		return toolOutput{}, err
	}
	var imgs []imageContent
	if res.Screenshot != nil && res.Screenshot.ImageBase64 != "" {
		mime := res.Screenshot.MimeType
		if mime == "" {
			mime = "image/png"
		}
		imgs = append(imgs, imageContent{Data: res.Screenshot.ImageBase64, MimeType: mime})
		res.Screenshot.ImageBase64 = ""
	}
	txt, err := marshalToolJSON(res)
	if err != nil {
		return toolOutput{}, err
	}
	return toolOutput{Text: txt, Images: imgs}, nil
}
