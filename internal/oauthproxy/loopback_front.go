package oauthproxy

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/acpldev/gbx/internal/modelsdev"
	"github.com/acpldev/gbx/internal/protocol"
)

// loopbackFrontMux serves Responses and adapts Chat Completions to it.
func loopbackFrontMux(key string, models, responses http.HandlerFunc) *http.ServeMux {
	return loopbackFrontMuxForContext(context.Background(), key, models, responses)
}

// loopbackFrontMuxForContext builds the loopback mux, bypassing the per-runtime
// previous_response_id history cache when disabled on ctx (for example when
// codex.Gateway already owns conversation history). Non-Codex runtimes use
// local summary compaction on /responses/compact by default.
func loopbackFrontMuxForContext(ctx context.Context, key string, models, responses http.HandlerFunc) *http.ServeMux {
	return loopbackFrontMuxWithCompact(ctx, key, models, responses, nil)
}

type fallbackModelLabelsKey struct{}

func withFallbackModelLabels(ctx context.Context, labels map[string]string) context.Context {
	if len(labels) == 0 {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	copied := make(map[string]string, len(labels))
	for k, v := range labels {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k != "" && v != "" {
			copied[k] = v
		}
	}
	if len(copied) == 0 {
		return ctx
	}
	return context.WithValue(ctx, fallbackModelLabelsKey{}, copied)
}

func fallbackModelLabelsFromContext(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	labels, _ := ctx.Value(fallbackModelLabelsKey{}).(map[string]string)
	return labels
}

func lookupFallbackModelLabel(labels map[string]string, id string) string {
	if len(labels) == 0 {
		return ""
	}
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return ""
	}
	if name := strings.TrimSpace(labels[trimmed]); name != "" {
		return name
	}
	for k, v := range labels {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if v != "" && strings.EqualFold(k, trimmed) {
			return v
		}
	}
	bare := strings.TrimSpace(stripContextModelSuffix(trimmed))
	if bare != "" && bare != trimmed {
		if name := strings.TrimSpace(labels[bare]); name != "" {
			return name
		}
		for k, v := range labels {
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if v != "" && strings.EqualFold(k, bare) {
				return v
			}
		}
	}
	return ""
}

func withModelListFallbackLabels(next http.HandlerFunc, fallbackLabels map[string]string) http.HandlerFunc {
	if len(fallbackLabels) == 0 {
		return next
	}
	return func(writer http.ResponseWriter, request *http.Request) {
		rec := &modelBufferWriter{}
		next(rec, request)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		if status != http.StatusOK {
			for k, vals := range rec.header {
				for _, v := range vals {
					writer.Header().Add(k, v)
				}
			}
			writer.WriteHeader(status)
			_, _ = writer.Write(rec.body.Bytes())
			return
		}
		var payload map[string]any
		if decodeProtocolJSON(rec.body.Bytes(), &payload) != nil || payload == nil {
			for k, vals := range rec.header {
				for _, v := range vals {
					writer.Header().Add(k, v)
				}
			}
			writer.WriteHeader(status)
			_, _ = writer.Write(rec.body.Bytes())
			return
		}
		rawData, ok := payload["data"].([]any)
		if !ok || len(rawData) == 0 {
			for k, vals := range rec.header {
				for _, v := range vals {
					writer.Header().Add(k, v)
				}
			}
			writer.WriteHeader(status)
			_, _ = writer.Write(rec.body.Bytes())
			return
		}
		entries := make([]map[string]any, 0, len(rawData))
		changed := false
		for _, raw := range rawData {
			entry, isMap := raw.(map[string]any)
			if !isMap {
				continue
			}
			id := strings.TrimSpace(stringValue(entry["id"]))
			name := strings.TrimSpace(stringValue(entry["name"]))
			display := strings.TrimSpace(stringValue(entry["display_name"]))
			if id != "" && (name == "" || name == id) && (display == "" || display == id) {
				if fallback := lookupFallbackModelLabel(fallbackLabels, id); fallback != "" && fallback != id {
					entry["name"] = fallback
					entry["display_name"] = fallback
					changed = true
				}
			}
			entries = append(entries, entry)
		}
		if !changed {
			for k, vals := range rec.header {
				for _, v := range vals {
					writer.Header().Add(k, v)
				}
			}
			writer.WriteHeader(status)
			_, _ = writer.Write(rec.body.Bytes())
			return
		}
		finalizeModelListNames(entries)
		payload["data"] = entries
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(status)
		_ = json.NewEncoder(writer).Encode(payload)
	}
}

