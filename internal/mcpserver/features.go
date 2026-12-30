package mcpserver

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

const (
	defaultWatchInterval    = 2 * time.Second
	defaultProgressInterval = 3 * time.Second
)

// ── Protocol version gating ─────────────────────────────────────────────────

// supportsStructuredOutput reports whether the negotiated protocol version
// defines Tool.outputSchema and CallToolResult.structuredContent (2025-06-18+).
func (s *Server) supportsStructuredOutput() bool {
	v, _ := s.protoVersion.Load().(string)
	switch v {
	case "2024-11-05", "2025-03-26":
		return false
	default:
		return true
	}
}

// supportsProgressMessage reports whether notifications/progress may carry a
// human-readable message (2025-03-26+).
func (s *Server) supportsProgressMessage() bool {
	v, _ := s.protoVersion.Load().(string)
	return v != "2024-11-05"
}

// ── Progress notifications ─────────────────────────────────────────────────

type progressCtxKey struct{}

// progressReporter emits notifications/progress for one tools/call whose
// request carried params._meta.progressToken. Progress values are strictly
// increasing as the MCP specification requires.
type progressReporter struct {
	s     *Server
	token json.RawMessage

	mu    sync.Mutex
	last  float64
	total float64
	sent  bool
}

func withProgress(ctx context.Context, p *progressReporter) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, progressCtxKey{}, p)
}

func progressFrom(ctx context.Context) *progressReporter {
	p, _ := ctx.Value(progressCtxKey{}).(*progressReporter)
	return p
}

// report sends an explicit progress value. total <= 0 keeps the previous total.
func (p *progressReporter) report(progress, total float64, message string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.sent && progress <= p.last {
		progress = p.last + 0.001
	}
	if total > 0 {
		p.total = total
	}
	p.last = progress
	p.sent = true
	curTotal := p.total
	p.mu.Unlock()
	p.send(progress, curTotal, message)
}

// tick advances progress without reaching the next whole number, so a long
// step inside run_batch never overtakes the next step boundary.
func (p *progressReporter) tick(message string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	next := p.last + (float64(int(p.last))+1-p.last)/10
	if next <= p.last {
		next = p.last + 0.001
	}
	p.last = next
	p.sent = true
	curTotal := p.total
	p.mu.Unlock()
	p.send(next, curTotal, message)
}

func (p *progressReporter) send(progress, total float64, message string) {
	params := map[string]any{
		"progressToken": p.token,
		"progress":      progress,
	}
	if total > 0 {
		params["total"] = total
	}
	if message != "" && p.s.supportsProgressMessage() {
		params["message"] = message
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return
	}
	_ = p.s.writeMessage(rpcMessage{
		JSONRPC: "2.0",
		Method:  "notifications/progress",
		Params:  raw,
	})
}

func (s *Server) progressInterval() time.Duration {
	if s.cfg.ProgressInterval > 0 {
		return s.cfg.ProgressInterval
	}
	return defaultProgressInterval
}

// ── Tool list change notifications ─────────────────────────────────────────

func (s *Server) watchInterval() time.Duration {
	if s.cfg.WatchInterval > 0 {
		return s.cfg.WatchInterval
	}
	return defaultWatchInterval
}

// watchToolList polls ~/.gbx/mcp.json and, when batch_only or no_file_tools
// changes the advertised tool set, sends notifications/tools/list_changed so
// clients refetch tools/list without removing and re-adding the server.
func (s *Server) watchToolList(ctx context.Context) {
	if s.cfg.LockWorkspaces || (s.batchOnlyPinned && s.noFileToolsPinned) {
		return
	}
	ticker := time.NewTicker(s.watchInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			persisted, err := LoadPersistedConfig(s.cfg.ConfigPath)
			if err != nil {
				continue
			}
			changed := false
			if !s.batchOnlyPinned && persisted.BatchOnly != s.batchOnly.Load() {
				s.batchOnly.Store(persisted.BatchOnly)
				changed = true
			}
			if !s.noFileToolsPinned && persisted.NoFileTools != s.noFileTools.Load() {
				s.noFileTools.Store(persisted.NoFileTools)
				changed = true
			}
			if !changed {
				continue
			}
			s.logf("tool list changed (batch_only=%v no_file_tools=%v)", s.batchOnly.Load(), s.noFileTools.Load())
			if s.initialized.Load() {
				_ = s.writeMessage(rpcMessage{
					JSONRPC: "2.0",
					Method:  "notifications/tools/list_changed",
				})
			}
		}
	}
}

