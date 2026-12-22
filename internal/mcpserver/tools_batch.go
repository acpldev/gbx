package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const maxBatchSteps = 25

func (s *Server) registerBatchTool() {
	allowedNames := make([]string, 0, len(s.tools))
	for _, t := range s.tools {
		if t.Name != "run_batch" {
			allowedNames = append(allowedNames, t.Name)
		}
	}

	// Keep the schema compact (3 scalar fields per step) so LLM constrained
	// decoding compilers (such as Gemini's FunctionDeclaration FSA) compile
	// tools/list instantaneously without combinatorial state explosion.
	var desc string
	if s.cfg.ComputerUseOnly {
		desc = `Execute an ordered pipeline of macOS/Windows desktop and Android/iOS mobile Computer Use steps in ONE call (up to 25 steps), halting automatically on failure unless continue_on_error=true.
Available step tools and their args_json fields:
• ui_list_windows: {"app":"Safari","include_offscreen":false}
• ui_inspect: {"scope":"window|menubar|dock","window_id":123,"app":"Safari","query":"Save","interactive_only":false,"web_only":false,"role_root":"AXWebArea","max_depth":14,"max_nodes":200,"max_text_length":180}
• ui_screenshot: {"window_id":123,"app":"Safari","annotate":false,"max_dim":1280,"format":"png"}
• ui_act: {"action":"press|set_value|move_window|resize_window|minimize_window|unminimize_window|close_window|open_app|quit_app|click|double_click|right_click|drag|scroll|type|hotkey|menu|focus|activate|wait","ref":"e1","window_id":123,"x":100,"y":200,"width":900,"height":700,"coord_space":"window|image|screen","text":"...","keys":["cmd","l"],"background":true,"activate":false,"restore_focus":true,"inspect_after":false,"screenshot_after":false}
• browser_read_page: {"browser":"Google Chrome|Safari|Arc|...","window_index":1,"tab_index":1,"url_contains":"...","title_contains":"...","selector":"main","format":"text|markdown|html","max_chars":32000,"offset":0,"include_links":false,"list_tabs":false}
• mobile_list_devices: {"platform":"all|android|ios","include_offline":false}
• mobile_inspect: {"device_id":"...","platform":"android|ios","query":"Settings","interactive_only":false}
• mobile_screenshot: {"device_id":"...","platform":"android|ios","annotate":false,"detect_visual":false,"min_round":0.7,"grid":false,"grid_step":100,"save_temp":false,"find_colors":[{"name":"badge","hex":"#FF3B30"}],"max_dim":1280,"format":"png|jpeg"}
• mobile_act: {"action":"tap|double_tap|long_press|swipe|touch_down|touch_move|touch_up|touch_cancel|touch_path|pinch|type|key|launch_app|terminate_app|open_url|wait","device_id":"...","ref":"e1|v1","selector":"text=Submit","until_selector":"text=Settings","x":100,"y":200,"dx":5,"dy":-3,"pointer_id":0,"points":[{"x":100,"y":200,"duration_ms":200}],"hold_end_ms":120,"wait_for":"stable|change","coord_space":"device|image|percent","direction":"up|down|left|right","text":"...","key":"home|back|enter","app":"...","url":"...","inspect_after":false,"screenshot_after":false,"screenshot_grid":false,"screenshot_format":"jpeg"}`
	} else {
		desc = `Execute an ordered pipeline of GBX coding operations in ONE call (up to 25 steps), halting automatically on failure or non-zero command exit unless continue_on_error=true.
Available step tools and their args_json fields (all tools accept optional "workspace" and "worktree"):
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
• ui_list_windows: {"app":"Safari","include_offscreen":false}
• ui_inspect: {"scope":"window|menubar|dock","window_id":123,"app":"Safari","query":"Save","interactive_only":false,"web_only":false,"role_root":"AXWebArea","max_depth":14,"max_nodes":200,"max_text_length":180}
• ui_screenshot: {"window_id":123,"app":"Safari","annotate":false,"max_dim":1280,"format":"png"}
• ui_act: {"action":"press|set_value|move_window|resize_window|minimize_window|unminimize_window|close_window|open_app|quit_app|click|double_click|right_click|drag|scroll|type|hotkey|menu|focus|activate|wait","ref":"e1","window_id":123,"x":100,"y":200,"width":900,"height":700,"coord_space":"window|image|screen","text":"...","keys":["cmd","l"],"background":true,"activate":false,"restore_focus":true,"inspect_after":false,"screenshot_after":false}
• browser_read_page: {"browser":"Google Chrome|Safari|Arc|...","window_index":1,"tab_index":1,"url_contains":"...","title_contains":"...","selector":"main","format":"text|markdown|html","max_chars":32000,"offset":0,"include_links":false,"list_tabs":false}
• mobile_list_devices: {"platform":"all|android|ios","include_offline":false}
• mobile_inspect: {"device_id":"...","platform":"android|ios","query":"Settings","interactive_only":false}
• mobile_screenshot: {"device_id":"...","platform":"android|ios","annotate":false,"detect_visual":false,"min_round":0.7,"grid":false,"grid_step":100,"save_temp":false,"find_colors":[{"name":"badge","hex":"#FF3B30"}],"max_dim":1280,"format":"png|jpeg"}
• mobile_act: {"action":"tap|double_tap|long_press|swipe|touch_down|touch_move|touch_up|touch_cancel|touch_path|pinch|type|key|launch_app|terminate_app|open_url|wait","device_id":"...","ref":"e1|v1","selector":"text=Submit","until_selector":"text=Settings","x":100,"y":200,"dx":5,"dy":-3,"pointer_id":0,"points":[{"x":100,"y":200,"duration_ms":200}],"hold_end_ms":120,"wait_for":"stable|change","coord_space":"device|image|percent","direction":"up|down|left|right","text":"...","key":"home|back|enter","app":"...","url":"...","inspect_after":false,"screenshot_after":false,"screenshot_grid":false,"screenshot_format":"jpeg"}`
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
						"args_json": {
							Type:        "string",
							Description: "JSON object string of arguments for this tool (use \"{}\" when no arguments are needed).",
						},
						"continue_on_error": {
							Type:        "boolean",
							Description: "Keep running remaining steps even if this step fails (default false).",
						},
					},
					Required: []string{"tool"},
				},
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
		readDesc = `Run several read-only macOS/Windows desktop or Android/iOS mobile inspection steps in ONE call (up to 25) without modifying anything. Only read-only UI/mobile tools are accepted; use run_batch for ui_act or mobile_act actions.
Step tools and their args_json fields:
• ui_list_windows: {"app":"Safari","include_offscreen":false}
• ui_inspect: {"scope":"window|menubar|dock","window_id":123,"app":"Safari","query":"Save","interactive_only":false,"web_only":false,"role_root":"AXWebArea","max_text_length":180}
• ui_screenshot: {"window_id":123,"app":"Safari","annotate":false,"max_dim":1280,"format":"png"}
• browser_read_page: {"browser":"Google Chrome|Safari|Arc|...","window_index":1,"tab_index":1,"url_contains":"...","title_contains":"...","selector":"main","format":"text|markdown|html","max_chars":32000,"offset":0,"include_links":false,"list_tabs":false}
• mobile_list_devices: {"platform":"all|android|ios","include_offline":false}
• mobile_inspect: {"device_id":"...","platform":"android|ios","query":"Settings","interactive_only":false}
• mobile_screenshot: {"device_id":"...","platform":"android|ios","annotate":false,"detect_visual":false,"grid":false,"grid_step":100,"max_dim":1280,"format":"png|jpeg"}`
	} else {
		readDesc = `Run several read-only inspection steps in ONE call (up to 25) without modifying anything. Only read-only tools are accepted; use run_batch for edits, commits, worktree changes, or commands.
Step tools and their args_json fields (all accept optional "workspace" and "worktree"):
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
• ui_list_windows: {"app":"Safari","include_offscreen":false}
• ui_inspect: {"scope":"window|menubar|dock","window_id":123,"app":"Safari","query":"Save","interactive_only":false,"web_only":false,"role_root":"AXWebArea","max_text_length":180}
• ui_screenshot: {"window_id":123,"app":"Safari","annotate":false,"max_dim":1280,"format":"png"}
• browser_read_page: {"browser":"Google Chrome|Safari|Arc|...","window_index":1,"tab_index":1,"url_contains":"...","title_contains":"...","selector":"main","format":"text|markdown|html","max_chars":32000,"offset":0,"include_links":false,"list_tabs":false}
• mobile_list_devices: {"platform":"all|android|ios","include_offline":false}
• mobile_inspect: {"device_id":"...","platform":"android|ios","query":"Settings","interactive_only":false}
• mobile_screenshot: {"device_id":"...","platform":"android|ios","annotate":false,"grid":false,"grid_step":100,"max_dim":1280,"format":"png|jpeg"}`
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
						"args_json": {
							Type:        "string",
							Description: "JSON object string of arguments for this tool (use \"{}\" when no arguments are needed).",
						},
						"continue_on_error": {
							Type:        "boolean",
							Description: "Keep running remaining steps even if this step fails (default false).",
						},
					},
					Required: []string{"tool"},
				},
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

