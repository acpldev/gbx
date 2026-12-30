package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	maxBatchSteps       = 25
	maxBatchStepDelayMs = 5000
)

func (s *Server) registerBatchTool() {
	allowedNames := make([]string, 0, len(s.tools))
	for _, t := range s.tools {
		if t.Name != "run_batch" {
			allowedNames = append(allowedNames, t.Name)
		}
	}

	// Keep the schema compact so LLM constrained decoding compilers (such as
	// Gemini's FunctionDeclaration FSA) compile tools/list instantaneously
	// without combinatorial state explosion.
	var desc string
	if s.cfg.ComputerUseOnly {
		desc = `Execute an ordered pipeline of macOS/Windows desktop and Android/iOS mobile Computer Use steps in ONE call (up to 25 steps), halting automatically on failure unless continue_on_error=true. Pass each step's arguments via an inline "arguments" object (preferred) or "args_json" string, and optionally share common fields via top-level "defaults", sleep between steps with "step_delay_ms" (0-5000), or keep desktop focus across foreground ui_act steps with "hold_focus": true.
Available step tools and their arguments:
• ui_list_windows: {"app":"Safari","include_offscreen":false,"include_floating":false}
• ui_inspect: {"scope":"window|menubar|dock","window_id":123,"title_contains":"Inbox","app":"Safari","query":"Save","roles":["textarea","textfield","button"],"interactive_only":false,"web_only":false,"role_root":"AXWebArea|dialog","root_ref":"s1:e42","max_depth":14,"max_nodes":200,"max_text_length":180}
• ui_screenshot: {"window_id":123,"title_contains":"Inbox","app":"Safari","web_only":false,"engine":"auto|screencapturekit|screencapture","save_temp":false,"output_path":"/tmp/shot.png","annotate":false,"max_dim":1280,"format":"png"}
• ui_act: {"action":"press|set_value|move_window|resize_window|minimize_window|unminimize_window|close_window|open_app|quit_app|click|double_click|right_click|move|drag|scroll|type|hotkey|key|menu|focus|activate|raise|wait","ref":"s1:e1","window_id":123,"title_contains":"Inbox","x":100,"y":200,"dx":0,"dy":-6,"steps":4,"unit":"line|pixel","width":900,"height":700,"coord_space":"window|image|screen|percent|fraction","text":"...","keys":["cmd","l"],"key":"enter|escape|tab|backspace|space|up|down|left|right|home|end|pageup|pagedown","background":true,"activate":false,"on_occluded":"raise|error|warn","restore_focus":true,"wait_ms":500,"wait_for":"stable|change|settle","timeout_ms":5000,"poll_ms":180,"verify_change":false,"fallback_foreground":false,"inspect_after":false,"screenshot_after":false}
• browser_read_page: {"browser":"Google Chrome|Safari|Arc|...","backend":"auto|applescript|cdp","cdp_url":"http://127.0.0.1:9222","target_id":"...","window_id":122408,"browser_window_id":"93001297","window_index":1,"tab_id":"93001301","tab_index":1,"url_contains":"...","title_contains":"...","expected_url_contains":"...","selector":"main","format":"text|markdown|html","max_chars":32000,"offset":0,"include_links":false,"list_tabs":false}
• browser_eval: {"script":"return document.title;","browser":"Google Chrome|Safari|...","backend":"auto|applescript|cdp","cdp_url":"http://127.0.0.1:9222","target_id":"...","window_id":122408,"browser_window_id":"93001297","tab_id":"93001301","url_contains":"...","expected_url_contains":"...","allow_active_tab":false,"max_chars":32000}
• browser_tab: {"action":"open|activate|navigate|reload|back|forward|close","url":"https://...","browser":"Google Chrome|Safari|...","backend":"auto|applescript|cdp","cdp_url":"http://127.0.0.1:9222","target_id":"...","window_id":122408,"browser_window_id":"93001297","tab_id":"93001301","url_contains":"...","expected_url_contains":"...","active":true,"ignore_cache":false,"wait_until":"load|domcontentloaded|none","allow_active_tab":false}
• browser_cdp: {"action":"status|connect|launch|close_browser|targets|attach|console|network|eval|read_page|screenshot|click|fill|type|press_key|wait_for|set_files|emulate|send","cdp_url":"http://127.0.0.1:9222","browser":"chrome|edge|brave|chromium","headless":false,"target_id":"...","url_contains":"...","level":"error","failed_only":false,"request_id":"...","include_body":false,"script":"...","selector":"...","text":"...","key":"Enter","files":["/abs/path"],"width":1280,"height":800,"full_page":false,"cdp_method":"...","cdp_params":{}}
• mobile_list_devices: {"platform":"all|android|ios","include_offline":false}
• mobile_inspect: {"device_id":"...","platform":"android|ios","query":"Settings","interactive_only":false,"ocr_fallback":false}
• mobile_screenshot: {"device_id":"...","platform":"android|ios","include_image":true,"ocr":false,"ocr_languages":["zh-Hans","en-US"],"annotate":false,"detect_visual":false,"min_round":0.7,"grid":false,"grid_step":100,"save_temp":false,"output_path":"/tmp/frame.png","save_format":"png|jpeg","coord_space":"device|percent|fraction","sample_points":[{"name":"tab","x":50,"y":95}],"find_colors":[{"name":"badge","hex":"#FF3B30","region":{"x":0,"y":0,"width":50,"height":20,"coord_space":"percent"}}],"region":{"x":0,"y":0,"width":100,"height":50,"coord_space":"percent"},"max_dim":1280,"format":"png|jpeg"}
• mobile_act: {"action":"tap|double_tap|long_press|swipe|touch_down|touch_move|touch_up|touch_cancel|touch_path|pinch|type|key|launch_app|terminate_app|open_url|wait|status|keep_awake","device_id":"...","ref":"s1:e1|v1|t1","selector":"text=Submit","until_selector":"text=Settings","ocr_text":"Submit","wait_for_ocr":"Done","x":100,"y":200,"from_x":50,"from_y":80,"to_x":50,"to_y":20,"dx":5,"dy":-3,"pointer_id":0,"points":[{"x":100,"y":200,"duration_ms":200}],"hold_end_ms":120,"wait_ms":500,"wait_for":"stable|change|settle","coord_space":"device|image|percent|fraction","direction":"up|down|left|right","text":"...","method":"auto|paste|keystrokes|ime","key":"home|back|enter|wakeup","enable":true,"app":"...","url":"...","inspect_after":false,"screenshot_after":false,"screenshot_grid":false,"screenshot_format":"jpeg"}`
	} else {
		desc = `Execute an ordered pipeline of GBX coding operations in ONE call (up to 25 steps), halting automatically on failure or non-zero command exit unless continue_on_error=true. Pass each step's arguments via an inline "arguments" object (preferred) or "args_json" string, and optionally share common fields via top-level "defaults", sleep between steps with "step_delay_ms" (0-5000), or keep desktop focus across foreground ui_act steps with "hold_focus": true.
Available step tools and their arguments (all coding tools accept optional "workspace" and "worktree"):
• workspace_list: {}
• workspace_add: {"path":"/abs/dir","as_root":true}
• list_dir: {"path":"subdir"}
• search_code: {"query":"text","mode":"content|files","path":"subdir","regex":false,"limit":50}
• read_file: {"path":"file.go","start_line":1,"end_line":200} or {"paths":["a.go","b.go"]}
• edit_file: {"path":"file.go","old_string":"...","new_string":"...","replace_all":false,"expected_hash":"..."}
• write_file: {"path":"file.go","content":"...","overwrite":true,"expected_hash":"..."}
• git_status: {}
• git_diff: {"staged":false,"base":"HEAD","path":"file.go"}
• git_log: {"limit":20,"path":"file.go"}
• git_commit: {"message":"feat: ...","paths":["a.go"]}
• worktree_create / worktree_merge / worktree_remove: {"name":"fix-slug","force":false}
• worktree_list: {}
• run_command: {"command":"go test ./...","cwd":"subdir","timeout_seconds":60}`

		if s.cfg.EnableComputerUse {
			desc += `
• ui_list_windows: {"app":"Safari","include_offscreen":false,"include_floating":false}
• ui_inspect: {"scope":"window|menubar|dock","window_id":123,"title_contains":"Inbox","app":"Safari","query":"Save","roles":["textarea","textfield","button"],"interactive_only":false,"web_only":false,"role_root":"AXWebArea|dialog","root_ref":"s1:e42","max_depth":14,"max_nodes":200,"max_text_length":180}
• ui_screenshot: {"window_id":123,"title_contains":"Inbox","app":"Safari","web_only":false,"engine":"auto|screencapturekit|screencapture","save_temp":false,"output_path":"/tmp/shot.png","annotate":false,"max_dim":1280,"format":"png"}
• ui_act: {"action":"press|set_value|move_window|resize_window|minimize_window|unminimize_window|close_window|open_app|quit_app|click|double_click|right_click|move|drag|scroll|type|hotkey|key|menu|focus|activate|raise|wait","ref":"s1:e1","window_id":123,"title_contains":"Inbox","x":100,"y":200,"dx":0,"dy":-6,"steps":4,"unit":"line|pixel","width":900,"height":700,"coord_space":"window|image|screen|percent|fraction","text":"...","keys":["cmd","l"],"key":"enter|escape|tab|backspace|space|up|down|left|right|home|end|pageup|pagedown","background":true,"activate":false,"on_occluded":"raise|error|warn","restore_focus":true,"wait_ms":500,"wait_for":"stable|change|settle","timeout_ms":5000,"poll_ms":180,"verify_change":false,"fallback_foreground":false,"inspect_after":false,"screenshot_after":false}
• browser_read_page: {"browser":"Google Chrome|Safari|Arc|...","backend":"auto|applescript|cdp","cdp_url":"http://127.0.0.1:9222","target_id":"...","window_id":122408,"browser_window_id":"93001297","window_index":1,"tab_id":"93001301","tab_index":1,"url_contains":"...","title_contains":"...","expected_url_contains":"...","selector":"main","format":"text|markdown|html","max_chars":32000,"offset":0,"include_links":false,"list_tabs":false}
• browser_eval: {"script":"return document.title;","browser":"Google Chrome|Safari|...","backend":"auto|applescript|cdp","cdp_url":"http://127.0.0.1:9222","target_id":"...","window_id":122408,"browser_window_id":"93001297","tab_id":"93001301","url_contains":"...","expected_url_contains":"...","allow_active_tab":false,"max_chars":32000}
• browser_tab: {"action":"open|activate|navigate|reload|back|forward|close","url":"https://...","browser":"Google Chrome|Safari|...","backend":"auto|applescript|cdp","cdp_url":"http://127.0.0.1:9222","target_id":"...","window_id":122408,"browser_window_id":"93001297","tab_id":"93001301","url_contains":"...","expected_url_contains":"...","active":true,"ignore_cache":false,"wait_until":"load|domcontentloaded|none","allow_active_tab":false}
• browser_cdp: {"action":"status|connect|launch|close_browser|targets|attach|console|network|eval|read_page|screenshot|click|fill|type|press_key|wait_for|set_files|emulate|send","cdp_url":"http://127.0.0.1:9222","browser":"chrome|edge|brave|chromium","headless":false,"target_id":"...","url_contains":"...","level":"error","failed_only":false,"request_id":"...","include_body":false,"script":"...","selector":"...","text":"...","key":"Enter","files":["/abs/path"],"width":1280,"height":800,"full_page":false,"cdp_method":"...","cdp_params":{}}
• mobile_list_devices: {"platform":"all|android|ios","include_offline":false}
• mobile_inspect: {"device_id":"...","platform":"android|ios","query":"Settings","interactive_only":false,"ocr_fallback":false}
• mobile_screenshot: {"device_id":"...","platform":"android|ios","include_image":true,"ocr":false,"ocr_languages":["zh-Hans","en-US"],"annotate":false,"detect_visual":false,"min_round":0.7,"grid":false,"grid_step":100,"save_temp":false,"output_path":"/tmp/frame.png","save_format":"png|jpeg","coord_space":"device|percent|fraction","sample_points":[{"name":"tab","x":50,"y":95}],"find_colors":[{"name":"badge","hex":"#FF3B30","region":{"x":0,"y":0,"width":50,"height":20,"coord_space":"percent"}}],"region":{"x":0,"y":0,"width":100,"height":50,"coord_space":"percent"},"max_dim":1280,"format":"png|jpeg"}
• mobile_act: {"action":"tap|double_tap|long_press|swipe|touch_down|touch_move|touch_up|touch_cancel|touch_path|pinch|type|key|launch_app|terminate_app|open_url|wait|status|keep_awake","device_id":"...","ref":"s1:e1|v1|t1","selector":"text=Submit","until_selector":"text=Settings","ocr_text":"Submit","wait_for_ocr":"Done","x":100,"y":200,"from_x":50,"from_y":80,"to_x":50,"to_y":20,"dx":5,"dy":-3,"pointer_id":0,"points":[{"x":100,"y":200,"duration_ms":200}],"hold_end_ms":120,"wait_ms":500,"wait_for":"stable|change|settle","coord_space":"device|image|percent|fraction","direction":"up|down|left|right","text":"...","method":"auto|paste|keystrokes|ime","key":"home|back|enter|wakeup","enable":true,"app":"...","url":"...","inspect_after":false,"screenshot_after":false,"screenshot_grid":false,"screenshot_format":"jpeg"}`
		}
	}

	s.addRichTool(ToolDef{
		Name:        "run_batch",
		Description: desc,
		InputSchema: objectSchema(map[string]JSONSchema{
			"steps": {
				Type:        "array",
				Description: "Ordered list of tool steps to execute sequentially.",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"tool": {
							Type:        "string",
							Description: "Tool name to execute.",
							Enum:        allowedNames,
						},
						"arguments": {
							Type:        "object",
							Description: "Argument object for this tool (shorthand alternative to args_json; avoids double-escaping JSON strings).",
						},
						"args_json": {
							Type:        "string",
							Description: "JSON object string of arguments for this tool (alternative to arguments; use \"{}\" when no arguments are needed).",
						},
						"continue_on_error": {
							Type:        "boolean",
							Description: "Keep running remaining steps even if this step fails (default false).",
						},
					},
					Required: []string{"tool"},
				},
			},
			"defaults": {
				Type:        "object",
				Description: "Optional default argument values (e.g. device_id, coord_space, window_id, app, workspace, worktree) merged into each step whose tool accepts the key, unless overridden by the step.",
			},
			"step_delay_ms": {
				Type:        "integer",
				Description: "Optional delay in milliseconds (0-5000) to pause between consecutive executed steps.",
			},
			"hold_focus": {
				Type:        "boolean",
				Description: "When true, suppresses intermediate restore_focus on ui_act steps (passing restore_focus=false) and restores focus once on the final ui_act step (restore_focus=true) to avoid focus thrashing.",
			},
		}, "steps"),
		Annotations: mutatingAnnotations("Run Batch Pipeline", !s.cfg.DisableExec || s.cfg.EnableComputerUse, false),
	}, s.toolRunBatch)

	// read_batch accepts only tools that are themselves read-only, enforced
	// server-side in runSteps, so its readOnlyHint is accurate.
	readOnly := map[string]bool{}
	readNames := make([]string, 0, len(s.tools))
	for _, t := range s.tools {
		if t.Annotations != nil && t.Annotations.ReadOnlyHint {
			readOnly[t.Name] = true
			readNames = append(readNames, t.Name)
		}
	}
	s.readOnlyTools = readOnly

	var readDesc string
	if s.cfg.ComputerUseOnly {
		readDesc = `Run several read-only macOS/Windows desktop or Android/iOS mobile inspection steps in ONE call (up to 25) without modifying anything. Only read-only UI/mobile tools are accepted; use run_batch for ui_act or mobile_act actions. Pass each step's arguments via an inline "arguments" object (preferred) or "args_json" string, and optionally share common fields via top-level "defaults" or pause between steps with "step_delay_ms" (0-5000).
Step tools and their arguments:
• ui_list_windows: {"app":"Safari","include_offscreen":false,"include_floating":false}
• ui_inspect: {"scope":"window|menubar|dock","window_id":123,"title_contains":"Inbox","app":"Safari","query":"Save","roles":["textarea","textfield","button"],"interactive_only":false,"web_only":false,"role_root":"AXWebArea|dialog","root_ref":"s1:e42","max_text_length":180}
• ui_screenshot: {"window_id":123,"title_contains":"Inbox","app":"Safari","web_only":false,"engine":"auto|screencapturekit|screencapture","save_temp":false,"output_path":"/tmp/shot.png","annotate":false,"max_dim":1280,"format":"png"}
• browser_read_page: {"browser":"Google Chrome|Safari|Arc|...","backend":"auto|applescript|cdp","cdp_url":"http://127.0.0.1:9222","target_id":"...","window_id":122408,"browser_window_id":"93001297","window_index":1,"tab_id":"93001301","tab_index":1,"url_contains":"...","title_contains":"...","expected_url_contains":"...","selector":"main","format":"text|markdown|html","max_chars":32000,"offset":0,"include_links":false,"list_tabs":false}
• mobile_list_devices: {"platform":"all|android|ios","include_offline":false}
• mobile_inspect: {"device_id":"...","platform":"android|ios","query":"Settings","interactive_only":false,"ocr_fallback":false}
• mobile_screenshot: {"device_id":"...","platform":"android|ios","include_image":true,"ocr":false,"ocr_languages":["zh-Hans","en-US"],"annotate":false,"detect_visual":false,"grid":false,"grid_step":100,"save_temp":false,"output_path":"/tmp/frame.png","save_format":"png|jpeg","coord_space":"device|percent|fraction","sample_points":[{"name":"tab","x":50,"y":95}],"region":{"x":0,"y":0,"width":100,"height":50,"coord_space":"percent"},"max_dim":1280,"format":"png|jpeg"}`
	} else {
		readDesc = `Run several read-only inspection steps in ONE call (up to 25) without modifying anything. Only read-only tools are accepted; use run_batch for edits, commits, worktree changes, or commands. Pass each step's arguments via an inline "arguments" object (preferred) or "args_json" string, and optionally share common fields via top-level "defaults" or pause between steps with "step_delay_ms" (0-5000).
Step tools and their arguments (all coding tools accept optional "workspace" and "worktree"):
• workspace_list: {}
• list_dir: {"path":"subdir"}
• search_code: {"query":"text","mode":"content|files","path":"subdir","regex":false,"limit":50}
• read_file: {"path":"file.go","start_line":1,"end_line":200} or {"paths":["a.go","b.go"]}
• git_status: {}
• git_diff: {"staged":false,"base":"HEAD","path":"file.go"}
• git_log: {"limit":20,"path":"file.go"}
• worktree_list: {}`
		if s.cfg.EnableComputerUse {
			readDesc += `
• ui_list_windows: {"app":"Safari","include_offscreen":false,"include_floating":false}
• ui_inspect: {"scope":"window|menubar|dock","window_id":123,"title_contains":"Inbox","app":"Safari","query":"Save","roles":["textarea","textfield","button"],"interactive_only":false,"web_only":false,"role_root":"AXWebArea|dialog","root_ref":"s1:e42","max_text_length":180}
• ui_screenshot: {"window_id":123,"title_contains":"Inbox","app":"Safari","web_only":false,"engine":"auto|screencapturekit|screencapture","save_temp":false,"output_path":"/tmp/shot.png","annotate":false,"max_dim":1280,"format":"png"}
• browser_read_page: {"browser":"Google Chrome|Safari|Arc|...","backend":"auto|applescript|cdp","cdp_url":"http://127.0.0.1:9222","target_id":"...","window_id":122408,"browser_window_id":"93001297","window_index":1,"tab_id":"93001301","tab_index":1,"url_contains":"...","title_contains":"...","expected_url_contains":"...","selector":"main","format":"text|markdown|html","max_chars":32000,"offset":0,"include_links":false,"list_tabs":false}
• mobile_list_devices: {"platform":"all|android|ios","include_offline":false}
• mobile_inspect: {"device_id":"...","platform":"android|ios","query":"Settings","interactive_only":false,"ocr_fallback":false}
• mobile_screenshot: {"device_id":"...","platform":"android|ios","include_image":true,"ocr":false,"ocr_languages":["zh-Hans","en-US"],"annotate":false,"detect_visual":false,"grid":false,"grid_step":100,"save_temp":false,"output_path":"/tmp/frame.png","save_format":"png|jpeg","coord_space":"device|percent|fraction","sample_points":[{"name":"tab","x":50,"y":95}],"region":{"x":0,"y":0,"width":100,"height":50,"coord_space":"percent"},"max_dim":1280,"format":"png|jpeg"}`
		}
	}

	s.addRichTool(ToolDef{
		Name:        "read_batch",
		Description: readDesc,
		InputSchema: objectSchema(map[string]JSONSchema{
			"steps": {
				Type:        "array",
				Description: "Ordered list of read-only tool steps to execute sequentially.",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"tool": {
							Type:        "string",
							Description: "Read-only tool name to execute.",
							Enum:        readNames,
						},
						"arguments": {
							Type:        "object",
							Description: "Argument object for this tool (shorthand alternative to args_json; avoids double-escaping JSON strings).",
						},
						"args_json": {
							Type:        "string",
							Description: "JSON object string of arguments for this tool (alternative to arguments; use \"{}\" when no arguments are needed).",
						},
						"continue_on_error": {
							Type:        "boolean",
							Description: "Keep running remaining steps even if this step fails (default false).",
						},
					},
					Required: []string{"tool"},
				},
			},
			"defaults": {
				Type:        "object",
				Description: "Optional default argument values (e.g. device_id, coord_space, window_id, app, workspace, worktree) merged into each step whose tool accepts the key, unless overridden by the step.",
			},
			"step_delay_ms": {
				Type:        "integer",
				Description: "Optional delay in milliseconds (0-5000) to pause between consecutive executed steps.",
			},
		}, "steps"),
		Annotations: readOnlyAnnotations("Read Batch"),
	}, s.toolReadBatch)
}

