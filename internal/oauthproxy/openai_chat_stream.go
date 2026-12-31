package oauthproxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/tidwall/gjson"
)

const chatStreamDebugSampleBytes = 16 << 10

// chatToolCall accumulates one streamed OpenAI tool_call across its argument
// deltas, mirroring codexFunctionCall. Arguments arrive as partial JSON
// fragments and are joined before emission.
type chatToolCall struct {
	index     int
	order     int
	id        string
	name      string
	arguments strings.Builder
	emitted   bool
}

type chatCompletionsStreamState struct {
	assembler         *responseAssembler
	tools             map[string]*chatToolCall
	activeSlot        map[int]string
	nextSlot          int
	usage             map[string]any
	retained          int
	terminalSeen      bool
	sawResponsesEvent bool
}

type chatStreamDiagnostics struct {
	nonStreamJSON bool
	dataFrames    int
	doneSeen      bool
	nonSSEBytes   int
	debugSample   []byte
}

type sseReadStats struct {
	sawData     bool
	dataFrames  int
	doneSeen    bool
	plain       string
	debugSample []byte
}

// processChatCompletionsStream converts an OpenAI Chat Completions SSE stream
// (or non-SSE HTTP 200 JSON Chat Completion / NDJSON fallback) into OpenAI
// Responses events, feeding the shared assembler.
func processChatCompletionsStream(reader io.Reader, assembler *responseAssembler) error {
	_, err := processChatCompletionsStreamObserved(reader, assembler)
	return err
}

func processChatCompletionsStreamObserved(reader io.Reader, assembler *responseAssembler) (chatStreamDiagnostics, error) {
	var diag chatStreamDiagnostics
	buffered := bufio.NewReaderSize(reader, 64<<10)
	// Strip an optional UTF-8 BOM before sniffing the payload format.
	if bom, err := buffered.Peek(3); err == nil && len(bom) == 3 && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF {
		_, _ = buffered.Discard(3)
	}
	// Detect non-SSE JSON bodies up front (mirroring readCodexSSE) so upstreams
	// that answer stream=true with HTTP 200 application/json Chat Completions,
	// NDJSON chunks, or large JSON error envelopes work cleanly and bypass the
	// 16 MiB SSE line scanner limit.
	for {
		b, err := buffered.ReadByte()
		if err == io.EOF {
			return diag, fmt.Errorf("OpenAI Chat stream ended before finish_reason: %w", io.ErrUnexpectedEOF)
		}
		if err != nil {
			return diag, fmt.Errorf("read OpenAI Chat Completions event stream: %w", err)
		}
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			continue
		}
		_ = buffered.UnreadByte()
		if b == '{' {
			diag.nonStreamJSON = true
			raw, readErr := io.ReadAll(io.LimitReader(buffered, chatMaxResponseBytes+1))
			if readErr != nil {
				return diag, fmt.Errorf("read non-streaming OpenAI Chat Completions payload: %w", readErr)
			}
			if int64(len(raw)) > chatMaxResponseBytes {
				return diag, fmt.Errorf("OpenAI Chat Completions response exceeds %s limit", requestLimitLabel(chatMaxResponseBytes))
			}
			diag.nonSSEBytes = len(raw)
			if LogDebugEnabled() {
				diag.debugSample = boundedCopy(raw, chatStreamDebugSampleBytes)
			}
			if err := processChatCompletionsJSONPayload(raw, assembler); err != nil {
				return diag, err
			}
			return diag, nil
		}
		break
	}

	state := &chatCompletionsStreamState{
		assembler: assembler,
		tools:     make(map[string]*chatToolCall),
	}
	stats, err := readSSEPayloadObserved(buffered, "openai_chat", LogDebugEnabled(), state.process)
	diag.dataFrames = stats.dataFrames
	diag.doneSeen = stats.doneSeen
	diag.nonSSEBytes = len(stats.plain)
	diag.debugSample = stats.debugSample
	if err != nil {
		return diag, err
	}
	if !stats.sawData && stats.plain != "" {
		if stats.plain[0] == '{' {
			diag.nonStreamJSON = true
			if err := processChatCompletionsJSONPayload([]byte(stats.plain), assembler); err != nil {
				return diag, err
			}
			return diag, nil
		}
		return diag, fmt.Errorf("OpenAI Chat upstream returned non-SSE response without data frames: %w", io.ErrUnexpectedEOF)
	}
	if !state.terminalSeen {
		if state.sawResponsesEvent {
			return diag, fmt.Errorf("OpenAI Chat stream ended before finish_reason (upstream emitted Responses API events; verify provider protocol): %w", io.ErrUnexpectedEOF)
		}
		return diag, fmt.Errorf("OpenAI Chat stream ended before finish_reason: %w", io.ErrUnexpectedEOF)
	}
	if err := state.emitTools(); err != nil {
		return diag, err
	}
	// The upstream usage is authoritative and arrives in the final chunk, so it
	// must be applied after tool emission (which still counts tokens locally).
	chatApplyUsage(assembler, state.usage)
	return diag, assembler.finish()
}