// runSteps executes batch steps in order. A non-nil allowed set restricts the
// tools a step may invoke (read_batch passes only read-only tools).
func (s *Server) runSteps(ctx context.Context, raw json.RawMessage, allowed map[string]bool) (toolOutput, error) {
	var args struct {
		Steps []json.RawMessage `json:"steps"`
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

	type stepOutcome struct {
		Index  int    `json:"index"`
		Tool   string `json:"tool"`
		OK     bool   `json:"ok"`
		Result any    `json:"result,omitempty"`
		Error  string `json:"error,omitempty"`
	}

	outcomes := make([]stepOutcome, 0, len(args.Steps))
	var batchImages []imageContent
	stoppedEarly := false

	for idx, rawStep := range args.Steps {
		if ctx.Err() != nil {
			return toolOutput{}, ctx.Err()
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

		// Accept args_json string, nested "arguments" object, and/or flat step properties.
		merged := make(map[string]json.RawMessage, len(stepMap))
		if rawNested, ok := stepMap["arguments"]; ok {
			var nested map[string]json.RawMessage
			if json.Unmarshal(rawNested, &nested) == nil {
				for k, v := range nested {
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
						merged[k] = v
					}
				}
			} else {
				// Gracefully tolerate an LLM passing an inline JSON object instead of a string for args_json.
				var inlineObj map[string]json.RawMessage
				if json.Unmarshal(rawArgsJSON, &inlineObj) == nil {
					for k, v := range inlineObj {
						merged[k] = v
					}
				}
			}
		}
		for k, v := range stepMap {
			if k == "tool" || k == "continue_on_error" || k == "arguments" || k == "args_json" {
				continue
			}
			merged[k] = v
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
		if toolName == "run_command" {
			var execRes struct {
				ExitCode int `json:"exit_code"`
			}
			if json.Unmarshal([]byte(outStr), &execRes) == nil && execRes.ExitCode != 0 {
				commandFailed = true
			}
		}
		s.logf("  batch step %d/%d %s -> ok=%v (%dms)", idx+1, len(args.Steps), toolName, !commandFailed, stepMs)

		outcomes = append(outcomes, stepOutcome{
			Index:  idx,
			Tool:   toolName,
			OK:     !commandFailed,
			Result: parsedResult,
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

	text, err := marshalToolJSON(map[string]any{
		"completed_steps": len(outcomes),
		"total_steps":     len(args.Steps),
		"stopped_early":   stoppedEarly,
		"steps":           outcomes,
	})
	return toolOutput{Text: text, Images: batchImages}, err
}