func (s *Server) runBatchDefWithoutFileWrites(def ToolDef) ToolDef {
	// Rebuild description without edit_file / write_file lines and clone the
	// steps->items->properties->tool enum without mutating the shared ToolDef.
	var keptLines []string
	for _, line := range strings.Split(def.Description, "\n") {
		if strings.Contains(line, "edit_file:") || strings.Contains(line, "write_file:") {
			continue
		}
		keptLines = append(keptLines, line)
	}
	def.Description = strings.Join(keptLines, "\n") + "\nNote: edit_file and write_file are disabled by --no-file-tools; use your host's native file tools to edit or create files."

	stepsProp, ok := def.InputSchema.Properties["steps"]
	if !ok || stepsProp.Items == nil {
		return def
	}
	toolProp, ok := stepsProp.Items.Properties["tool"]
	if !ok {
		return def
	}
	filteredEnum := make([]string, 0, len(toolProp.Enum))
	for _, name := range toolProp.Enum {
		if !isFileWriteTool(name) {
			filteredEnum = append(filteredEnum, name)
		}
	}
	toolProp.Enum = filteredEnum
	itemProps := make(map[string]JSONSchema, len(stepsProp.Items.Properties))
	for k, v := range stepsProp.Items.Properties {
		itemProps[k] = v
	}
	itemProps["tool"] = toolProp
	itemsCopy := *stepsProp.Items
	itemsCopy.Properties = itemProps
	stepsProp.Items = &itemsCopy
	topProps := make(map[string]JSONSchema, len(def.InputSchema.Properties))
	for k, v := range def.InputSchema.Properties {
		topProps[k] = v
	}
	topProps["steps"] = stepsProp
	def.InputSchema.Properties = topProps
	return def
}