// processChatCompletionsJSONPayload decodes either a single non-streaming
// Chat Completions JSON response (or JSON error envelope) or an NDJSON sequence
// of Chat Completions chunk objects.
func processChatCompletionsJSONPayload(raw []byte, assembler *responseAssembler) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && !gjson.ValidBytes(trimmed) {
		if frames, ok := splitNDJSONObjects(trimmed); ok {
			state := &chatCompletionsStreamState{
				assembler: assembler,
				tools:     make(map[string]*chatToolCall),
			}
			for _, frame := range frames {
				if err := state.process(frame); err != nil {
					return err
				}
			}
			if !state.terminalSeen {
				if state.sawResponsesEvent {
					return fmt.Errorf("OpenAI Chat stream ended before finish_reason (upstream emitted Responses API events; verify provider protocol): %w", io.ErrUnexpectedEOF)
				}
				return fmt.Errorf("OpenAI Chat stream ended before finish_reason: %w", io.ErrUnexpectedEOF)
			}
			if err := state.emitTools(); err != nil {
				return err
			}
			chatApplyUsage(assembler, state.usage)
			return assembler.finish()
		}
	}
	return processChatCompletionsNonStream(raw, assembler)
}

func splitNDJSONObjects(raw []byte) ([][]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var frames [][]byte
	for {
		var frame json.RawMessage
		err := dec.Decode(&frame)
		if err == io.EOF {
			return frames, len(frames) >= 2
		}
		if err != nil {
			return nil, false
		}
		trimmed := bytes.TrimSpace(frame)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return nil, false
		}
		frames = append(frames, trimmed)
	}
}

func boundedCopy(data []byte, limit int) []byte {
	if len(data) == 0 || limit <= 0 {
		return nil
	}
	if len(data) > limit {
		data = data[:limit]
	}
	out := make([]byte, len(data))
	copy(out, data)
	return out
}

// readChatCompletionsSSE reads OpenAI `data:` lines and hands each payload to
// consume. `[DONE]` and blank payloads are skipped.
func readChatCompletionsSSE(reader io.Reader, consume func([]byte) error) error {
	return readSSEPayload(reader, "openai_chat", consume)
}

// readSSEPayload reads standard SSE `data:` frames and also captures non-SSE
// HTTP 200 JSON error envelopes (common on OpenRouter/OneAPI gateways) so
// pre-stream gates can surface the real status and error.code instead of EOF.
func readSSEPayload(reader io.Reader, dialect string, consume func([]byte) error) error {
	_, err := readSSEPayloadObserved(reader, dialect, false, consume)
	return err
}

