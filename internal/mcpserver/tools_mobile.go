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
		Description: "List connected Android (adb) and iOS (simctl/devicectl/WDA/Simulator) devices.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"platform":        {Type: "string", Enum: []string{"all", "android", "ios"}},
			"include_offline": {Type: "boolean", Description: "Include offline/shutdown devices."},
			"wda_url":         {Type: "string", Description: "WebDriverAgent URL."},
		}),
		Annotations: readOnlyAnnotations("List Mobile Devices"),
	}, s.toolMobileListDevices)

	s.addTool(ToolDef{
		Name:        "mobile_inspect",
		Description: "Inspect Android/iOS AX tree and issue refs (e1, e2...) for mobile_act. Redacts passwords.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"device_id":        {Type: "string", Description: "Device ID/name."},
			"platform":         {Type: "string", Enum: []string{"android", "ios"}},
			"query":            {Type: "string", Description: "Text/role/id filter."},
			"interactive_only": {Type: "boolean"},
			"max_nodes":        {Type: "integer", Description: "Default 150, max 400."},
			"ocr_fallback":     {Type: "boolean", Description: "Host OCR fallback (t1..tN)."},
			"ocr_languages":    {Type: "array", Description: "Default ['zh-Hans','en-US'].", Items: &JSONSchema{Type: "string"}},
			"wda_url":          {Type: "string", Description: "iOS WDA URL."},
		}),
		Annotations: readOnlyAnnotations("Inspect Mobile UI Tree"),
	}, s.toolMobileInspect)

	s.addRichTool(ToolDef{
		Name:        "mobile_screenshot",
		Description: "Capture background Android/iOS screenshot with device size & scale_x/scale_y. Supports annotate (e1..), detect_visual (v1..), ocr (t1..), grid, find_colors, sample_points, and full-res save.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"device_id":        {Type: "string", Description: "Device ID/name."},
			"platform":         {Type: "string", Enum: []string{"android", "ios"}},
			"annotate":         {Type: "boolean", Description: "Overlay AX refs (e1..)."},
			"detect_visual":    {Type: "boolean", Description: "Detect visual boxes (v1..)."},
			"min_round":        {Type: "number", Description: "Circularity 0-1."},
			"interactive_only": {Type: "boolean", Description: "annotate: default true."},
			"query":            {Type: "string", Description: "annotate: filter."},
			"grid":             {Type: "boolean", Description: "Overlay pixel grid."},
			"grid_step":        {Type: "integer", Description: "Grid px (20-500)."},
			"markers": {
				Type:        "array",
				Description: "Crosshair markers.",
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
				Description: "Guide lines.",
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
			"show_touches": {Type: "boolean", Description: "Mark held touches (default true)."},
			"find_colors": {
				Type:        "array",
				Description: "Color-blob centroid queries.",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"name":        {Type: "string"},
						"hex":         {Type: "string", Description: "RGB hex (e.g. '#FF3B30')."},
						"tolerance":   {Type: "integer", Description: "1-200 (default 28)."},
						"min_area":    {Type: "integer", Description: "Default 12."},
						"max_results": {Type: "integer", Description: "Default 5, max 20."},
						"coord_space": {Type: "string", Enum: []string{"device", "percent", "fraction"}},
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
			"coord_space": {Type: "string", Enum: []string{"device", "percent", "fraction"}},
			"sample_points": {
				Type:        "array",
				Description: "Full-res RGB probes.",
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
			"include_image": {Type: "boolean", Description: "Default true."},
			"save_temp":     {Type: "boolean", Description: "Save full-res to cache."},
			"output_path":   {Type: "string", Description: "Save full-res absolute path."},
			"save_format":   {Type: "string", Enum: []string{"png", "jpeg"}},
			"ocr":           {Type: "boolean", Description: "Host OCR (t1..tN)."},
			"ocr_languages": {Type: "array", Description: "Default ['zh-Hans','en-US'].", Items: &JSONSchema{Type: "string"}},
			"max_dim":       {Type: "integer", Description: "320-2048 (default 1280)."},
			"format":        {Type: "string", Enum: []string{"png", "jpeg"}},
			"region": {
				Type:        "object",
				Description: "Crop rect.",
				Properties: map[string]JSONSchema{
					"x":           {Type: "number"},
					"y":           {Type: "number"},
					"width":       {Type: "number"},
					"height":      {Type: "number"},
					"coord_space": {Type: "string", Enum: []string{"device", "percent", "fraction"}},
				},
			},
			"wda_url": {Type: "string", Description: "iOS WDA URL."},
		}),
		Annotations: readOnlyAnnotations("Capture Mobile Screenshot"),
	}, s.toolMobileScreenshot)

	s.addRichTool(ToolDef{
		Name:        "mobile_act",
		Description: "Perform Android/iOS UI action. Supports AX/visual/OCR refs (e1/v1/t1), ocr_text, Android CLI selectors, touch_down/move/up/cancel/path, pinch, CJK type, wait (sleep/query/ocr/frame-diff), status, keep_awake. Rejects unknown args.",
		InputSchema: objectSchema(map[string]JSONSchema{
			"action": {
				Type:        "string",
				Description: "keep_awake & key='wakeup' Android-only; touch_*/pinch need GbxTouchAgent or WDA.",
				Enum:        []string{"tap", "double_tap", "long_press", "swipe", "touch_down", "touch_move", "touch_up", "touch_cancel", "touch_path", "pinch", "type", "key", "launch_app", "terminate_app", "open_url", "wait", "status", "keep_awake"},
			},
			"device_id":      {Type: "string", Description: "Device ID/name."},
			"platform":       {Type: "string", Enum: []string{"android", "ios"}},
			"ref":            {Type: "string", Description: "Ref (e3/v2/t1)."},
			"ocr_text":       {Type: "string", Description: "Tap/type by host OCR text."},
			"wait_for_ocr":   {Type: "string", Description: "wait: poll OCR text."},
			"ocr_languages":  {Type: "array", Description: "Default ['zh-Hans','en-US'].", Items: &JSONSchema{Type: "string"}},
			"selector":       {Type: "string", Description: "Android CLI selector (e.g. 'text=Submit')."},
			"until_selector": {Type: "string", Description: "swipe: scroll until selector."},
			"match":          {Type: "string", Enum: []string{"single", "first"}},
			"coord_space":    {Type: "string", Enum: []string{"device", "image", "percent", "fraction"}},
			"x":              {Type: "number"},
			"y":              {Type: "number"},
			"dx":             {Type: "number", Description: "Relative X delta."},
			"dy":             {Type: "number", Description: "Relative Y delta."},
			"pointer_id":     {Type: "integer", Description: "0-9 (default 0)."},
			"all_pointers":   {Type: "boolean", Description: "touch_up: lift all."},
			"from_x":         {Type: "number"},
			"from_y":         {Type: "number"},
			"to_x":           {Type: "number"},
			"to_y":           {Type: "number"},
			"points": {
				Type:        "array",
				Description: "touch_path waypoints (2-64).",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"x":           {Type: "number"},
						"y":           {Type: "number"},
						"duration_ms": {Type: "integer"},
						"hold_ms":     {Type: "integer"},
					},
					Required: []string{"x", "y"},
				},
			},
			"direction":      {Type: "string", Enum: []string{"up", "down", "left", "right"}},
			"distance":       {Type: "number", Description: "Swipe ratio (0.1-0.9, default 0.55)."},
			"scale":          {Type: "number", Description: "pinch scale (default 1.6)."},
			"duration_ms":    {Type: "integer", Description: "Gesture ms."},
			"hold_start_ms":  {Type: "integer", Description: "Pause ms after touch-down."},
			"hold_end_ms":    {Type: "integer", Description: "Pause ms before release."},
			"text":           {Type: "string", Description: "UTF-8/CJK text."},
			"method":         {Type: "string", Description: "Android type method.", Enum: []string{"auto", "paste", "keystrokes", "ime"}},
			"clear":          {Type: "boolean"},
			"press_enter":    {Type: "boolean"},
			"key":            {Type: "string", Enum: []string{"home", "back", "enter", "delete", "escape", "tab", "recents", "volume_up", "volume_down", "power", "lock", "wakeup", "menu"}},
			"keep_awake":     {Type: "boolean", Description: "Legacy status flag."},
			"enable":         {Type: "boolean", Description: "keep_awake: true=stay on, false=sleep."},
			"app":            {Type: "string", Description: "Package or bundle ID."},
			"url":            {Type: "string", Description: "URL/deep link."},
			"wait_ms":        {Type: "integer", Description: "Wait/post-action delay ms (max 10000)."},
			"wait_for":       {Type: "string", Description: "Frame-diff wait.", Enum: []string{"stable", "change", "settle"}},
			"wait_for_query": {Type: "string", Description: "Poll AX substring."},
			"wait_until":     {Type: "string", Enum: []string{"present", "gone"}},
			"region": {
				Type:        "object",
				Description: "Crop rect for wait_for/OCR.",
				Properties: map[string]JSONSchema{
					"x":           {Type: "number"},
					"y":           {Type: "number"},
					"width":       {Type: "number"},
					"height":      {Type: "number"},
					"coord_space": {Type: "string", Enum: []string{"device", "percent", "fraction"}},
				},
			},
			"threshold":          {Type: "number", Description: "wait_for diff (0.0005-0.5)."},
			"stable_ms":          {Type: "integer", Description: "wait_for quiet ms (100-5000)."},
			"poll_ms":            {Type: "integer", Description: "Poll ms (200/300)."},
			"timeout_ms":         {Type: "integer", Description: "Timeout ms (max 30000)."},
			"inspect_after":      {Type: "boolean"},
			"screenshot_after":   {Type: "boolean"},
			"screenshot_grid":    {Type: "boolean"},
			"screenshot_format":  {Type: "string", Enum: []string{"png", "jpeg"}},
			"screenshot_max_dim": {Type: "integer", Description: "320-2048."},
			"wda_url":            {Type: "string", Description: "iOS WDA URL."},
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