// ── Output schemas ─────────────────────────────────────────────────────────

func schemaObj(props map[string]JSONSchema, required ...string) JSONSchema {
	return JSONSchema{Type: "object", Properties: props, Required: required}
}

func schemaArr(item JSONSchema) JSONSchema {
	return JSONSchema{Type: "array", Items: &item}
}

var (
	schemaStr  = JSONSchema{Type: "string"}
	schemaInt  = JSONSchema{Type: "integer"}
	schemaBool = JSONSchema{Type: "boolean"}
)

func gitStatusOutputSchema() JSONSchema {
	return schemaObj(map[string]JSONSchema{
		"repo":     schemaBool,
		"branch":   schemaStr,
		"detached": schemaBool,
		"upstream": schemaStr,
		"ahead":    schemaInt,
		"behind":   schemaInt,
		"added":    schemaInt,
		"deleted":  schemaInt,
		"files": schemaArr(schemaObj(map[string]JSONSchema{
			"path":       schemaStr,
			"orig_path":  schemaStr,
			"index":      schemaStr,
			"worktree":   schemaStr,
			"untracked":  schemaBool,
			"conflicted": schemaBool,
			"added":      schemaInt,
			"deleted":    schemaInt,
		})),
	}, "repo", "files")
}

func fileSliceProps() map[string]JSONSchema {
	return map[string]JSONSchema{
		"path":        schemaStr,
		"hash":        schemaStr,
		"size":        schemaInt,
		"total_lines": schemaInt,
		"start_line":  schemaInt,
		"end_line":    schemaInt,
		"truncated":   schemaBool,
		"content":     schemaStr,
	}
}

