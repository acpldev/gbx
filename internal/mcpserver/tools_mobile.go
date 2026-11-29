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
		Description: "Silently capture a background screenshot from an Android (adb screencap) or iOS (simctl / devicectl / WDA / iPhone Mirroring) device without stealing macOS focus. Returns an image content block plus exact device_width/device_height and scale_x/scale_y for zero-drift coord_space='image' actions in mobile_act. Set annotate=true to overlay Set-of-Marks numbered bounding boxes (e1, e2, ...) with live tappable handles directly onto the screenshot.",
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
				Description: "Overlay color-coded Set-of-Marks bounding boxes and ref badges (e1, e2, ...) onto the mobile screenshot and return a compact element legend.",
			},
			"interactive_only": {
				Type:        "boolean",
				Description: "When annotate=true, annotate only interactive controls (default true).",
			},
			"query": {
				Type:        "string",
				Description: "When annotate=true, optionally filter overlaid elements by substring.",
			},
			"max_dim": {
				Type:        "integer",
				Description: "Maximum pixel width or height after downscaling (default 1280, range 320-2048).",
			},
			"format": {
				Type:        "string",
				Description: "Image encoding format: 'png' (default) or 'jpeg'.",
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
		Description: "Perform a mobile UI action on Android or iOS: tap, double_tap, long_press, swipe (direction='up' swipes finger upward to scroll down, or explicit from_x/from_y/to_x/to_y), type (UTF-8/CJK supported via simctl pbcopy on iOS Simulator and clipboard/ADBKeyboard on Android), key (home/back/enter/delete/recents/lock), launch_app, terminate_app, open_url, or wait (time or wait_for_query). Prefer ref handles from mobile_inspect; supports inspect_after and screenshot_after to verify in one call.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"action": {
				Type:        "string",
				Description: "Action to perform.",
				Enum:        []string{"tap", "double_tap", "long_press", "swipe", "type", "key", "launch_app", "terminate_app", "open_url", "wait"},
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
				Description: "Element handle from mobile_inspect (e.g. 'e3') for tap, double_tap, long_press, or type.",
			},
			"coord_space": {
				Type:        "string",
				Description: "Coordinate system for x/y and swipe points: 'device' (default, device pixels), 'image' (pixels on last mobile_screenshot), or 'percent' (0..1 or 0..100).",
				Enum:        []string{"device", "image", "percent"},
			},
			"x":           {Type: "number", Description: "X coordinate in coord_space."},
			"y":           {Type: "number", Description: "Y coordinate in coord_space."},
			"from_x":      {Type: "number", Description: "Swipe start X in coord_space."},
			"from_y":      {Type: "number", Description: "Swipe start Y in coord_space."},
			"to_x":        {Type: "number", Description: "Swipe end X in coord_space."},
			"to_y":        {Type: "number", Description: "Swipe end Y in coord_space."},
			"direction":   {Type: "string", Description: "Directional swipe: 'up', 'down', 'left', or 'right'.", Enum: []string{"up", "down", "left", "right"}},
			"distance":    {Type: "number", Description: "Swipe travel ratio of screen dimension (0.1..0.9, default 0.55)."},
			"duration_ms": {Type: "integer", Description: "Duration in ms for long_press (default 800) or swipe (default 300)."},
			"text":        {Type: "string", Description: "UTF-8/CJK text for action='type'."},
			"clear":       {Type: "boolean", Description: "Clear existing field text before typing."},
			"press_enter": {Type: "boolean", Description: "Press Enter/Return after typing."},
			"key": {
				Type:        "string",
				Description: "Hardware/navigation key for action='key'.",
				Enum:        []string{"home", "back", "enter", "delete", "escape", "tab", "recents", "volume_up", "volume_down", "power", "lock"},
			},
			"app":              {Type: "string", Description: "Android package (or package/activity) or iOS bundle ID for launch_app / terminate_app."},
			"url":              {Type: "string", Description: "URL or deep link for open_url."},
			"wait_ms":          {Type: "integer", Description: "Wait duration in ms (action='wait', max 10000; or post-action settle delay)."},
			"wait_for_query":   {Type: "string", Description: "For action='wait', poll mobile_inspect until a node matching this substring appears (or disappears)."},
			"wait_until":       {Type: "string", Description: "Condition for wait_for_query: 'present' (default) or 'gone'.", Enum: []string{"present", "gone"}},
			"timeout_ms":       {Type: "integer", Description: "Timeout in ms for wait_for_query (default 5000, max 20000)."},
			"inspect_after":    {Type: "boolean", Description: "Return updated mobile_inspect nodes after the action."},
			"screenshot_after": {Type: "boolean", Description: "Capture and return updated mobile screenshot after the action."},
			"wda_url":          {Type: "string", Description: "Optional WebDriverAgent URL for physical iOS / Simulator."},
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