func loopbackFrontMuxWithCompact(ctx context.Context, key string, models, responses, compact http.HandlerFunc) *http.ServeMux {
	if compact == nil {
		compact = localCompactionHandler(key, responses)
	}
	if fallbackLabels := fallbackModelLabelsFromContext(ctx); len(fallbackLabels) > 0 {
		models = withModelListFallbackLabels(models, fallbackLabels)
	}
	statefulResponses := responses
	statefulCompact := compact
	if !historyCacheDisabled(ctx) {
		cache := newResponsesHistoryCache()
		statefulResponses = withSharedResponsesHistory(key, cache, responses, true)
		statefulCompact = withSharedResponsesHistory(key, cache, compact, false)
	}
	chat := chatCompletionsFront(key, responses)
	singleModel := singleModelHandler(key, models)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"status":"ok"}`)
	})
	for _, prefix := range []string{"/v1", ""} {
		mux.HandleFunc(prefix+"/models", models)
		mux.HandleFunc(prefix+"/models/{id...}", singleModel)
		mux.HandleFunc(prefix+"/responses", statefulResponses)
		mux.HandleFunc(prefix+"/responses/compact", statefulCompact)
		mux.HandleFunc(prefix+"/chat/completions", chat)
	}
	return mux
}

type modelBufferWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *modelBufferWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *modelBufferWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *modelBufferWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}

func singleModelHandler(key string, listHandler http.HandlerFunc) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		if !modelsRequestAllowed(writer, request, key) {
			return
		}
		requestedID := strings.TrimSpace(request.PathValue("id"))
		if requestedID == "" {
			listHandler(writer, request)
			return
		}
		listReq := request.Clone(request.Context())
		listReq.URL.Path = "/v1/models"
		rec := &modelBufferWriter{}
		listHandler(rec, listReq)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		if status != http.StatusOK {
			for k, vals := range rec.header {
				for _, v := range vals {
					writer.Header().Add(k, v)
				}
			}
			writer.WriteHeader(status)
			_, _ = writer.Write(rec.body.Bytes())
			return
		}
		var payload struct {
			Data []map[string]any `json:"data"`
		}
		if json.Unmarshal(rec.body.Bytes(), &payload) != nil {
			writeProxyError(writer, http.StatusBadGateway, "api_error", "invalid model catalog response")
			return
		}
		var ciMatch, bareMatch, nameMatch map[string]any
		reqBare := stripContextModelSuffix(requestedID)
		for _, entry := range payload.Data {
			id, _ := entry["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if id == requestedID {
				writer.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(writer).Encode(entry)
				return
			}
			if ciMatch == nil && strings.EqualFold(id, requestedID) {
				ciMatch = entry
			}
			if bareMatch == nil && reqBare != "" && strings.EqualFold(stripContextModelSuffix(id), reqBare) {
				bareMatch = entry
			}
			if nameMatch == nil {
				for _, field := range []string{"name", "display_name"} {
					if label := strings.TrimSpace(stringValue(entry[field])); label != "" && strings.EqualFold(label, requestedID) {
						nameMatch = entry
						break
					}
				}
			}
		}
		chosen := ciMatch
		if chosen == nil {
			chosen = bareMatch
		}
		if chosen == nil {
			chosen = nameMatch
		}
		if chosen != nil {
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(chosen)
			return
		}
		writeProxyErrorDetail(writer, http.StatusNotFound, "invalid_request_error", "model_not_found", "model",
			fmt.Sprintf("The model %q does not exist", requestedID))
	}
}

// loopbackAuthorized checks the per-session key a client sends as a bearer
// token (or x-api-key). The comparison is constant-time.
func loopbackAuthorized(request *http.Request, key string) bool {
	if key == "" {
		return false
	}
	if keyMatches(request.Header.Get("x-api-key"), key) {
		return true
	}
	bearer := strings.TrimSpace(strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer "))
	return keyMatches(bearer, key)
}

func keyMatches(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// modelsRequestAllowed rejects an unauthorized or non-GET model-list request,
// writing the error. It reports whether the handler may proceed.
func modelsRequestAllowed(writer http.ResponseWriter, request *http.Request, key string) bool {
	if !loopbackAuthorized(request, key) {
		writeProxyErrorWithCode(writer, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "Invalid API key")
		return false
	}
	if request.Method != http.MethodGet {
		writeProxyError(writer, http.StatusMethodNotAllowed, "invalid_request_error", "Method not allowed")
		return false
	}
	return true
}

// inferenceRequestAllowed applies the same checks to a POST inference request.
func inferenceRequestAllowed(writer http.ResponseWriter, request *http.Request, key string) bool {
	if !loopbackAuthorized(request, key) {
		writeProxyErrorWithCode(writer, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "Invalid API key")
		return false
	}
	if request.Method != http.MethodPost {
		writeProxyError(writer, http.StatusMethodNotAllowed, "invalid_request_error", "Method not allowed")
		return false
	}
	return true
}

// modelListEntry is one row of the OpenAI-shaped model list. api_backend tells
// clients that support several wire protocols (such as Grok Build) to use
// Responses, the protocol every GBX runtime implements without translation on
// the client side.
func modelListEntry(model string) map[string]any {
	return map[string]any{"id": model, "object": "model", "created": 0, "owned_by": "gbx", "api_backend": "responses"}
}

// serveModelList answers a model-list request with plain IDs.
func serveModelList(writer http.ResponseWriter, request *http.Request, key string, models []string) {
	serveModelListWithDetails(writer, request, key, models, nil)
}

// serveModelListWithDetails answers a model-list request enriched with known
// per-model metadata (context_window, max_output_tokens, input_modalities,
// reasoning_efforts) so Responses clients like Grok Build and Codex see
// accurate limits, effort controls, and backends.
func serveModelListWithDetails(writer http.ResponseWriter, request *http.Request, key string, models []string, details map[string]protocol.ModelInfo) {
	serveModelListWithRoutes(writer, request, key, models, details, nil)
}

func serveModelListWithRoutes(writer http.ResponseWriter, request *http.Request, key string, models []string, details map[string]protocol.ModelInfo, routes map[string]string) {
	serveModelListWithProvider(writer, request, key, models, details, routes, "")
}

func serveModelListWithProvider(writer http.ResponseWriter, request *http.Request, key string, models []string, details map[string]protocol.ModelInfo, routes map[string]string, providerID string) {
	if !modelsRequestAllowed(writer, request, key) {
		return
	}
	index, _ := modelsdev.CachedIndex()
	data := make([]map[string]any, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, rawModel := range models {
		model := strings.TrimSpace(rawModel)
		if model == "" {
			continue
		}
		dedupKey := strings.ToLower(model)
		if seen[dedupKey] {
			continue
		}
		seen[dedupKey] = true
		entry := modelListEntry(model)
		target := model
		if routes != nil {
			if routed := strings.TrimSpace(routes[dedupKey]); routed != "" {
				target = routed
			}
		}
		info, hasDetail := lookupModelDetail(details, model)
		if !hasDetail && !strings.EqualFold(target, model) {
			info, hasDetail = lookupModelDetail(details, target)
		}
		displayName := strings.TrimSpace(info.DisplayName)
		if hasDetail {
			if displayName != "" {
				entry["name"] = displayName
				if displayName != model {
					entry["display_name"] = displayName
				}
			}
			if info.ContextWindow > 0 {
				entry["context_window"] = info.ContextWindow
				entry["max_input_tokens"] = info.ContextWindow
				entry["compact_threshold_pct"] = 0.85
			}
			if info.MaxOutputTokens > 0 {
				entry["max_output_tokens"] = info.MaxOutputTokens
			}
			if len(info.InputModalities) > 0 {
				entry["input_modalities"] = append([]string(nil), info.InputModalities...)
			}
			if info.SupportsParallelToolCalls != nil {
				entry["supports_parallel_tool_calls"] = *info.SupportsParallelToolCalls
			}
			if info.SupportsReasoningSummaries != nil {
				entry["supports_reasoning_summaries"] = *info.SupportsReasoningSummaries
			}
			if info.RateMultiplier != nil {
				entry["rate_multiplier"] = *info.RateMultiplier
				if unit := strings.TrimSpace(info.RateUnit); unit != "" {
					entry["rate_unit"] = unit
				}
			}
		}
		if index != nil {
			if _, ok := entry["context_window"]; !ok {
				if ctxWin, found := index.ContextWindow(providerID, target, firstNonEmptyString(displayName, model)); found && ctxWin > 0 {
					entry["context_window"] = ctxWin
					entry["max_input_tokens"] = ctxWin
					entry["compact_threshold_pct"] = 0.85
				}
			}
			if _, ok := entry["input_modalities"]; !ok {
				if mod, found := index.InputModalities(providerID, target, firstNonEmptyString(displayName, model)); found && len(mod) > 0 {
					entry["input_modalities"] = mod
				}
			}
			if _, ok := entry["max_output_tokens"]; !ok {
				if maxOut, found := index.MaxOutputTokens(providerID, target, firstNonEmptyString(displayName, model)); found && maxOut > 0 {
					entry["max_output_tokens"] = maxOut
				}
			}
		}
		if strings.HasSuffix(strings.ToLower(model), "[1m]") {
			existing, _ := entry["context_window"].(int)
			if existing < 1_000_000 {
				entry["context_window"] = 1_000_000
				entry["max_input_tokens"] = 1_000_000
				entry["compact_threshold_pct"] = 0.85
			}
		}
		levels, defaultLevel, known := info.ReasoningLevels, info.DefaultReasoningLevel, info.ReasoningKnown || len(info.ReasoningLevels) > 0
		if !known {
			levels, defaultLevel, known = resolveFallbackModelReasoning(index, providerID, target, firstNonEmptyString(displayName, model))
		}
		applyModelEntryReasoning(entry, levels, defaultLevel, known)
		data = append(data, entry)
	}
	writeModelList(writer, data)
}

func hasGeminiEffortSuffix(lower string) bool {
	return protocol.HasGeminiEffortSuffix(lower)
}

func resolveFallbackModelReasoning(index *modelsdev.Index, providerID, target, displayOrAlias string) ([]protocol.ReasoningLevel, string, bool) {
	bare := strings.TrimSpace(stripContextModelSuffix(target))
	lower := strings.ToLower(bare)
	if hasGeminiEffortSuffix(lower) {
		return nil, "", true
	}
	if lower == "kimi-for-coding-highspeed" {
		return nil, "", true
	}
	if index != nil {
		if efforts, found := index.Efforts(providerID, bare, displayOrAlias); found {
			levels, chosen := reasoningLevelsFromEfforts(efforts, "")
			return levels, chosen, true
		}
	}
	if lower == "kimi-for-coding" {
		levels, chosen := reasoningLevelsFromEfforts([]string{"low", "high", "max"}, "high")
		return levels, chosen, true
	}
	return protocol.GPTReasoningLevels(), protocol.GPTDefaultReasoningLevel, true
}

func reasoningLevelsFromEfforts(efforts []string, preferredDefault string) ([]protocol.ReasoningLevel, string) {
	if len(efforts) == 0 {
		return nil, ""
	}
	levels := make([]protocol.ReasoningLevel, 0, len(efforts))
	seen := make(map[string]bool, len(efforts))
	for _, raw := range efforts {
		effort := strings.ToLower(strings.TrimSpace(raw))
		if effort == "" || effort == "none" || seen[effort] {
			continue
		}
		seen[effort] = true
		_, desc, _ := grokEffortOptionMeta(effort, "")
		if desc == "" {
			desc = effort
		}
		levels = append(levels, protocol.ReasoningLevel{Effort: effort, Description: desc})
	}
	if len(levels) == 0 {
		return nil, ""
	}
	return levels, chooseDefaultEffort(levels, preferredDefault)
}

func chooseDefaultEffort(levels []protocol.ReasoningLevel, preferred string) string {
	return protocol.ChooseDefaultEffort(levels, preferred)
}

// applyModelEntryReasoning writes both Grok Build's reasoning-effort schema
// (supports_reasoning_effort, reasoning_efforts, reasoning_effort_server_default)
// and Codex/OpenAI's schema (supported_reasoning_levels, default_reasoning_level).
// Grok Build's ReasoningEffort enum only accepts none|minimal|low|medium|high|xhigh|max,
// so rungs outside that set (such as Codex's "ultra") are omitted from reasoning_efforts.
func partitionReasoningLevels(levels []protocol.ReasoningLevel) (codexLevels, grokLevels []protocol.ReasoningLevel) {
	codexLevels = make([]protocol.ReasoningLevel, 0, len(levels))
	seenCodex := make(map[string]bool, len(levels))
	grokLevels = make([]protocol.ReasoningLevel, 0, len(levels))
	for _, level := range levels {
		effort := strings.ToLower(strings.TrimSpace(level.Effort))
		if effort == "" || effort == "none" || seenCodex[effort] {
			continue
		}
		seenCodex[effort] = true
		_, desc, grokValid := grokEffortOptionMeta(effort, level.Description)
		if desc == "" {
			desc = firstNonEmptyString(level.Description, effort)
		}
		normalized := protocol.ReasoningLevel{Effort: effort, Description: desc}
		codexLevels = append(codexLevels, normalized)
		if grokValid {
			grokLevels = append(grokLevels, normalized)
		}
	}
	protocol.SortReasoningLevels(codexLevels)
	protocol.SortReasoningLevels(grokLevels)
	return codexLevels, grokLevels
}

func chooseGrokDefaultEffort(grokLevels []protocol.ReasoningLevel, defaultLevel string) string {
	preferred := strings.ToLower(strings.TrimSpace(defaultLevel))
	if preferred == "ultra" {
		preferred = "max"
	}
	return chooseDefaultEffort(grokLevels, preferred)
}

func applyModelEntryReasoning(entry map[string]any, levels []protocol.ReasoningLevel, defaultLevel string, known bool) {
	if entry == nil {
		return
	}
	codexLevels, grokLevels := partitionReasoningLevels(levels)
	if len(codexLevels) > 0 {
		entry["supported_reasoning_levels"] = codexLevels
		if chosen := chooseDefaultEffort(codexLevels, defaultLevel); chosen != "" {
			entry["default_reasoning_level"] = chosen
		}
	}
	if len(grokLevels) > 0 {
		grokDefault := chooseGrokDefaultEffort(grokLevels, defaultLevel)
		options := make([]map[string]any, 0, len(grokLevels))
		for _, level := range grokLevels {
			label, desc, _ := grokEffortOptionMeta(level.Effort, level.Description)
			opt := map[string]any{
				"value":       level.Effort,
				"label":       label,
				"description": desc,
			}
			if level.Effort == grokDefault {
				opt["default"] = true
			}
			options = append(options, opt)
		}
		entry["supports_reasoning_effort"] = true
		entry["reasoning_efforts"] = options
		if grokDefault != "" {
			entry["reasoning_effort_server_default"] = grokDefault
		}
		return
	}
	if known {
		entry["supports_reasoning_effort"] = false
	}
}

func grokEffortOptionMeta(effort, customDesc string) (label, description string, ok bool) {
	normalized := strings.ToLower(strings.TrimSpace(effort))
	switch normalized {
	case "minimal":
		label = "Minimal Effort"
	case "low":
		label = "Low Effort"
	case "medium":
		label = "Medium Effort"
	case "high":
		label = "High Effort"
	case "xhigh":
		label = "Extra High Effort"
	case "max":
		label = "Max Effort"
	case "ultra":
		return "", firstNonEmptyString(customDesc, "Maximum reasoning with automatic task delegation"), false
	default:
		return "", strings.TrimSpace(customDesc), false
	}
	description = protocol.EffortDescription(normalized)
	if trimmed := strings.TrimSpace(customDesc); trimmed != "" && !strings.EqualFold(trimmed, effort) {
		description = trimmed
	}
	return label, description, true
}

func lookupModelDetail(details map[string]protocol.ModelInfo, model string) (protocol.ModelInfo, bool) {
	if len(details) == 0 {
		return protocol.ModelInfo{}, false
	}
	trimmed := strings.TrimSpace(model)
	candidates := []string{trimmed, strings.ToLower(trimmed)}
	if bare := stripContextModelSuffix(trimmed); bare != trimmed {
		candidates = append(candidates, bare, strings.ToLower(bare))
	}
	for _, key := range candidates {
		if info, ok := details[key]; ok {
			return info, true
		}
	}
	bare := stripContextModelSuffix(trimmed)
	for key, info := range details {
		k := strings.TrimSpace(key)
		if strings.EqualFold(k, trimmed) || (bare != trimmed && strings.EqualFold(k, bare)) {
			return info, true
		}
	}
	return protocol.ModelInfo{}, false
}

// finalizeModelListNames ensures every /v1/models row carries both "name"
// (read by Grok Build TUI/ACP) and "display_name" (read by GBX/Codex probes)
// whenever a human-readable label is known, and disambiguates duplicate names
// with " [id]" so pickers and name-based lookups never collide.
func finalizeModelListNames(data []map[string]any) {
	if len(data) == 0 {
		return
	}
	counts := make(map[string]int, len(data))
	effectiveNames := make([]string, len(data))
	for i, entry := range data {
		if entry == nil {
			continue
		}
		id := strings.TrimSpace(stringValue(entry["id"]))
		name := strings.TrimSpace(stringValue(entry["name"]))
		display := strings.TrimSpace(stringValue(entry["display_name"]))
		label := firstNonEmptyString(name, display)
		if label != "" {
			if name == "" {
				entry["name"] = label
			}
			if display == "" && label != id {
				entry["display_name"] = label
			}
		}
		effective := firstNonEmptyString(label, id)
		effectiveNames[i] = effective
		if effective != "" {
			counts[strings.ToLower(effective)]++
		}
	}
	for i, entry := range data {
		if entry == nil {
			continue
		}
		id := strings.TrimSpace(stringValue(entry["id"]))
		effective := effectiveNames[i]
		if id == "" || effective == "" || counts[strings.ToLower(effective)] < 2 {
			continue
		}
		if strings.EqualFold(effective, id) {
			continue
		}
		disambiguated := effective + " [" + id + "]"
		entry["name"] = disambiguated
		if _, hasDisplay := entry["display_name"]; hasDisplay {
			entry["display_name"] = disambiguated
		}
	}
}

func writeModelList(writer http.ResponseWriter, data []map[string]any) {
	finalizeModelListNames(data)
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(map[string]any{"object": "list", "data": data})
}

// writeProxyError writes an OpenAI-shaped error body.
func writeProxyError(writer http.ResponseWriter, status int, errorType, message string) {
	writeProxyErrorDetail(writer, status, errorType, "", "", message)
}

// prepareEventStream sets the headers of a server-sent event response.
func prepareEventStream(writer http.ResponseWriter) {
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("Connection", "keep-alive")
}