// outputSchemaFor returns the structured result schema of a tool, or nil when
// the tool returns structuredContent without a declared schema.
func outputSchemaFor(name string) *JSONSchema {
	var schema JSONSchema
	switch name {
	case "workspace_list":
		schema = schemaObj(map[string]JSONSchema{
			"locked": schemaBool,
			"workspaces": schemaArr(schemaObj(map[string]JSONSchema{
				"id":     schemaStr,
				"name":   schemaStr,
				"path":   schemaStr,
				"source": schemaStr,
				"branch": schemaStr,
			})),
		}, "locked", "workspaces")
	case "list_dir":
		schema = schemaObj(map[string]JSONSchema{
			"workspace": schemaStr,
			"path":      schemaStr,
			"entries": schemaArr(schemaObj(map[string]JSONSchema{
				"name":     schemaStr,
				"path":     schemaStr,
				"type":     schemaStr,
				"size":     schemaInt,
				"modified": schemaStr,
			})),
		}, "entries")
	case "read_file":
		props := fileSliceProps()
		batchItem := fileSliceProps()
		batchItem["error"] = schemaStr
		props["files"] = schemaArr(schemaObj(batchItem))
		schema = schemaObj(props)
	case "edit_file":
		schema = schemaObj(map[string]JSONSchema{
			"path":         schemaStr,
			"hash":         schemaStr,
			"replacements": schemaInt,
			"edited": schemaArr(schemaObj(map[string]JSONSchema{
				"path":         schemaStr,
				"hash":         schemaStr,
				"replacements": schemaInt,
			})),
		})
	case "write_file":
		schema = schemaObj(map[string]JSONSchema{
			"path":          schemaStr,
			"hash":          schemaStr,
			"bytes_written": schemaInt,
		}, "path", "hash")
	case "search_code":
		schema = schemaObj(map[string]JSONSchema{
			"mode":      schemaStr,
			"truncated": schemaBool,
			"files":     schemaArr(schemaStr),
			"matches": schemaArr(schemaObj(map[string]JSONSchema{
				"path": schemaStr,
				"line": schemaInt,
				"text": schemaStr,
			})),
		}, "mode")
	case "git_status":
		schema = gitStatusOutputSchema()
	case "git_diff":
		schema = schemaObj(map[string]JSONSchema{
			"diff":      schemaStr,
			"truncated": schemaBool,
		}, "diff", "truncated")
	case "git_log":
		schema = schemaObj(map[string]JSONSchema{
			"commits": schemaArr(schemaObj(map[string]JSONSchema{
				"hash":    schemaStr,
				"short":   schemaStr,
				"author":  schemaStr,
				"date":    schemaStr,
				"subject": schemaStr,
			})),
		}, "commits")
	case "git_commit":
		schema = schemaObj(map[string]JSONSchema{
			"commit": schemaStr,
			"output": schemaStr,
			"status": gitStatusOutputSchema(),
		}, "commit")
	case "run_command":
		schema = schemaObj(map[string]JSONSchema{
			"exit_code":         schemaInt,
			"timed_out":         schemaBool,
			"duration_ms":       schemaInt,
			"stdout":            schemaStr,
			"stderr":            schemaStr,
			"stdout_truncated":  schemaBool,
			"stderr_truncated":  schemaBool,
			"execution_backend": schemaStr,
		}, "exit_code", "timed_out", "duration_ms", "stdout", "stderr", "stdout_truncated", "stderr_truncated")
	case "run_batch", "read_batch":
		schema = schemaObj(map[string]JSONSchema{
			"completed_steps":  schemaInt,
			"total_steps":      schemaInt,
			"stopped_early":    schemaBool,
			"images_truncated": schemaBool,
			"omitted_images":   schemaInt,
			"steps": schemaArr(schemaObj(map[string]JSONSchema{
				"index":  schemaInt,
				"tool":   schemaStr,
				"ok":     schemaBool,
				"result": {Description: "Structured result of the step's tool."},
				"error":  schemaStr,
			}, "index", "tool", "ok")),
		}, "completed_steps", "total_steps", "stopped_early", "steps")
	case "ui_list_windows":
		schema = schemaObj(map[string]JSONSchema{
			"accessibility":    schemaBool,
			"screen_recording": schemaBool,
			"screen_locked":    schemaBool,
			"frontmost_app": schemaObj(map[string]JSONSchema{
				"app":       schemaStr,
				"bundle_id": schemaStr,
				"pid":       schemaInt,
			}),
			"helper_pid":        schemaInt,
			"helper_generation": schemaInt,
			"background_only":   schemaBool,
			"allowed_apps":      schemaArr(schemaStr),
			"windows": schemaArr(schemaObj(map[string]JSONSchema{
				"window_id":    schemaInt,
				"pid":          schemaInt,
				"app":          schemaStr,
				"bundle_name":  schemaStr,
				"bundle_id":    schemaStr,
				"title":        schemaStr,
				"frontmost":    schemaBool,
				"is_on_screen": schemaBool,
				"layer":        schemaInt,
				"z_order":      schemaInt,
				"occluded_by": schemaObj(map[string]JSONSchema{
					"window_id": schemaInt,
					"pid":       schemaInt,
					"app":       schemaStr,
					"bundle_id": schemaStr,
				}),
				"display_scale": {Type: "number"},
				"bounds": schemaObj(map[string]JSONSchema{
					"x":      {Type: "number"},
					"y":      {Type: "number"},
					"width":  {Type: "number"},
					"height": {Type: "number"},
				}),
			})),
		}, "accessibility", "screen_recording", "windows")
	case "ui_inspect":
		schema = schemaObj(map[string]JSONSchema{
			"snapshot":           schemaInt,
			"rebound_window_id":  schemaInt,
			"previous_window_id": schemaInt,
			"node_count":         schemaInt,
			"truncated":          schemaBool,
			"root_ref":           schemaStr,
			"role_root":          schemaStr,
			"role_root_found":    schemaBool,
			"root_bounds": schemaObj(map[string]JSONSchema{
				"x":      {Type: "number"},
				"y":      {Type: "number"},
				"width":  {Type: "number"},
				"height": {Type: "number"},
			}),
			"web_url":   schemaStr,
			"web_title": schemaStr,
			"hint":      schemaStr,
			"nodes": schemaArr(schemaObj(map[string]JSONSchema{
				"ref":         schemaStr,
				"role":        schemaStr,
				"title":       schemaStr,
				"description": schemaStr,
				"value":       schemaStr,
				"disabled":    schemaBool,
				"focused":     schemaBool,
				"editable":    schemaBool,
				"box":         schemaArr(JSONSchema{Type: "number"}),
				"depth":       schemaInt,
			})),
		}, "snapshot", "node_count", "truncated", "nodes")
	case "ui_screenshot":
		schema = schemaObj(map[string]JSONSchema{
			"full_screen":        schemaBool,
			"web_only":           schemaBool,
			"web_url":            schemaStr,
			"web_title":          schemaStr,
			"capture_engine":     schemaStr,
			"blank_frame":        schemaBool,
			"screen_locked":      schemaBool,
			"saved_path":         schemaStr,
			"rebound_window_id":  schemaInt,
			"previous_window_id": schemaInt,
			"image_width":        schemaInt,
			"image_height":       schemaInt,
			"scale_x":            {Type: "number"},
			"scale_y":            {Type: "number"},
			"mime_type":          schemaStr,
			"bytes":              schemaInt,
			"annotated":          schemaBool,
			"snapshot":           schemaInt,
			"annotated_count":    schemaInt,
			"elements": schemaArr(schemaObj(map[string]JSONSchema{
				"ref":   schemaStr,
				"role":  schemaStr,
				"label": schemaStr,
				"box":   schemaArr(JSONSchema{Type: "number"}),
			})),
		}, "image_width", "image_height", "scale_x", "scale_y", "mime_type")
	case "ui_act":
		schema = uiActOutputSchema()
	case "browser_read_page":
		schema = schemaObj(map[string]JSONSchema{
			"backend":           schemaStr,
			"browser":           schemaStr,
			"bundle_id":         schemaStr,
			"window_id":         schemaInt,
			"browser_window_id": schemaStr,
			"window_index":      schemaInt,
			"tab_id":            schemaStr,
			"tab_index":         schemaInt,
			"active":            schemaBool,
			"title":             schemaStr,
			"url":               schemaStr,
			"format":            schemaStr,
			"selector":          schemaStr,
			"matched_count":     schemaInt,
			"content":           schemaStr,
			"total_chars":       schemaInt,
			"offset":            schemaInt,
			"returned_chars":    schemaInt,
			"truncated":         schemaBool,
			"source_truncated":  schemaBool,
			"next_offset":       schemaInt,
			"links": schemaArr(schemaObj(map[string]JSONSchema{
				"text": schemaStr,
				"href": schemaStr,
			}, "text", "href")),
			"windows": schemaArr(schemaObj(map[string]JSONSchema{
				"window_id":         schemaInt,
				"browser_window_id": schemaStr,
				"window_index":      schemaInt,
				"title":             schemaStr,
				"bounds": schemaObj(map[string]JSONSchema{
					"x":      {Type: "number"},
					"y":      {Type: "number"},
					"width":  {Type: "number"},
					"height": {Type: "number"},
				}),
				"tab_count":        schemaInt,
				"active_tab_index": schemaInt,
				"active_tab_id":    schemaStr,
			}, "window_index", "tab_count")),
			"tabs": schemaArr(schemaObj(map[string]JSONSchema{
				"window_id":         schemaInt,
				"browser_window_id": schemaStr,
				"window_index":      schemaInt,
				"tab_id":            schemaStr,
				"tab_index":         schemaInt,
				"active":            schemaBool,
				"title":             schemaStr,
				"url":               schemaStr,
			}, "window_index", "tab_index", "active", "title", "url")),
			"tab_count": schemaInt,
			"fallback":  schemaStr,
			"hint":      schemaStr,
		}, "browser", "bundle_id")
	case "browser_eval":
		schema = schemaObj(map[string]JSONSchema{
			"backend":           schemaStr,
			"browser":           schemaStr,
			"bundle_id":         schemaStr,
			"window_id":         schemaInt,
			"browser_window_id": schemaStr,
			"window_index":      schemaInt,
			"tab_id":            schemaStr,
			"tab_index":         schemaInt,
			"active":            schemaBool,
			"title":             schemaStr,
			"url":               schemaStr,
			"result_type":       schemaStr,
			"value":             {Description: "JSON-serialized return value from JavaScript when not truncated or undefined."},
			"raw":               schemaStr,
			"total_chars":       schemaInt,
			"truncated":         schemaBool,
			"warning":           schemaStr,
			"hint":              schemaStr,
		}, "browser", "bundle_id", "result_type")
	case "browser_tab":
		schema = schemaObj(map[string]JSONSchema{
			"action":            schemaStr,
			"backend":           schemaStr,
			"browser":           schemaStr,
			"bundle_id":         schemaStr,
			"window_id":         schemaInt,
			"browser_window_id": schemaStr,
			"window_index":      schemaInt,
			"tab_id":            schemaStr,
			"target_id":         schemaStr,
			"tab_index":         schemaInt,
			"active":            schemaBool,
			"closed":            schemaBool,
			"title":             schemaStr,
			"url":               schemaStr,
			"warning":           schemaStr,
			"hint":              schemaStr,
		}, "action", "browser", "bundle_id")
	case "browser_cdp":
		schema = schemaObj(map[string]JSONSchema{
			"action":           schemaStr,
			"connected":        schemaBool,
			"managed":          schemaBool,
			"managed_pid":      schemaInt,
			"headless":         schemaBool,
			"user_data_dir":    schemaStr,
			"browser":          schemaStr,
			"protocol_version": schemaStr,
			"http_url":         schemaStr,
			"ws_url":           schemaStr,
			"discovered": schemaArr(schemaObj(map[string]JSONSchema{
				"source":   schemaStr,
				"http_url": schemaStr,
				"ws_url":   schemaStr,
				"browser":  schemaStr,
			})),
			"installed_browsers": schemaArr(schemaStr),
			"target_id":          schemaStr,
			"title":              schemaStr,
			"url":                schemaStr,
			"targets": schemaArr(schemaObj(map[string]JSONSchema{
				"target_id":     schemaStr,
				"type":          schemaStr,
				"title":         schemaStr,
				"url":           schemaStr,
				"attached":      schemaBool,
				"console_count": schemaInt,
				"network_count": schemaInt,
			})),
			"console_count": schemaInt,
			"console": schemaArr(schemaObj(map[string]JSONSchema{
				"seq":       schemaInt,
				"timestamp": schemaStr,
				"level":     schemaStr,
				"source":    schemaStr,
				"text":      schemaStr,
				"url":       schemaStr,
				"line":      schemaInt,
				"column":    schemaInt,
			})),
			"network_count": schemaInt,
			"network": schemaArr(schemaObj(map[string]JSONSchema{
				"seq":                 schemaInt,
				"request_id":          schemaStr,
				"url":                 schemaStr,
				"method":              schemaStr,
				"resource_type":       schemaStr,
				"status":              schemaInt,
				"status_text":         schemaStr,
				"mime_type":           schemaStr,
				"protocol":            schemaStr,
				"from_cache":          schemaBool,
				"encoded_data_length": {Type: "number"},
				"duration_ms":         schemaInt,
				"completed":           schemaBool,
				"failed":              schemaBool,
				"error_text":          schemaStr,
				"canceled":            schemaBool,
				"blocked_reason":      schemaStr,
				"started_at":          schemaStr,
			})),
			"request":       {Type: "object"},
			"response_body": schemaStr,
			"body_base64":   schemaBool,
			"result_type":   schemaStr,
			"value":         {Description: "JSON-serialized result value for eval, interaction, or raw CDP send actions."},
			"raw":           schemaStr,
			"content":       schemaStr,
			"total_chars":   schemaInt,
			"truncated":     schemaBool,
			"matched_count": schemaInt,
			"links": schemaArr(schemaObj(map[string]JSONSchema{
				"text": schemaStr,
				"href": schemaStr,
			}, "text", "href")),
			"image_width":  schemaInt,
			"image_height": schemaInt,
			"mime_type":    schemaStr,
			"bytes":        schemaInt,
			"saved_path":   schemaStr,
			"hint":         schemaStr,
		}, "action", "connected")
	case "mobile_list_devices":
		schema = schemaObj(map[string]JSONSchema{
			"capabilities": schemaObj(map[string]JSONSchema{
				"adb_path":                schemaStr,
				"android_cli_path":        schemaStr,
				"android_touch_agent":     schemaBool,
				"emulator_path":           schemaStr,
				"simctl_available":        schemaBool,
				"devicectl_available":     schemaBool,
				"idb_available":           schemaBool,
				"simulator_host_app":      schemaStr,
				"iphone_mirroring_active": schemaBool,
				"wda_url":                 schemaStr,
			}),
			"devices": schemaArr(schemaObj(map[string]JSONSchema{
				"device_id":  schemaStr,
				"platform":   schemaStr,
				"kind":       schemaStr,
				"name":       schemaStr,
				"model":      schemaStr,
				"os_version": schemaStr,
				"state":      schemaStr,
				"backend":    schemaStr,
			}, "device_id", "platform", "kind", "name", "state", "backend")),
		}, "capabilities", "devices")
	case "mobile_inspect":
		schema = mobileInspectOutputSchema()
	case "mobile_screenshot":
		schema = mobileScreenshotOutputSchema()
	case "mobile_act":
		schema = schemaObj(map[string]JSONSchema{
			"action": {
				Type:        "string",
				Description: "Executed mobile action. Cross-platform (Android + iOS): tap, double_tap, long_press, swipe, type, key, launch_app, terminate_app, open_url, wait, status, keep_awake. Stateful touch gestures (touch_down, touch_move, touch_up, touch_cancel, touch_path): Android via GbxTouchAgent (<5ms, 100Hz path) and iOS where WDA/idb supports it. Two-finger pinch: Android GbxTouchAgent and iOS WDA.",
			},
			"device_id": schemaStr,
			"platform":  schemaStr,
			"backend":   schemaStr,
			"method":    schemaStr,
			"waited_ms": schemaInt,
			"changed":   schemaBool,
			"settled":   schemaBool,
			"detail": {
				Type:        "object",
				Description: "Action-specific telemetry (e.g. x, y, from_x/from_y/to_x/to_y, waited_ms, changed, settled, diff, changed_ratio, phase, pointer_id; for action='status': screen_on, keyguard_locked, current_app, orientation, width, height, elapsed_ms; for action='keep_awake': stay_awake, stay_on_mode).",
				Properties: map[string]JSONSchema{
					"waited_ms":       schemaInt,
					"changed":         schemaBool,
					"settled":         schemaBool,
					"diff":            {Type: "number"},
					"changed_ratio":   {Type: "number", Description: "Fraction of changed pixels for visual waits."},
					"phase":           {Type: "string", Description: "Visual wait phase (e.g. 'settle')."},
					"x":               {Type: "number"},
					"y":               {Type: "number"},
					"pointer_id":      schemaInt,
					"screen_on":       schemaBool,
					"keyguard_locked": schemaBool,
					"stay_awake":      schemaBool,
					"stay_on_mode":    schemaStr,
					"current_app":     schemaStr,
					"orientation":     schemaStr,
					"width":           schemaInt,
					"height":          schemaInt,
					"elapsed_ms":      schemaInt,
				},
			},
			"inspect":    mobileInspectOutputSchema(),
			"screenshot": mobileScreenshotOutputSchema(),
		}, "action", "device_id", "platform", "backend")
	default:
		return nil
	}
	return &schema
}