func (s *Server) toolRunBatch(ctx context.Context, raw json.RawMessage) (toolOutput, error) {
	return s.runSteps(ctx, raw, nil)
}

func (s *Server) toolReadBatch(ctx context.Context, raw json.RawMessage) (toolOutput, error) {
	return s.runSteps(ctx, raw, s.readOnlyTools)
}

const maxBatchImages = 4

func (s *Server) toolInputProps(name string) map[string]JSONSchema {
	for _, t := range s.tools {
		if t.Name == name {
			return t.InputSchema.Properties
		}
	}
	return nil
}

// runSteps executes batch steps in order. A non-nil allowed set restricts the
// tools a step may invoke (read_batch passes only read-only tools).
func (s *Server) runSteps(ctx context.Context, raw json.RawMessage, allowed map[string]bool) (toolOutput, error) {
	var args struct {
		Steps       []json.RawMessage          `json:"steps"`
		Defaults    map[string]json.RawMessage `json:"defaults"`
		StepDelayMs int                        `json:"step_delay_ms"`
		HoldFocus   bool                       `json:"hold_focus"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolOutput{}, err
	}
	if len(args.Steps) == 0 {
		return toolOutput{}, errors.New("steps must contain at least 1 step")
	}
	if len(args.Steps) > maxBatchSteps {
		return toolOutput{}, fmt.Errorf("steps exceeds maximum batch size of %d", maxBatchSteps)
	}
	if args.StepDelayMs < 0 {
		return toolOutput{}, errors.New("step_delay_ms must be >= 0")
	}
	stepDelayMs := args.StepDelayMs
	if stepDelayMs > maxBatchStepDelayMs {
		stepDelayMs = maxBatchStepDelayMs
	}
	stepDelay := time.Duration(stepDelayMs) * time.Millisecond

	holdFocus := args.HoldFocus && allowed == nil
	lastUIActIdx := -1
	if holdFocus {
		for idx, rawStep := range args.Steps {
			var probe struct {
				Tool string `json:"tool"`
			}
			if json.Unmarshal(rawStep, &probe) == nil && strings.TrimSpace(probe.Tool) == "ui_act" {
				lastUIActIdx = idx
			}
		}
	}

	type stepOutcome struct {
		Index  int    `json:"index"`
		Tool   string `json:"tool"`
		OK     bool   `json:"ok"`
		Result any    `json:"result,omitempty"`
		Error  string `json:"error,omitempty"`
	}

	outcomes := make([]stepOutcome, 0, len(args.Steps))
	var batchImages []imageContent
	omittedImages := 0
	stoppedEarly := false

	for idx, rawStep := range args.Steps {
		if ctx.Err() != nil {
			return toolOutput{}, ctx.Err()
		}
		if idx > 0 && stepDelay > 0 {
			timer := time.NewTimer(stepDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return toolOutput{}, ctx.Err()
			case <-timer.C:
			}
		}
		var stepMap map[string]json.RawMessage
		if err := json.Unmarshal(rawStep, &stepMap); err != nil {
			return toolOutput{}, fmt.Errorf("step %d is not a JSON object: %w", idx, err)
		}

		var toolName string
		if rawTool, ok := stepMap["tool"]; ok {
			_ = json.Unmarshal(rawTool, &toolName)
		}
		toolName = strings.TrimSpace(toolName)
		if toolName == "" {
			return toolOutput{}, fmt.Errorf("step %d is missing 'tool'", idx)
		}
		if toolName == "run_batch" || toolName == "read_batch" {
			return toolOutput{}, fmt.Errorf("step %d cannot recursively invoke %s", idx, toolName)
		}
		if s.noFileTools.Load() && isFileWriteTool(toolName) {
			return toolOutput{}, fmt.Errorf("step %d: %q is disabled by --no-file-tools; use host native file tools instead", idx, toolName)
		}
		if allowed != nil && !allowed[toolName] {
			return toolOutput{}, fmt.Errorf("step %d: %q may modify files or run commands; read_batch only accepts read-only tools, use run_batch instead", idx, toolName)
		}
		if !s.hasTool(toolName) {
			return toolOutput{}, fmt.Errorf("step %d references unknown or disabled tool %q", idx, toolName)
		}

		var continueOnErr bool
		if rawCont, ok := stepMap["continue_on_error"]; ok {
			_ = json.Unmarshal(rawCont, &continueOnErr)
		}

		// Merge top-level defaults first (filtered to properties declared by the
		// step's tool so strict DisallowUnknownFields decoders never reject
		// cross-tool defaults like coord_space on mobile_screenshot), then layer
		// step-level arguments / args_json / flat keys on top.
		merged := make(map[string]json.RawMessage, len(args.Defaults)+len(stepMap))
		if len(args.Defaults) > 0 {
			toolProps := s.toolInputProps(toolName)
			for k, v := range args.Defaults {
				if toolProps != nil {
					if _, accepted := toolProps[k]; !accepted {
						continue
					}
				}
				merged[k] = v
			}
		}

		stepExplicitRestoreFocus := false
		if rawNested, ok := stepMap["arguments"]; ok {
			var nested map[string]json.RawMessage
			if json.Unmarshal(rawNested, &nested) == nil {
				for k, v := range nested {
					if k == "restore_focus" {
						stepExplicitRestoreFocus = true
					}
					merged[k] = v
				}
			}
		}
		if rawArgsJSON, ok := stepMap["args_json"]; ok {
			var encoded string
			if json.Unmarshal(rawArgsJSON, &encoded) == nil {
				encoded = strings.TrimSpace(encoded)
				if encoded != "" {
					var parsed map[string]json.RawMessage
					if err := json.Unmarshal([]byte(encoded), &parsed); err != nil {
						return toolOutput{}, fmt.Errorf("step %d invalid args_json: %w", idx, err)
					}
					for k, v := range parsed {
						if k == "restore_focus" {
							stepExplicitRestoreFocus = true
						}
						merged[k] = v
					}
				}
			} else {
				// Gracefully tolerate an LLM passing an inline JSON object instead of a string for args_json.
				var inlineObj map[string]json.RawMessage
				if json.Unmarshal(rawArgsJSON, &inlineObj) == nil {
					for k, v := range inlineObj {
						if k == "restore_focus" {
							stepExplicitRestoreFocus = true
						}
						merged[k] = v
					}
				}
			}
		}
		for k, v := range stepMap {
			if k == "tool" || k == "continue_on_error" || k == "arguments" || k == "args_json" {
				continue
			}
			if k == "restore_focus" {
				stepExplicitRestoreFocus = true
			}
			merged[k] = v
		}

		// Under hold_focus=true, suppress intermediate restore_focus on ui_act steps
		// and restore once on the final ui_act step unless the step explicitly chose
		// restore_focus (or the final step is an explicit activate/raise/open_app).
		if holdFocus && toolName == "ui_act" && !stepExplicitRestoreFocus {
			if idx < lastUIActIdx {
				merged["restore_focus"] = json.RawMessage("false")
			} else if idx == lastUIActIdx {
				var actionName string
				if rawAct, ok := merged["action"]; ok {
					_ = json.Unmarshal(rawAct, &actionName)
					actionName = strings.ToLower(strings.TrimSpace(actionName))
				}
				if actionName != "activate" && actionName != "raise" && actionName != "open_app" {
					merged["restore_focus"] = json.RawMessage("true")
				}
			}
		}

		mergedBytes, err := json.Marshal(merged)
		if err != nil {
			return toolOutput{}, err
		}

		stepStart := time.Now()
		progressFrom(ctx).report(float64(idx), float64(len(args.Steps)), fmt.Sprintf("step %d/%d: %s", idx+1, len(args.Steps), toolName))
		stepOut, callErr := s.invokeTool(ctx, toolName, mergedBytes)
		stepMs := time.Since(stepStart).Milliseconds()
		if callErr != nil {
			s.logf("  batch step %d/%d %s -> error (%dms): %s", idx+1, len(args.Steps), toolName, stepMs, callErr.Error())
			outcomes = append(outcomes, stepOutcome{
				Index: idx,
				Tool:  toolName,
				OK:    false,
				Error: callErr.Error(),
			})
			if !continueOnErr {
				stoppedEarly = idx < len(args.Steps)-1
				break
			}
			continue
		}

		if len(stepOut.Images) > 0 {
			batchImages = append(batchImages, stepOut.Images...)
			if len(batchImages) > maxBatchImages {
				omittedImages += len(batchImages) - maxBatchImages
				batchImages = batchImages[len(batchImages)-maxBatchImages:]
			}
		}

		outStr := stepOut.Text
		var parsedResult any = outStr
		var rawJSON json.RawMessage
		if json.Unmarshal([]byte(outStr), &rawJSON) == nil {
			parsedResult = rawJSON
		}

		commandFailed := false
		stepErrMsg := ""
		if toolName == "run_command" {
			var execRes struct {
				ExitCode int `json:"exit_code"`
			}
			if json.Unmarshal([]byte(outStr), &execRes) == nil && execRes.ExitCode != 0 {
				commandFailed = true
			}
		} else if toolName == "ui_act" {
			var uiRes struct {
				OK                 *bool  `json:"ok"`
				Error              string `json:"error"`
				Occluded           bool   `json:"occluded"`
				Background         *bool  `json:"background"`
				ForegroundRequired bool   `json:"foreground_required"`
				OccludedBy         *struct {
					App      string `json:"app"`
					WindowID int    `json:"window_id"`
				} `json:"occluded_by"`
			}
			if json.Unmarshal([]byte(outStr), &uiRes) == nil {
				var stepOnOccluded string
				if rawOcc, ok := merged["on_occluded"]; ok {
					_ = json.Unmarshal(rawOcc, &stepOnOccluded)
					stepOnOccluded = strings.ToLower(strings.TrimSpace(stepOnOccluded))
				}
				if (uiRes.OK != nil && !*uiRes.OK) || strings.TrimSpace(uiRes.Error) != "" {
					commandFailed = true
					if msg := strings.TrimSpace(uiRes.Error); msg != "" {
						stepErrMsg = msg
					} else {
						stepErrMsg = "ui_act reported failure"
					}
				} else if uiRes.Occluded && stepOnOccluded != "warn" {
					// Background Accessibility actions succeed even when occluded; foreground HID
					// actions reporting occluded=true without on_occluded='warn' are fatal.
					isBackground := uiRes.Background != nil && *uiRes.Background && !uiRes.ForegroundRequired
					if !isBackground {
						commandFailed = true
						if uiRes.OccludedBy != nil && strings.TrimSpace(uiRes.OccludedBy.App) != "" {
							stepErrMsg = fmt.Sprintf("target window occluded by %s (window_id %d)", uiRes.OccludedBy.App, uiRes.OccludedBy.WindowID)
						} else {
							stepErrMsg = "target window occluded during foreground ui_act"
						}
					}
				}
			}
		}
		s.logf("  batch step %d/%d %s -> ok=%v (%dms)", idx+1, len(args.Steps), toolName, !commandFailed, stepMs)

		outcomes = append(outcomes, stepOutcome{
			Index:  idx,
			Tool:   toolName,
			OK:     !commandFailed,
			Result: parsedResult,
			Error:  stepErrMsg,
		})
		if commandFailed && !continueOnErr {
			stoppedEarly = idx < len(args.Steps)-1
			break
		}
	}

	finalMsg := "completed"
	if stoppedEarly {
		finalMsg = "stopped early"
	}
	progressFrom(ctx).report(float64(len(outcomes)), float64(len(args.Steps)), finalMsg)

	resp := map[string]any{
		"completed_steps": len(outcomes),
		"total_steps":     len(args.Steps),
		"stopped_early":   stoppedEarly,
		"steps":           outcomes,
	}
	if omittedImages > 0 {
		resp["images_truncated"] = true
		resp["omitted_images"] = omittedImages
	}
	text, err := marshalToolJSON(resp)
	return toolOutput{Text: text, Images: batchImages}, err
}