func readSSEPayloadObserved(reader io.Reader, dialect string, captureDebug bool, consume func([]byte) error) (sseReadStats, error) {
	var stats sseReadStats
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), codexResponsesMaxSSEEventBytes)
	var data strings.Builder
	var plain strings.Builder
	var headSample bytes.Buffer
	var lastFrame []byte
	const halfSample = chatStreamDebugSampleBytes / 2
	recordHead := func(line string) {
		if !captureDebug || headSample.Len() >= halfSample {
			return
		}
		remain := halfSample - headSample.Len()
		if len(line)+1 <= remain {
			headSample.WriteString(line)
			headSample.WriteByte('\n')
		} else {
			headSample.WriteString(line[:remain])
		}
	}
	finalizeDebug := func() {
		if !captureDebug {
			return
		}
		head := bytes.TrimSpace(headSample.Bytes())
		tail := bytes.TrimSpace(lastFrame)
		switch {
		case len(head) == 0 && len(tail) == 0:
			return
		case len(tail) == 0 || bytes.Contains(head, tail):
			stats.debugSample = boundedCopy(head, chatStreamDebugSampleBytes)
		case len(head) == 0:
			stats.debugSample = boundedCopy(tail, chatStreamDebugSampleBytes)
		default:
			var combined bytes.Buffer
			combined.Write(head)
			combined.WriteString("\n... [last frame] ...\n")
			combined.Write(tail)
			stats.debugSample = boundedCopy(combined.Bytes(), chatStreamDebugSampleBytes)
		}
	}
	flush := func() error {
		if data.Len() == 0 {
			return nil
		}
		payload := strings.TrimSpace(data.String())
		data.Reset()
		if payload == "" {
			return nil
		}
		if payload == "[DONE]" {
			stats.doneSeen = true
			return nil
		}
		stats.dataFrames++
		if captureDebug {
			lastFrame = boundedCopy([]byte(payload), halfSample)
		}
		return consume([]byte(payload))
	}
	for scanner.Scan() {
		line := scanner.Text()
		recordHead(line)
		if line == "" {
			if err := flush(); err != nil {
				finalizeDebug()
				return stats, err
			}
			continue
		}
		if value, ok := strings.CutPrefix(line, "data:"); ok {
			stats.sawData = true
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			if data.Len()+len(value) > codexResponsesMaxSSEEventBytes {
				finalizeDebug()
				return stats, fmt.Errorf("OpenAI Chat Completions SSE event exceeds %d bytes", codexResponsesMaxSSEEventBytes)
			}
			data.WriteString(strings.TrimPrefix(value, " "))
		} else if !stats.sawData && !strings.HasPrefix(line, "event:") && !strings.HasPrefix(line, "id:") &&
			!strings.HasPrefix(line, "retry:") && !strings.HasPrefix(line, ":") {
			if int64(plain.Len()+len(line)+1) <= chatMaxErrorBytes {
				plain.WriteString(line)
				plain.WriteByte('\n')
			}
		}
	}
	if err := scanner.Err(); err != nil {
		finalizeDebug()
		return stats, fmt.Errorf("read OpenAI Chat Completions event stream: %w", err)
	}
	if err := flush(); err != nil {
		finalizeDebug()
		return stats, err
	}
	if !stats.sawData {
		if trimmed := strings.TrimSpace(plain.String()); trimmed != "" {
			stats.plain = trimmed
			if envErr := detectJSONErrorEnvelope([]byte(trimmed), dialect); envErr != nil {
				finalizeDebug()
				return stats, envErr
			}
		}
	}
	finalizeDebug()
	return stats, nil
}

func isTruthyUpstreamError(v any) bool {
	switch typed := v.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return strings.TrimSpace(typed) != ""
	default:
		return true
	}
}

func (s *chatCompletionsStreamState) process(payload []byte) error {
	var event map[string]any
	if err := json.Unmarshal(payload, &event); err != nil {
		return fmt.Errorf("decode OpenAI Chat Completions chunk: %w", err)
	}
	if isTruthyUpstreamError(event["error"]) {
		return buildStreamUpstreamError("openai_chat", string(payload), "")
	}
	if usage := mapValue(event["usage"]); len(usage) > 0 {
		s.usage = chatMergeUsage(s.usage, usage)
	}
	choices := sliceValue(event["choices"])
	if len(choices) == 0 {
		if envErr := detectJSONErrorEnvelope(payload, "openai_chat"); envErr != nil {
			return envErr
		}
		if strings.HasPrefix(stringValue(event["type"]), "response.") {
			s.sawResponsesEvent = true
		}
		// The final chunk can carry only usage when stream_options.include_usage
		// is set, with an empty choices array.
		return nil
	}
	choice := mapValue(choices[0])
	delta := mapValue(choice["delta"])
	if delta == nil {
		delta = mapValue(choice["message"])
	}
	if delta != nil {
		// Reasoning precedes assistant content, matching Responses item order.
		if reasoning := chatExtractReasoningText(delta); reasoning != "" {
			s.assembler.nativeReasoning = true
			if err := s.assembler.addThinking(reasoning); err != nil {
				return err
			}
		}
		if refusal := stringValue(delta["refusal"]); refusal != "" {
			if s.assembler.stopReason == "" {
				s.assembler.stopReason = stopRefusal
			}
			if err := s.assembler.addRefusal(refusal); err != nil {
				return err
			}
		}
		if err := chatAddContent(s.assembler, delta["content"]); err != nil {
			return err
		}
		for _, rawAnn := range sliceValue(delta["annotations"]) {
			if ann := mapValue(rawAnn); ann != nil {
				if err := s.assembler.addAnnotation(ann); err != nil {
					return err
				}
			}
		}
		for _, rawCall := range sliceValue(delta["tool_calls"]) {
			if err := s.accumulateToolCall(mapValue(rawCall)); err != nil {
				return err
			}
		}
	}
	if finish := stringValue(choice["finish_reason"]); finish != "" {
		s.terminalSeen = true
		if finish != "stop" || s.assembler.stopReason != stopRefusal {
			s.assembler.stopReason = chatStopReason(finish)
		}
	}
	return nil
}