// uiActOutputSchema describes the JSON object returned by ui_act. Action-specific
// fields are optional; only the executed action name is always present.
func uiActOutputSchema() JSONSchema {
	return schemaObj(map[string]JSONSchema{
		"action":              schemaStr,
		"method":              schemaStr,
		"background":          schemaBool,
		"foreground_required": schemaBool,
		"occluded":            schemaBool,
		"occluded_by": schemaObj(map[string]JSONSchema{
			"window_id": schemaInt,
			"pid":       schemaInt,
			"app":       schemaStr,
			"bundle_id": schemaStr,
		}),
		"window_id":          schemaInt,
		"rebound_window_id":  schemaInt,
		"previous_window_id": schemaInt,
		"ref_warning":        schemaStr,
		"focus_restored":     schemaBool,
		"clipboard_used":     schemaBool,
		"settled_ms":         {Type: "integer", Description: "Post-action wait_ms sleep performed on the Go side (never while holding the helper lock)."},
		"waited_ms":          schemaInt,
		"changed":            schemaBool,
		"settled":            schemaBool,
		"stable_ms":          schemaInt,
		"scrolled":           {Type: "boolean", Description: "With scroll verify_change=true: whether the window visibly changed."},
		"change_mad":         {Type: "number", Description: "Mean absolute luma difference of the before/after 32x32 fingerprints (scroll verify_change)."},
		"change_ratio":       {Type: "number", Description: "Fraction of fingerprint cells that changed (scroll verify_change)."},
		"steps":              schemaInt,
		"unit":               schemaStr,
		"ax_pid":             schemaInt,
		"ax_retried":         schemaBool,
		"delivery_note":      schemaStr,
		"inspect":            {Type: "object", Description: "Post-action ui_inspect result when inspect_after=true."},
		"screenshot":         {Type: "object", Description: "Post-action ui_screenshot metadata when screenshot_after=true."},
	}, "action")
}

