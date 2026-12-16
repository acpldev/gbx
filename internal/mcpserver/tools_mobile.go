package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
)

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
						"coord_space": {Type: "string", Enum: []string{"image", "device", "percent"}},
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
						"coord_space": {Type: "string", Enum: []string{"image", "device", "percent"}},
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
						"region": {
							Type: "object",
							Properties: map[string]JSONSchema{
								"x":      {Type: "number"},
								"y":      {Type: "number"},
								"width":  {Type: "number"},
								"height": {Type: "number"},
							},
						},
					},
					Required: []string{"hex"},
				},
			},
			"save_temp": {
				Type:        "boolean",
				Description: "Atomically save the clean, unannotated full-resolution lossless PNG frame under GBX's cache directory (~/.gbx/cache/mobile-frames/<device>-latest.png) and return saved_path for local scripts or vision tools.",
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
				Description: "Optional crop rectangle in device pixels for zoomed inspection.",
				Properties: map[string]JSONSchema{
					"x":      {Type: "number"},
					"y":      {Type: "number"},
					"width":  {Type: "number"},
					"height": {Type: "number"},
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
		Description: "Perform a mobile UI action on Android or iOS. On Android, integrates Google's official Android CLI (semantic selector tap/type/swipe and scroll --until when installed) with GBX's zero-install persistent on-device touch daemon (<5ms stateful touch_down -> touch_move(dx/dy) -> screenshot_after -> touch_up/touch_cancel, 100Hz smooth touch_path with hold_start_ms/hold_end_ms, two-finger pinch, and universal Android 7-16 CJK/Emoji text paste without ADBKeyboard). Supports both Accessibility refs (e1..) and visual refs (v1..) from detect_visual=true. action='wait' supports fixed sleep, UI query polling (wait_for_query), or visual frame-diff waiting (wait_for='stable'|'change').",
		InputSchema: objectSchema(map[string]JSONSchema{
			"action": {
				Type:        "string",
				Description: "Action to perform.",
				Enum:        []string{"tap", "double_tap", "long_press", "swipe", "touch_down", "touch_move", "touch_up", "touch_cancel", "touch_path", "pinch", "type", "key", "launch_app", "terminate_app", "open_url", "wait"},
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
				Description: "Element handle from mobile_inspect (e.g. 'e3') or mobile_screenshot(detect_visual=true) (e.g. 'v2') for tap, double_tap, long_press, touch_down, or type.",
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
				Description: "Coordinate system for x/y, dx/dy, swipe, and touch_path points: 'device' (default, device pixels), 'image' (pixels on last mobile_screenshot), or 'percent' (0..1 or 0..100).",
				Enum:        []string{"device", "image", "percent"},
			},
			"x":            {Type: "number", Description: "X coordinate in coord_space."},
			"y":            {Type: "number", Description: "Y coordinate in coord_space."},
			"dx":           {Type: "number", Description: "Relative X offset in coord_space for touch_move fine-tuning without lifting the finger."},
			"dy":           {Type: "number", Description: "Relative Y offset in coord_space for touch_move fine-tuning without lifting the finger."},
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
			"direction":     {Type: "string", Description: "Directional swipe: 'up', 'down', 'left', or 'right'.", Enum: []string{"up", "down", "left", "right"}},
			"distance":      {Type: "number", Description: "Swipe travel ratio of screen dimension (0.1..0.9, default 0.55)."},
			"scale":         {Type: "number", Description: "Zoom scale for action='pinch' (>1 zooms in / spreads fingers, <1 zooms out / pinches inward; default 1.6)."},
			"duration_ms":   {Type: "integer", Description: "Duration in ms for long_press (default 800), swipe (default 300), touch_move glide, touch_path total, or pinch (default 350)."},
			"hold_start_ms": {Type: "integer", Description: "Optional hold pause in ms after initial touch-down before moving (for swipe / touch_path)."},
			"hold_end_ms":   {Type: "integer", Description: "Optional hold pause in ms at the final point before releasing so zero fling velocity is emitted (ideal for sliders / drag-and-drop)."},
			"text":          {Type: "string", Description: "UTF-8/CJK text for action='type'."},
			"clear":         {Type: "boolean", Description: "Clear existing field text before typing."},
			"press_enter":   {Type: "boolean", Description: "Press Enter/Return after typing."},
			"key": {
				Type:        "string",
				Description: "Hardware/navigation key for action='key'.",
				Enum:        []string{"home", "back", "enter", "delete", "escape", "tab", "recents", "volume_up", "volume_down", "power", "lock"},
			},
			"app":     {Type: "string", Description: "Android package (or package/activity) or iOS bundle ID for launch_app / terminate_app."},
			"url":     {Type: "string", Description: "URL or deep link for open_url."},
			"wait_ms": {Type: "integer", Description: "Wait duration in ms (action='wait', max 10000; or post-action settle delay)."},
			"wait_for": {
				Type:        "string",
				Description: "For action='wait', visual frame-diff wait mode: 'stable' (wait until screen/region stops animating for stable_ms) or 'change' (wait until visual change exceeds threshold). Works across all apps, WebViews, and games.",
				Enum:        []string{"stable", "change"},
			},
			"wait_for_query": {Type: "string", Description: "For action='wait', poll mobile_inspect until a node matching this substring appears (or disappears)."},
			"wait_until":     {Type: "string", Description: "Condition for wait_for_query: 'present' (default) or 'gone'.", Enum: []string{"present", "gone"}},
			"region": {
				Type:        "object",
				Description: "Optional crop rectangle in device pixels to monitor for wait_for='stable'|'change'.",
				Properties: map[string]JSONSchema{
					"x":      {Type: "number"},
					"y":      {Type: "number"},
					"width":  {Type: "number"},
					"height": {Type: "number"},
				},
			},
			"threshold":          {Type: "number", Description: "Normalized RGB frame-diff threshold (0.0005..0.5, default 0.008) for wait_for='stable'|'change'."},
			"stable_ms":          {Type: "integer", Description: "Continuous quiet window in ms required for wait_for='stable' (default 600, range 100-5000)."},
			"poll_ms":            {Type: "integer", Description: "Frame polling interval in ms for visual wait (default 200, range 50-1000)."},
			"timeout_ms":         {Type: "integer", Description: "Timeout in ms for wait_for / wait_for_query (default 5000-8000, max 30000)."},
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
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return "", err
		}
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
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return "", err
		}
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
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return toolOutput{}, err
		}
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
	if err := json.Unmarshal(raw, &req); err != nil {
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