// chatExtractReasoningText reads reasoning text from OpenAI-compatible Chat
// delta/message objects across provider dialects without double-counting when
// gateways like OpenRouter emit both `reasoning` and `reasoning_details`.
func chatExtractReasoningText(obj map[string]any) string {
	if obj == nil {
		return ""
	}
	if text := stringValue(obj["reasoning_content"]); text != "" {
		return text
	}
	if text := stringValue(obj["reasoning"]); text != "" {
		return text
	}
	if details := sliceValue(obj["reasoning_details"]); len(details) > 0 {
		var out strings.Builder
		for _, raw := range details {
			part := mapValue(raw)
			if part == nil {
				continue
			}
			switch stringValue(part["type"]) {
			case "reasoning.text":
				out.WriteString(stringValue(part["text"]))
			case "reasoning.summary":
				out.WriteString(stringValue(part["summary"]))
			default:
				if text := stringValue(part["text"]); text != "" {
					out.WriteString(text)
				} else if summary := stringValue(part["summary"]); summary != "" {
					out.WriteString(summary)
				}
			}
		}
		return out.String()
	}
	return ""
}

// chatMergeUsage merges multi-frame Chat usage chunks so a completion-only or
// partial final chunk does not erase earlier prompt_tokens or cache details.
func chatMergeUsage(dst, src map[string]any) map[string]any {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]any, len(src))
	}
	for key, val := range src {
		if val == nil {
			continue
		}
		if nestedSrc, ok := val.(map[string]any); ok {
			if len(nestedSrc) == 0 {
				continue
			}
			existing, _ := dst[key].(map[string]any)
			merged := make(map[string]any, len(existing)+len(nestedSrc))
			for nk, nv := range existing {
				merged[nk] = nv
			}
			for nk, nv := range nestedSrc {
				if nv != nil {
					merged[nk] = nv
				}
			}
			dst[key] = merged
			continue
		}
		if key == "prompt_tokens" && intValue(val) == 0 && intValue(dst[key]) > 0 {
			continue
		}
		dst[key] = val
	}
	return dst
}

func (s *chatCompletionsStreamState) accumulateToolCall(raw map[string]any) error {
	if s.tools == nil {
		s.tools = make(map[string]*chatToolCall)
	}
	if s.activeSlot == nil {
		s.activeSlot = make(map[int]string)
	}
	index := intValue(raw["index"])
	id := stringValue(raw["id"])
	key := s.activeSlot[index]
	if key == "" {
		key = fmt.Sprintf("%d", index)
	}
	call := s.tools[key]
	// Some OpenAI-compatible gateways omit index (defaulting every parallel call
	// to 0) and distinguish concurrent calls only by id. Open a new slot instead
	// of concatenating two distinct calls into one corrupted entry.
	if call != nil && id != "" && call.id != "" && call.id != id {
		s.nextSlot++
		key = fmt.Sprintf("%d#%d", index, s.nextSlot)
		call = nil
	}
	if call == nil {
		if len(s.tools) >= assemblerMaxToolCalls {
			return fmt.Errorf("OpenAI Chat tool call stream exceeds %d concurrent tool calls", assemblerMaxToolCalls)
		}
		call = &chatToolCall{index: index, order: s.nextSlot}
		s.tools[key] = call
		s.activeSlot[index] = key
	}
	if id != "" {
		call.id = id
	}
	if function := mapValue(raw["function"]); function != nil {
		if name := stringValue(function["name"]); name != "" {
			merged, err := chatToolNameDelta(call.name, name, s.assembler.request.declaredToolNames)
			if err != nil {
				return err
			}
			if added := len(merged) - len(call.name); added > 0 {
				if s.retained+added > assemblerMaxRetainedBytes {
					return fmt.Errorf("OpenAI Chat tool call names exceed %d bytes", assemblerMaxRetainedBytes)
				}
				s.retained += added
			}
			call.name = merged
		}
		if arguments := stringValue(function["arguments"]); arguments != "" {
			if s.retained+len(arguments) > assemblerMaxRetainedBytes {
				return fmt.Errorf("OpenAI Chat tool call arguments exceed %d bytes", assemblerMaxRetainedBytes)
			}
			s.retained += len(arguments)
			call.arguments.WriteString(arguments)
		}
	}
	return nil
}

