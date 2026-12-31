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
	const cuaRunStepsDoc = `
• ui_list_windows/ui_inspect/ui_screenshot: {"window_id","title_contains","web_only","engine":"auto|screencapturekit|screencapture","save_temp":false,"output_path","annotate"}
• ui_act: {"action":"press|move|drag|scroll|type|key|wait|...","ref":"s1:e1","from_x","from_y","to_x","to_y","steps":4,"unit":"line|pixel","coord_space":"window|image|percent|fraction","key":"enter|escape|tab","on_occluded":"raise|error|warn","wait_ms":500,"wait_for":"stable|change|settle"}
• browser_read_page/browser_eval/browser_tab/browser_cdp: {"action","backend","cdp_url","target_id","tab_id","selector","script","quality":85,"max_dim":1280,"timeout_ms"}
• mobile_list_devices/mobile_inspect/mobile_screenshot: {"device_id","include_image":true,"ocr":false,"save_format":"png|jpeg","output_path","sample_points","detect_visual"}
• mobile_act: {"action":"tap|swipe|type|key|wait|status|keep_awake|...","ref":"s1:e1|v1|t1","ocr_text","wait_for_ocr","method":"auto|paste|keystrokes|ime","key":"back|wakeup","enable":true,"wait_ms":500}`

	var desc string
	if s.cfg.ComputerUseOnly {
		desc = `Run up to 25 Computer Use steps sequentially (halts on error unless continue_on_error=true). Pass "arguments" (or "args_json"), optional "defaults", "step_delay_ms" (0-5000), "hold_focus":true.` + cuaRunStepsDoc
	} else {
		desc = `Run up to 25 steps sequentially (halts on error unless continue_on_error=true). Pass "arguments" (or "args_json"), optional "defaults", "step_delay_ms" (0-5000), "hold_focus":true.
Coding (optional "workspace","worktree"): workspace_list/add, list_dir, search_code, read_file, git_status/diff/log/commit, worktree_*, run_command
• edit_file: {"path","old_string","new_string","expected_hash"}
• write_file: {"path","content","overwrite","expected_hash"}`

		if s.cfg.EnableComputerUse {
			desc += cuaRunStepsDoc
		}
	}

	s.addRichTool(ToolDef{
		Name:        "run_batch",
		Description: desc,
		InputSchema: objectSchema(map[string]JSONSchema{
			"steps": {
				Type:        "array",
				Description: "Steps to run.",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"tool":              {Type: "string", Enum: allowedNames},
						"arguments":         {Type: "object", Description: "Step args object."},
						"args_json":         {Type: "string", Description: "JSON args string."},
						"continue_on_error": {Type: "boolean"},
					},
					Required: []string{"tool"},
				},
			},
			"defaults":      {Type: "object", Description: "Shared default args."},
			"step_delay_ms": {Type: "integer", Description: "0-5000 ms."},
			"hold_focus":    {Type: "boolean", Description: "Restore focus once at end."},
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

	const cuaReadStepsDoc = `
• ui_list_windows/ui_inspect/ui_screenshot/browser_read_page: {"window_id","title_contains","web_only","selector","list_tabs"}
• mobile_list_devices/mobile_inspect/mobile_screenshot: {"device_id","include_image":true,"save_format":"png|jpeg","sample_points","ocr"}`

	var readDesc string
	if s.cfg.ComputerUseOnly {
		readDesc = `Run up to 25 read-only Computer Use steps sequentially. Pass "arguments" (or "args_json"), optional "defaults", "step_delay_ms" (0-5000).` + cuaReadStepsDoc
	} else {
		readDesc = `Run up to 25 read-only steps sequentially. Pass "arguments" (or "args_json"), optional "defaults", "step_delay_ms" (0-5000).
Coding (optional "workspace","worktree"): workspace_list, list_dir, search_code, read_file, git_status, git_diff, git_log, worktree_list.`
		if s.cfg.EnableComputerUse {
			readDesc += cuaReadStepsDoc
		}
	}

	s.addRichTool(ToolDef{
		Name:        "read_batch",
		Description: readDesc,
		InputSchema: objectSchema(map[string]JSONSchema{
			"steps": {
				Type:        "array",
				Description: "Read-only steps.",
				Items: &JSONSchema{
					Type: "object",
					Properties: map[string]JSONSchema{
						"tool":              {Type: "string", Enum: readNames},
						"arguments":         {Type: "object", Description: "Step args object."},
						"args_json":         {Type: "string", Description: "JSON args string."},
						"continue_on_error": {Type: "boolean"},
					},
					Required: []string{"tool"},
				},
			},
			"defaults":      {Type: "object", Description: "Shared default args."},
			"step_delay_ms": {Type: "integer", Description: "0-5000 ms."},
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