func mobileInspectOutputSchema() JSONSchema {
	return schemaObj(map[string]JSONSchema{
		"snapshot":      schemaInt,
		"device_id":     schemaStr,
		"platform":      schemaStr,
		"backend":       schemaStr,
		"current_app":   schemaStr,
		"device_width":  schemaInt,
		"device_height": schemaInt,
		"orientation":   schemaStr,
		"node_count":    schemaInt,
		"truncated":     schemaBool,
		"ocr_engine":    schemaStr,
		"ocr_error":     schemaStr,
		"ocr_elements": schemaArr(schemaObj(map[string]JSONSchema{
			"ref":        schemaStr,
			"text":       schemaStr,
			"confidence": {Type: "number"},
			"x":          {Type: "number"},
			"y":          {Type: "number"},
			"image_x":    {Type: "number"},
			"image_y":    {Type: "number"},
			"box":        schemaArr(JSONSchema{Type: "number"}),
		})),
		"hint": schemaStr,
		"nodes": schemaArr(schemaObj(map[string]JSONSchema{
			"ref":         schemaStr,
			"role":        schemaStr,
			"resource_id": schemaStr,
			"text":        schemaStr,
			"description": schemaStr,
			"value":       schemaStr,
			"clickable":   schemaBool,
			"editable":    schemaBool,
			"disabled":    schemaBool,
			"box":         schemaArr(JSONSchema{Type: "number"}),
			"depth":       schemaInt,
		})),
	}, "snapshot", "device_id", "platform", "backend", "node_count", "truncated", "nodes")
}