// isValidToolNameIdentifier reports whether name is a clean, bounded ASCII
// function/tool identifier (letters, digits, '_', '-', '.', ':'). It rejects
// whitespace, newlines, control chars, Unicode reasoning/DSML markers, and
// oversized strings so malformed model payloads never escape as tool calls.
func isValidToolNameIdentifier(name string) bool {
	if len(name) == 0 || len(name) > 128 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.' || c == ':' {
			continue
		}
		return false
	}
	return true
}

// isTruncatedDeclaredToolPrefix reports whether name is missing from declared
// yet is a strict proper prefix of a declared tool name (indicating a clipped
// streaming fragment such as "look" for "lookup").
func isTruncatedDeclaredToolPrefix(name string, declared map[string]struct{}) bool {
	if declared == nil || name == "" {
		return false
	}
	if _, ok := declared[name]; ok {
		return false
	}
	for candidate := range declared {
		if len(candidate) > len(name) && strings.HasPrefix(candidate, name) {
			return true
		}
	}
	return false
}

// Some gateways stream name fragments, others repeat the complete name. Prefer
// exact prefixes of declared names and fail closed on malformed payloads or
// ambiguous prefix splits; clean syntactically valid undeclared tool names
// (e.g. a model hallucinating "run_command") pass through so the agent runtime
// can return a recoverable "Tool not found" error instead of aborting the HTTP
// stream with a 5xx retry loop.
func chatToolNameDelta(current, delta string, declared map[string]struct{}) (string, error) {
	if !isValidToolNameIdentifier(delta) {
		return "", fmt.Errorf("OpenAI Chat provider returned a malformed, ambiguous or undeclared tool name (payload omitted)")
	}
	maxBytes := 128
	if declared != nil {
		maxBytes = 0
		for name := range declared {
			maxBytes = max(maxBytes, len(name))
		}
	}
	validPrefix := func(name string) bool {
		if len(name) == 0 || len(name) > maxBytes {
			return false
		}
		if declared == nil {
			return true
		}
		for candidate := range declared {
			if strings.HasPrefix(candidate, name) {
				return true
			}
		}
		return false
	}
	var candidates []string
	if len(current)+len(delta) <= maxBytes && validPrefix(current+delta) {
		candidates = append(candidates, current+delta)
	}
	if current != "" && strings.HasPrefix(delta, current) && validPrefix(delta) {
		if len(candidates) == 0 || candidates[0] != delta {
			candidates = append(candidates, delta)
		}
	}
	if declared == nil && current == delta {
		return current, nil
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	if len(candidates) > 1 {
		return "", fmt.Errorf("OpenAI Chat provider returned a malformed, ambiguous or undeclared tool name (payload omitted)")
	}
	// No declared tool prefix matched: allow clean, unambiguous undeclared
	// identifiers so the runtime can reply with a normal tool-not-found error.
	if current == "" {
		return delta, nil
	}
	if strings.HasPrefix(delta, current) {
		return delta, nil
	}
	if combined := current + delta; isValidToolNameIdentifier(combined) {
		return combined, nil
	}
	return "", fmt.Errorf("OpenAI Chat provider returned a malformed, ambiguous or undeclared tool name (payload omitted)")
}

func chatValidateToolName(name string, declared map[string]struct{}) error {
	if !isValidToolNameIdentifier(name) {
		return fmt.Errorf("OpenAI Chat provider returned a malformed or undeclared tool name (payload omitted)")
	}
	if isTruncatedDeclaredToolPrefix(name, declared) {
		return fmt.Errorf("OpenAI Chat provider returned a malformed or undeclared tool name (payload omitted)")
	}
	return nil
}

// emitTools flushes accumulated calls in index order. With a request-bound
// catalog, every name must be a complete declaration before any call is emitted.
func (s *chatCompletionsStreamState) emitTools() error {
	type indexedCall struct {
		key  string
		call *chatToolCall
	}
	ordered := make([]indexedCall, 0, len(s.tools))
	for key, call := range s.tools {
		if call != nil {
			ordered = append(ordered, indexedCall{key: key, call: call})
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].call.index != ordered[j].call.index {
			return ordered[i].call.index < ordered[j].call.index
		}
		if ordered[i].call.order != ordered[j].call.order {
			return ordered[i].call.order < ordered[j].call.order
		}
		return ordered[i].key < ordered[j].key
	})
	truncated := s.assembler.isTruncatedStop()
	if !truncated {
		// Validate the whole batch before exposing even its first function call.
		for _, entry := range ordered {
			if err := chatValidateToolName(entry.call.name, s.assembler.request.declaredToolNames); err != nil {
				return err
			}
		}
	}
	for _, entry := range ordered {
		call := entry.call
		if call == nil || call.emitted {
			continue
		}
		call.emitted = true
		id := call.id
		if strings.TrimSpace(id) == "" {
			id = "call_" + strings.ReplaceAll(uuidString(), "-", "")
		}
		name := call.name
		if strings.TrimSpace(name) == "" {
			if truncated {
				continue
			}
			name = fmt.Sprintf("tool_%d", call.index)
		}
		arguments := call.arguments.String()
		if strings.TrimSpace(arguments) == "" {
			arguments = "{}"
		}
		if truncated {
			if err := chatValidateToolName(name, s.assembler.request.declaredToolNames); err != nil {
				continue
			}
			if _, _, _, err := s.assembler.validateToolUse(name, arguments); err != nil {
				continue
			}
		}
		if err := s.assembler.addToolUse(id, name, arguments); err != nil {
			return err
		}
	}
	return nil
}

