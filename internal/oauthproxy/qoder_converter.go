package oauthproxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/modelrouting"
	"github.com/google/uuid"
)

type qoderModel struct {
	ID                 string         `json:"id"`
	Name               string         `json:"name,omitempty"`
	ContextWindow      int            `json:"context_window,omitempty"`
	MaxTokens          int            `json:"max_tokens,omitempty"`
	PriceFactor        *float64       `json:"price_factor,omitempty"`
	Reasoning          bool           `json:"reasoning,omitempty"`
	Vision             bool           `json:"vision,omitempty"`
	VisionKnown        bool           `json:"vision_known,omitempty"`
	IsNew              bool           `json:"is_new,omitempty"`
	PromotionAvailable bool           `json:"promotion_available,omitempty"`
	Source             string         `json:"source,omitempty"`
	Config             map[string]any `json:"config,omitempty"`
}

type qoderConvertedRequest struct {
	clientModel string
	model       qoderModel
	stream      bool
	maxTokens   int
	body        map[string]any
	adapter     *adapterRequest
	inputTokens int
}

type qoderToolCall struct {
	ID       string `json:"id,omitempty"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type qoderModelNotFoundError struct {
	model string
}

func (e *qoderModelNotFoundError) Error() string {
	return fmt.Sprintf("Qoder model %q is not available in this account's catalog", e.model)
}

func convertResponsesToQoder(raw []byte, catalog []qoderModel) (*qoderConvertedRequest, error) {
	return convertResponsesToQoderWithSession(raw, catalog, "")
}

func convertResponsesToQoderWithSession(raw []byte, catalog []qoderModel, httpSessionID string) (*qoderConvertedRequest, error) {
	return convertResponsesToQoderWithOptions(raw, catalog, httpSessionID, false)
}

func convertResponsesToQoderWithOptions(raw []byte, catalog []qoderModel, httpSessionID string, catalogFallback bool) (*qoderConvertedRequest, error) {
	request, err := parseResponsesRequest(raw)
	if err != nil {
		return nil, err
	}
	model, ok := qoderSelectModelWithOptions(request.Model, catalog, catalogFallback)
	if !ok {
		if len(catalog) == 0 && !catalogFallback {
			return nil, fmt.Errorf("Qoder has no available models")
		}
		return nil, &qoderModelNotFoundError{model: strings.TrimSpace(request.Model)}
	}
	if err := validateQoderTurns(request.Turns); err != nil {
		return nil, err
	}
	messages, lastUser := qoderTransformTurns(request.Turns)
	if system := strings.TrimSpace(request.System); system != "" {
		messages = append([]any{map[string]any{"role": "system", "content": system}}, messages...)
	}
	var tools []any
	if request.ToolChoice.Mode != toolChoiceNone {
		tools, err = qoderTransformTools(request.Tools)
		if err != nil {
			return nil, err
		}
	}
	maxTokens := request.MaxOutputTokens
	if maxTokens <= 0 && model.MaxTokens > 0 {
		maxTokens = model.MaxTokens
	}
	if model.MaxTokens > 0 && maxTokens > model.MaxTokens {
		maxTokens = model.MaxTokens
	}
	modelConfig := make(map[string]any, len(model.Config)+4)
	for key, value := range model.Config {
		modelConfig[key] = value
	}
	modelConfig["key"] = model.ID
	if _, exists := modelConfig["display_name"]; !exists && strings.TrimSpace(model.Name) != "" {
		modelConfig["display_name"] = strings.TrimSpace(model.Name)
	}
	if _, exists := modelConfig["is_reasoning"]; !exists {
		modelConfig["is_reasoning"] = model.Reasoning
	}
	if _, exists := modelConfig["max_output_tokens"]; !exists && model.MaxTokens > 0 {
		modelConfig["max_output_tokens"] = model.MaxTokens
	}
	if _, exists := modelConfig["source"]; !exists {
		modelConfig["source"] = model.Source
	}
	parameters := map[string]any{}
	if maxTokens > 0 {
		parameters["max_tokens"] = maxTokens
	}
	if request.Temperature != nil {
		parameters["temperature"] = *request.Temperature
	}
	if request.TopP != nil {
		parameters["top_p"] = *request.TopP
	}
	if len(request.Stop) > 0 {
		parameters["stop"] = request.Stop
	}
	if request.ParallelToolCalls != nil {
		parameters["parallel_tool_calls"] = *request.ParallelToolCalls
	}
	if request.Format != nil {
		if request.Format.Type == "json_object" {
			parameters["response_format"] = map[string]any{"type": "json_object"}
		} else if format := structuredOutputSchema(request.Format); format != nil {
			parameters["response_format"] = map[string]any{"type": "json_schema", "json_schema": format}
		}
	}
	if len(tools) > 0 {
		switch request.ToolChoice.Mode {
		case toolChoiceTool:
			parameters["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": request.ToolChoice.Name}}
		case toolChoiceRequired:
			parameters["tool_choice"] = toolChoiceRequired
		}
	}
	thinkingOff := strings.EqualFold(request.Effort, "none")
	if levels, _ := qoderReasoningLevels(model.Config); len(levels) > 0 {
		if thinkingOff {
			parameters["enable_thinking"] = false
		} else if matched := qoderMatchEffort(levels, request.Effort); matched != "" {
			parameters["enable_thinking"] = true
			parameters["reasoning_effort"] = matched
			delete(parameters, "temperature")
			delete(parameters, "top_p")
		}
	} else if thinkingOff && model.Reasoning {
		parameters["enable_thinking"] = false
	}
	recordID := qoderStableID("qoder-record", request.Model, string(raw), fmt.Sprintf("mt=%d", maxTokens))
	sessionSeed := firstNonEmptyString(strings.TrimSpace(request.CacheKey), strings.TrimSpace(httpSessionID), strings.TrimSpace(request.SafetyIdentifier), strings.TrimSpace(request.User), uuid.NewString())
	sessionID := qoderStableID("qoder-session", model.ID, sessionSeed) + "-" + sessionSeed
	chatContextText := qoderPrefix(lastUser, qoderChatContextMaxRunes)
	body := map[string]any{
		"request_id":       uuid.NewString(),
		"request_set_id":   recordID,
		"chat_record_id":   recordID,
		"session_id":       sessionID,
		"stream":           true,
		"chat_task":        "FREE_INPUT",
		"is_reply":         true,
		"is_retry":         false,
		"source":           1,
		"version":          "3",
		"session_type":     "qodercli",
		"agent_id":         "agent_common",
		"task_id":          "common",
		"code_language":    "",
		"chat_prompt":      "",
		"image_urls":       nil,
		"aliyun_user_type": "",
		"system":           "",
		"messages":         messages,
		"tools":            tools,
		"parameters":       parameters,
		"chat_context": map[string]any{
			"chatPrompt": "",
			"imageUrls":  nil,
			"extra": map[string]any{
				"context":         []any{},
				"modelConfig":     map[string]any{"key": model.ID, "is_reasoning": model.Reasoning},
				"originalContent": chatContextText,
			},
			"features": []any{},
			"text":     chatContextText,
		},
		"model_config": modelConfig,
		"business": map[string]any{
			"product":   "cli",
			"version":   qoderIDEVersion,
			"type":      "agent",
			"stage":     "start",
			"id":        uuid.NewString(),
			"name":      qoderPrefix(lastUser, 30),
			"begin_at":  time.Now().UnixMilli(),
			"model_key": model.ID,
		},
	}
	adapter := request.adapter(model.ID)
	adapter.toolNameMap = map[string]string{}
	return &qoderConvertedRequest{
		clientModel: request.Model,
		model:       model,
		stream:      request.Stream,
		maxTokens:   maxTokens,
		body:        body,
		adapter:     &adapter,
		inputTokens: adapter.inputTokens,
	}, nil
}

func validateQoderTurns(turns []conversationTurn) error {
	for _, turn := range turns {
		for _, part := range turn.Parts {
			switch part.Kind {
			case partFile:
				return fmt.Errorf("Qoder does not support input_file content parts")
			case partAudio:
				return fmt.Errorf("Qoder does not support input_audio content parts")
			case partImage:
				if part.FileID != "" && part.URL == "" && part.Data == "" {
					return fmt.Errorf("Qoder does not support image file_id references")
				}
			case partToolResult:
				for _, sub := range part.Output {
					if sub.Kind == partFile {
						return fmt.Errorf("Qoder does not support input_file content parts")
					}
					if sub.Kind == partAudio {
						return fmt.Errorf("Qoder does not support input_audio content parts")
					}
					if sub.Kind == partImage && sub.FileID != "" && sub.URL == "" && sub.Data == "" {
						return fmt.Errorf("Qoder does not support image file_id references")
					}
				}
			}
		}
	}
	return nil
}

// qoderKnownAliases maps normalized display names to upstream Qoder keys only
// as a secondary fallback when the live catalog's own IDs and display_name
// values do not match directly.
var qoderKnownAliases = map[string]string{
	"kimik3.2flash":    "kmodel",
	"kimik3.1pro":      "kmodel_latest",
	"kimik3":           "kmodel_latest",
	"kimik2.8preview":  "kmodel",
	"qwen4max":         "qmodel_latest",
	"qwen3.8max":       "qmodel_38max",
	"qwen3.8flash":     "qfmodel",
	"qwen3.7max":       "qmodel_latest",
	"qwen3.7plus":      "qmodel",
	"step5":            "jmodel",
	"glm5.4":           "gmodel_latest",
	"glm5.3":           "gmodel",
	"glm5.3flash":      "gfmodel",
	"deepseekv4pro":    "dmodel",
	"deepseekflash":    "dfmodel",
	"deepseekv4flash":  "dfmodel",
	"minimaxm4":        "mmodel_latest",
	"minimaxm3.1flash": "mmodel",
	"minimaxm3":        "mmodel",
	"mimov2.6pro":      "xmodel",
	"sonus":            "smodel",
	"cantus":           "cmodel",
	"qoduck":           "lmodel",
}

func qoderSelectModel(requested string, catalog []qoderModel) (qoderModel, bool) {
	return qoderSelectModelWithOptions(requested, catalog, false)
}

func qoderSelectModelWithOptions(requested string, catalog []qoderModel, catalogFallback bool) (qoderModel, bool) {
	base := stripContextModelSuffix(strings.TrimSpace(requested))
	if base == "" {
		if len(catalog) > 0 {
			return catalog[0], true
		}
		return qoderModel{}, false
	}

	idCandidates, nameCandidates := qoderModelCandidates(base)

	for _, candidate := range idCandidates {
		for _, model := range catalog {
			if strings.EqualFold(strings.TrimSpace(model.ID), candidate) {
				return model, true
			}
		}
	}
	for _, candidate := range nameCandidates {
		for _, model := range catalog {
			if strings.EqualFold(strings.TrimSpace(model.Name), candidate) {
				return model, true
			}
		}
	}
	for _, candidate := range append(append([]string(nil), nameCandidates...), idCandidates...) {
		want := qoderNormalizeModelAlias(candidate)
		if want == "" {
			continue
		}
		var matched qoderModel
		matches := 0
		for _, model := range catalog {
			if qoderNormalizeModelAlias(model.Name) == want || qoderNormalizeModelAlias(model.ID) == want {
				matched = model
				matches++
			}
		}
		if matches == 1 {
			return matched, true
		}
	}

	aliasKey := ""
	aliasName := ""
	for _, candidate := range append(append([]string(nil), nameCandidates...), idCandidates...) {
		if mapped, ok := qoderKnownAliases[qoderNormalizeModelAlias(candidate)]; ok {
			aliasKey = mapped
			aliasName = candidate
			for _, model := range catalog {
				if strings.EqualFold(strings.TrimSpace(model.ID), mapped) {
					return model, true
				}
			}
			break
		}
	}

	if qoderIsClaudeTierRequest(base) && len(catalog) > 0 {
		ids := make([]string, 0, len(catalog))
		for _, model := range catalog {
			ids = append(ids, model.ID)
		}
		selected := modelrouting.MapModel(base, "", ids)
		for _, model := range catalog {
			if strings.EqualFold(model.ID, selected) {
				return model, true
			}
		}
	}

	if catalogFallback {
		targetID := aliasKey
		targetName := aliasName
		if targetID == "" {
			targetID = qoderFallbackTargetID(base)
		}
		if targetID != "" {
			return qoderSynthesizeFallbackModel(targetID, targetName), true
		}
	}

	return qoderModel{}, false
}

func qoderModelCandidates(base string) (idCandidates, nameCandidates []string) {
	seenID := make(map[string]bool)
	seenName := make(map[string]bool)
	addID := func(value string) {
		value = stripContextModelSuffix(strings.TrimSpace(value))
		if value == "" {
			return
		}
		key := strings.ToLower(value)
		if !seenID[key] {
			seenID[key] = true
			idCandidates = append(idCandidates, value)
		}
	}
	addName := func(value string) {
		value = stripContextModelSuffix(strings.TrimSpace(value))
		if value == "" {
			return
		}
		key := strings.ToLower(value)
		if !seenName[key] {
			seenName[key] = true
			nameCandidates = append(nameCandidates, value)
		}
	}

	addID(base)
	addName(base)

	if strings.HasSuffix(base, ")") {
		if open := strings.LastIndex(base, "("); open > 0 {
			outer := strings.TrimSpace(base[:open])
			inner := stripContextModelSuffix(strings.TrimSpace(base[open+1 : len(base)-1]))
			if inner != "" {
				addID(inner)
				if idx := strings.LastIndex(inner, "/"); idx >= 0 && idx+1 < len(inner) {
					addID(inner[idx+1:])
				}
			}
			if outer != "" {
				addName(outer)
				if idx := strings.LastIndex(outer, "/"); idx >= 0 && idx+1 < len(outer) {
					addName(outer[idx+1:])
				}
			}
		}
	}
	if idx := strings.LastIndex(base, "/"); idx >= 0 && idx+1 < len(base) {
		tail := base[idx+1:]
		addID(tail)
		addName(tail)
	}
	return idCandidates, nameCandidates
}

func qoderFallbackTargetID(base string) string {
	if strings.HasSuffix(base, ")") {
		if open := strings.LastIndex(base, "("); open > 0 {
			inner := stripContextModelSuffix(strings.TrimSpace(base[open+1 : len(base)-1]))
			if inner != "" {
				if idx := strings.LastIndex(inner, "/"); idx >= 0 && idx+1 < len(inner) {
					inner = strings.TrimSpace(inner[idx+1:])
				}
				if inner != "" {
					return inner
				}
			}
		}
	}
	if idx := strings.LastIndex(base, "/"); idx >= 0 && idx+1 < len(base) {
		if tail := stripContextModelSuffix(strings.TrimSpace(base[idx+1:])); tail != "" {
			return tail
		}
	}
	return base
}

func qoderNormalizeModelAlias(value string) string {
	value = strings.ToLower(strings.TrimSpace(stripContextModelSuffix(value)))
	if value == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(value))
	for _, r := range value {
		switch r {
		case '-', '_', ' ', '\t', '\n', '\r':
			continue
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func qoderIsClaudeTierRequest(base string) bool {
	lower := strings.ToLower(strings.TrimSpace(base))
	if idx := strings.LastIndex(lower, "/"); idx >= 0 && idx+1 < len(lower) {
		lower = strings.TrimSpace(lower[idx+1:])
	}
	if lower == "claude" || strings.HasPrefix(lower, "claude-") {
		return true
	}
	switch lower {
	case modelrouting.TierOpus, modelrouting.TierSonnet, modelrouting.TierHaiku, modelrouting.TierFable:
		return true
	}
	for _, tier := range []string{"-opus", "-sonnet", "-haiku", "-fable"} {
		if strings.Contains(lower, tier) {
			return true
		}
	}
	return false
}

func qoderSynthesizeFallbackModel(id, name string) qoderModel {
	id = stripContextModelSuffix(strings.TrimSpace(id))
	name = strings.TrimSpace(name)
	if name == "" {
		name = id
	}
	return qoderModel{
		ID:            id,
		Name:          name,
		ContextWindow: 200_000,
		Source:        "system",
		Config: map[string]any{
			"key":          id,
			"display_name": name,
			"source":       "system",
		},
	}
}

func qoderTransformTools(tools []conversationTool) ([]any, error) {
	transformed := make([]any, 0, len(tools))
	for _, tool := range tools {
		name := strings.TrimSpace(tool.Name)
		if name == "" {
			return nil, fmt.Errorf("tool name is required")
		}
		schemaBytes := tool.Parameters
		if len(schemaBytes) == 0 || string(schemaBytes) == "null" {
			schemaBytes = json.RawMessage(`{"type":"object","properties":{}}`)
		} else {
			var probe map[string]any
			if err := decodeProtocolJSON(schemaBytes, &probe); err != nil {
				return nil, fmt.Errorf("tool %s has invalid parameters: %w", name, err)
			}
			schemaBytes = ensureObjectSchema(schemaBytes)
		}
		transformed = append(transformed, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        name,
				"description": tool.Description,
				"parameters":  schemaBytes,
			},
		})
	}
	return transformed, nil
}

func qoderTransformTurns(turns []conversationTurn) ([]any, string) {
	transformed := make([]any, 0, len(turns)+2)
	lastUser := ""
	for _, turn := range turns {
		switch turn.Role {
		case "user":
			mapped, userText := qoderTransformUserTurn(turn)
			transformed = append(transformed, mapped...)
			if strings.TrimSpace(userText) != "" {
				lastUser = userText
			}
		case "developer", "system":
			var texts []string
			for _, part := range turn.Parts {
				if part.Kind == partText && strings.TrimSpace(part.Text) != "" {
					texts = append(texts, part.Text)
				}
			}
			if len(texts) > 0 {
				transformed = append(transformed, map[string]any{
					"role":    "user",
					"content": strings.Join(texts, "\n"),
				})
			}
		case "assistant":
			if msg := qoderTransformAssistantTurn(turn); msg != nil {
				transformed = append(transformed, msg)
			}
		}
	}
	return transformed, lastUser
}

func qoderTransformUserTurn(turn conversationTurn) ([]any, string) {
	toolMessages := make([]any, 0, len(turn.Parts))
	parts := make([]any, 0, len(turn.Parts))
	var toolImages []any
	var textParts []string
	hasImages := false
	for _, part := range turn.Parts {
		switch part.Kind {
		case partText, partRefusal:
			if part.Text != "" {
				parts = append(parts, map[string]any{"type": "text", "text": part.Text})
				textParts = append(textParts, part.Text)
			}
		case partImage:
			if imageURL := part.imageURL(); imageURL != "" {
				hasImages = true
				parts = append(parts, map[string]any{"type": "image_url", "image_url": chatImageURLObject(part)})
			}
		case partToolResult:
			content := part.outputText()
			var toolText []string
			hasImage := false
			// Tool messages carry text and precede any user parts so
			// assistant(tool_calls) -> tool adjacency is always preserved.
			for _, sub := range part.Output {
				if sub.Kind == partText {
					toolText = append(toolText, sub.Text)
				}
				if sub.Kind == partImage {
					if imageURL := sub.imageURL(); imageURL != "" {
						hasImage = true
						hasImages = true
						toolText = append(toolText, "[image attached in the following user message]")
						toolImages = append(toolImages, map[string]any{"type": "text", "text": "Image from tool result " + part.CallID + ":"}, map[string]any{"type": "image_url", "image_url": chatImageURLObject(sub)})
					}
				}
			}
			if hasImage {
				content = strings.Join(toolText, "\n")
			}
			toolMessages = append(toolMessages, map[string]any{
				"role":         "tool",
				"tool_call_id": part.CallID,
				"content":      content,
			})
		}
	}
	messages := make([]any, 0, len(toolMessages)+1)
	messages = append(messages, toolMessages...)
	parts = append(parts, toolImages...)
	joinedText := strings.Join(textParts, "\n")
	if len(parts) > 0 {
		content := any(parts)
		if !hasImages {
			content = joinedText
		}
		messages = append(messages, map[string]any{"role": "user", "content": content})
	}
	if len(messages) == 0 {
		messages = append(messages, map[string]any{"role": "user", "content": ""})
	}
	return messages, joinedText
}

func qoderTransformAssistantTurn(turn conversationTurn) any {
	var textParts []string
	var reasoningParts []string
	toolCalls := make([]qoderToolCall, 0)
	for _, part := range turn.Parts {
		switch part.Kind {
		case partText, partRefusal:
			if part.Text != "" {
				textParts = append(textParts, part.Text)
			}
		case partReasoning:
			if strings.TrimSpace(part.Text) != "" {
				reasoningParts = append(reasoningParts, part.Text)
			}
		case partToolCall:
			arguments := strings.TrimSpace(string(part.Arguments))
			if arguments == "" || arguments == "null" {
				arguments = "{}"
			}
			call := qoderToolCall{ID: part.CallID, Type: "function"}
			call.Function.Name = part.Name
			call.Function.Arguments = arguments
			toolCalls = append(toolCalls, call)
		}
	}
	var content strings.Builder
	for _, r := range reasoningParts {
		content.WriteString("<thinking>")
		content.WriteString(r)
		content.WriteString("</thinking>\n\n")
	}
	if len(textParts) > 0 {
		content.WriteString(strings.Join(textParts, "\n"))
	}
	if content.Len() == 0 && len(toolCalls) == 0 {
		return nil
	}
	message := map[string]any{"role": "assistant"}
	if content.Len() > 0 {
		message["content"] = content.String()
	} else {
		message["content"] = " "
	}
	if len(toolCalls) > 0 {
		message["tool_calls"] = toolCalls
	}
	return message
}

func qoderStableID(prefix string, values ...string) string {
	hash := sha256.New()
	_, _ = hash.Write([]byte(prefix))
	for _, value := range values {
		_, _ = hash.Write([]byte{0})
		_, _ = hash.Write([]byte(value))
	}
	return hex.EncodeToString(hash.Sum(nil))[:16]
}

// qoderChatContextMaxRunes bounds the redundant metadata copies of the latest
// user turn in chat_context.text and chat_context.extra.originalContent. The
// full user message always stays untruncated in body["messages"]; bounding
// chat_context prevents post-compaction merged user turns (~40 KB) from being
// triplicated on every subsequent agentic loop request.
const qoderChatContextMaxRunes = 1024

func qoderPrefix(value string, maximum int) string {
	if maximum <= 0 {
		return value
	}
	count := 0
	for idx := range value {
		if count == maximum {
			return value[:idx]
		}
		count++
	}
	return value
}