func mobileScreenshotOutputSchema() JSONSchema {
	return schemaObj(map[string]JSONSchema{
		"device_id":       schemaStr,
		"platform":        schemaStr,
		"backend":         schemaStr,
		"device_width":    schemaInt,
		"device_height":   schemaInt,
		"orientation":     schemaStr,
		"image_width":     schemaInt,
		"image_height":    schemaInt,
		"scale_x":         {Type: "number"},
		"scale_y":         {Type: "number"},
		"mime_type":       schemaStr,
		"bytes":           schemaInt,
		"grid":            schemaBool,
		"grid_step":       schemaInt,
		"saved_path":      schemaStr,
		"saved_mime_type": schemaStr,
		"saved_width":     schemaInt,
		"saved_height":    schemaInt,
		"save_error":      schemaStr,
		"sampled_points": schemaArr(schemaObj(map[string]JSONSchema{
			"name": schemaStr,
			"x":    schemaInt,
			"y":    schemaInt,
			"r":    schemaInt,
			"g":    schemaInt,
			"b":    schemaInt,
			"hex":  schemaStr,
		}, "x", "y", "r", "g", "b", "hex")),
		"ocr_engine": schemaStr,
		"ocr_error":  schemaStr,
		"ocr_elements": schemaArr(schemaObj(map[string]JSONSchema{
			"ref":        schemaStr,
			"text":       schemaStr,
			"confidence": {Type: "number"},
			"x":          {Type: "number"},
			"y":          {Type: "number"},
			"image_x":    {Type: "number"},
			"image_y":    {Type: "number"},
			"box":        schemaArr(JSONSchema{Type: "number"}),
		})),
		"active_touches": schemaArr(schemaObj(map[string]JSONSchema{
			"pointer_id": schemaInt,
			"x":          {Type: "number"},
			"y":          {Type: "number"},
			"image_x":    {Type: "number"},
			"image_y":    {Type: "number"},
		})),
		"color_matches": schemaArr(schemaObj(map[string]JSONSchema{
			"name":    schemaStr,
			"x":       {Type: "number"},
			"y":       {Type: "number"},
			"image_x": {Type: "number"},
			"image_y": {Type: "number"},
			"box":     schemaArr(JSONSchema{Type: "number"}),
			"area":    schemaInt,
		})),
		"visual_elements": schemaArr(schemaObj(map[string]JSONSchema{
			"ref":       schemaStr,
			"x":         {Type: "number"},
			"y":         {Type: "number"},
			"image_x":   {Type: "number"},
			"image_y":   {Type: "number"},
			"box":       schemaArr(JSONSchema{Type: "number"}),
			"area":      schemaInt,
			"roundness": {Type: "number"},
		})),
		"annotated":       schemaBool,
		"snapshot":        schemaInt,
		"annotated_count": schemaInt,
		"elements": schemaArr(schemaObj(map[string]JSONSchema{
			"ref":   schemaStr,
			"role":  schemaStr,
			"label": schemaStr,
			"box":   schemaArr(JSONSchema{Type: "number"}),
		})),
	}, "device_id", "platform", "backend", "device_width", "device_height", "image_width", "image_height", "scale_x", "scale_y", "mime_type")
}