// processChatCompletionsNonStream converts a complete OpenAI Chat Completions
// JSON body into an OpenAI Responses response via the shared assembler.
func processChatCompletionsNonStream(body []byte, assembler *responseAssembler) error {
	if envErr := detectJSONErrorEnvelope(body, "openai_chat"); envErr != nil {
		return envErr
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return fmt.Errorf("decode OpenAI Chat Completions response: %w", err)
	}
	choices := sliceValue(payload["choices"])
	if len(choices) == 0 {
		if strings.EqualFold(stringValue(payload["object"]), "response") {
			return fmt.Errorf("OpenAI Chat Completions response has no choices (upstream returned an OpenAI Responses object; verify provider protocol)")
		}
		return fmt.Errorf("OpenAI Chat Completions response has no choices")
	}
	choice := mapValue(choices[0])
	message := mapValue(choice["message"])
	if message == nil {
		message = mapValue(choice["delta"])
	}
	finish := stringValue(choice["finish_reason"])
	finishStop := ""
	if finish != "" {
		finishStop = chatStopReason(finish)
	}
	truncated := finishStop == stopMaxTokens || finishStop == stopContentFilter
	rawCalls := sliceValue(message["tool_calls"])
	if !truncated {
		// Validate the whole tool batch before emitting any content or SSE headers.
		for _, rawCall := range rawCalls {
			call := mapValue(rawCall)
			function := mapValue(call["function"])
			if err := chatValidateToolName(stringValue(function["name"]), assembler.request.declaredToolNames); err != nil {
				return err
			}
		}
	}
	// reasoning_content precedes content, matching Responses item order.
	if reasoning := chatExtractReasoningText(message); reasoning != "" {
		assembler.nativeReasoning = true
		if err := assembler.addThinking(reasoning); err != nil {
			return err
		}
	}
	if err := chatAddContent(assembler, message["content"]); err != nil {
		return err
	}
	for _, rawAnn := range sliceValue(message["annotations"]) {
		if ann := mapValue(rawAnn); ann != nil {
			if err := assembler.addAnnotation(ann); err != nil {
				return err
			}
		}
	}
	if refusal := stringValue(message["refusal"]); refusal != "" {
		if assembler.stopReason == "" {
			assembler.stopReason = stopRefusal
		}
		if err := assembler.addRefusal(refusal); err != nil {
			return err
		}
	}
	if finish != "" {
		if finish != "stop" || assembler.stopReason != stopRefusal {
			assembler.stopReason = finishStop
		}
	}
	truncated = assembler.isTruncatedStop()
	for index, rawCall := range rawCalls {
		call := mapValue(rawCall)
		function := mapValue(call["function"])
		name := stringValue(function["name"])
		if strings.TrimSpace(name) == "" {
			if truncated {
				continue
			}
			name = fmt.Sprintf("tool_%d", index)
		}
		id := stringValue(call["id"])
		if strings.TrimSpace(id) == "" {
			id = "call_" + strings.ReplaceAll(uuidString(), "-", "")
		}
		arguments := stringValue(function["arguments"])
		if strings.TrimSpace(arguments) == "" {
			arguments = "{}"
		}
		if truncated {
			if err := chatValidateToolName(name, assembler.request.declaredToolNames); err != nil {
				continue
			}
			if _, _, _, err := assembler.validateToolUse(name, arguments); err != nil {
				continue
			}
		}
		if err := assembler.addToolUse(id, name, arguments); err != nil {
			return err
		}
	}
	chatApplyUsage(assembler, mapValue(payload["usage"]))
	return assembler.finish()
}

// chatAddContent feeds an OpenAI assistant content field, which is a plain
// string for text-only responses or an array of text/refusal parts for
// structured ones.
func chatAddContent(assembler *responseAssembler, content any) error {
	switch typed := content.(type) {
	case string:
		if typed != "" {
			return assembler.addAssistantContent(typed)
		}
	case []any:
		for _, part := range typed {
			block := mapValue(part)
			if block == nil {
				continue
			}
			if refusal := stringValue(block["refusal"]); refusal != "" {
				if assembler.stopReason == "" {
					assembler.stopReason = stopRefusal
				}
				if err := assembler.addRefusal(refusal); err != nil {
					return err
				}
				continue
			}
			if text := stringValue(block["text"]); text != "" {
				if err := assembler.addAssistantContent(text); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// chatApplyUsage records the OpenAI usage object onto the assembler, mapping
// prompt_tokens/completion_tokens, cached/written prompt tokens, and reasoning
// tokens to the assembler's usage fields.
func chatApplyUsage(assembler *responseAssembler, usage map[string]any) {
	if usage == nil {
		return
	}
	in := intValue(usage["prompt_tokens"])
	if value, ok := usage["completion_tokens"]; ok && value != nil {
		assembler.outputUsageKnown = true
		assembler.outputTokens = intValue(value)
	}
	cacheRead := 0
	cacheWrite := 0
	if details := mapValue(usage["prompt_tokens_details"]); details != nil {
		cacheRead = intValue(details["cached_tokens"])
		cacheWrite = intValue(details["cache_write_tokens"])
		if cacheWrite == 0 {
			cacheWrite = intValue(details["cache_creation_input_tokens"])
		}
	}
	if cacheRead == 0 {
		for _, key := range []string{"cached_tokens", "prompt_cache_hit_tokens", "cache_read_input_tokens"} {
			if v := intValue(usage[key]); v > 0 {
				cacheRead = v
				break
			}
		}
	}
	if cacheWrite == 0 {
		for _, key := range []string{"cache_write_tokens", "cache_creation_input_tokens"} {
			if v := intValue(usage[key]); v > 0 {
				cacheWrite = v
				break
			}
		}
	}
	assembler.cacheReadTokens = cacheRead
	assembler.cacheWriteTokens = cacheWrite
	if details := mapValue(usage["completion_tokens_details"]); details != nil {
		if reasoning := intValue(details["reasoning_tokens"]); reasoning > 0 {
			assembler.reasoningTokens = reasoning
		}
	}
	// OpenAI prompt_tokens already includes cached/written tokens; report only
	// fresh input in contextTokens (see codex_responses_stream).
	if value, ok := usage["prompt_tokens"]; ok && value != nil {
		assembler.inputUsageKnown = true
		assembler.contextTokens = max(0, in-assembler.cacheReadTokens-assembler.cacheWriteTokens)
	}
}

// chatStopReason maps an OpenAI finish_reason onto the assembler stop_reason.
func chatStopReason(reason string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "length":
		return stopMaxTokens
	case "tool_calls", "function_call":
		return stopToolUse
	case "content_filter":
		return stopContentFilter
	default:
		return stopEndTurn
	}
}
