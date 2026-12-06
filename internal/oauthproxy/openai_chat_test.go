package oauthproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConvertResponsesToChatCompletionsToolRoundTrip(t *testing.T) {
	raw := []byte(`{
		"model":"gpt-test[1m]","max_output_tokens":100,"stream":true,
		"reasoning":{"effort":"high","summary":"auto"},
		"instructions":"be concise",
		"tools":[{"type":"function","name":"lookup","description":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}],
		"input":[
			{"role":"user","content":"find it"},
			{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"x\"}"},
			{"type":"function_call_output","call_id":"call_1","output":"done"}
		]
	}`)
	converted, err := convertResponsesToChatCompletions(raw)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(converted.body, &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "gpt-test" || body["stream"] != true {
		t.Fatalf("wire body flags = %+v", body)
	}
	if body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %v", body["reasoning_effort"])
	}
	streamOptions, _ := body["stream_options"].(map[string]any)
	if streamOptions["include_usage"] != true {
		t.Fatalf("stream_options = %v", body["stream_options"])
	}
	messages := body["messages"].([]any)
	if len(messages) != 4 {
		t.Fatalf("message count = %d, want 4 (system+user+assistant+tool)", len(messages))
	}
	system := messages[0].(map[string]any)
	if system["role"] != "system" {
		t.Fatalf("first message = %+v, want system", system)
	}
	assistant := messages[2].(map[string]any)
	toolCalls, _ := assistant["tool_calls"].([]any)
	if len(toolCalls) != 1 {
		t.Fatalf("assistant tool_calls = %+v", assistant)
	}
	function := toolCalls[0].(map[string]any)["function"].(map[string]any)
	if function["name"] != "lookup" || function["arguments"] != `{"q":"x"}` {
		t.Fatalf("function = %+v", function)
	}
	toolMsg := messages[3].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "call_1" || toolMsg["content"] != "done" {
		t.Fatalf("tool message = %+v", toolMsg)
	}
}

func TestConvertResponsesToChatCompletionsReasoningEffort(t *testing.T) {
	for _, effort := range []string{"", "low", "medium", "high", "xhigh"} {
		payload := map[string]any{
			"model": "gpt-test", "max_output_tokens": 32,
			"input": []map[string]any{{"role": "user", "content": "hi"}},
		}
		if effort != "" {
			payload["reasoning"] = map[string]any{"effort": effort}
		}
		raw, _ := json.Marshal(payload)
		converted, err := convertResponsesToChatCompletions(raw)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(converted.body, &body); err != nil {
			t.Fatal(err)
		}
		got, _ := body["reasoning_effort"].(string)
		if got != effort {
			t.Fatalf("effort=%q reasoning_effort=%q", effort, got)
		}
	}
}

func TestProcessChatCompletionsStream(t *testing.T) {
	request := &adapterRequest{clientModel: "gpt-test", thinkingEnabled: true}
	assembler := newResponseAssembler(request, nil)
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"role":"assistant","content":""},"index":0,"finish_reason":null}]}`,
		`data: {"choices":[{"delta":{"reasoning_content":"thinking..."},"index":0,"finish_reason":null}]}`,
		`data: {"choices":[{"delta":{"content":"answer"},"index":0,"finish_reason":null}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"x\"}"}}]},"index":0,"finish_reason":null}]}`,
		`data: {"choices":[{"delta":{},"index":0,"finish_reason":"tool_calls"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":3}}}`,
		`data: [DONE]`,
	}, "\n\n") + "\n\n"
	if err := processChatCompletionsStream(strings.NewReader(sse), assembler); err != nil {
		t.Fatal(err)
	}
	blocks := assembler.contentBlocks()
	var thinking, text, toolName string
	var toolArgs string
	for _, block := range blocks {
		switch block.Type {
		case "thinking":
			thinking = block.Thinking
		case "text":
			text = block.Text
		case "tool_use":
			toolName = block.Name
			toolArgs = string(block.Arguments)
		}
	}
	if thinking != "thinking..." || text != "answer" {
		t.Fatalf("thinking=%q text=%q", thinking, text)
	}
	if toolName != "lookup" || toolArgs != `{"q":"x"}` {
		t.Fatalf("tool name=%q args=%s", toolName, toolArgs)
	}
	response := assembler.response()
	if response["status"] != "completed" {
		t.Fatalf("status=%v", response["status"])
	}
	inTokens, outTokens := assembler.tokenTotals()
	if inTokens != 6 || outTokens != 4 || assembler.cacheReadTokens != 3 {
		t.Fatalf("tokens=%d/%d cache=%d", inTokens, outTokens, assembler.cacheReadTokens)
	}
}

func TestOpenAIChatEndToEndStreaming(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/chat/completions" {
			http.NotFound(writer, request)
			return
		}
		calls.Add(1)
		if request.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("authorization = %q", request.Header.Get("Authorization"))
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(writer, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"\"},\"index\":0,\"finish_reason\":null}]}\n\n")
		_, _ = fmt.Fprint(writer, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"},\"index\":0,\"finish_reason\":null}]}\n\n")
		_, _ = fmt.Fprint(writer, "data: {\"choices\":[{\"delta\":{},\"index\":0,\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = fmt.Fprint(writer, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1}}\n\n")
		_, _ = fmt.Fprint(writer, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	runtime, err := StartOpenAIChatAPI(context.Background(), upstream.URL+"/v1", "key", "gpt-test")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Stop()
	body := postClaudeMessage(t, context.Background(), runtime, "gpt-test")
	for _, want := range []string{"response.created", "response.output_text.delta", "hello", "response.completed"} {
		if !strings.Contains(body, want) {
			t.Fatalf("response missing %q: %s", want, body)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls=%d", calls.Load())
	}
}

func TestOpenAIChatEndToEndNonStreaming(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"id":"chatcmpl_1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"non-stream"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	runtime, err := StartOpenAIChatAPI(context.Background(), upstream.URL+"/v1", "key", "gpt-test")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Stop()
	payload := strings.NewReader(`{"model":"gpt-test","max_output_tokens":32,"stream":false,"input":[{"role":"user","content":"hi"}]}`)
	request, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, runtime.Endpoint()+"/responses", payload)
	request.Header.Set("Authorization", "Bearer "+runtime.APIKey())
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "non-stream") {
		t.Fatalf("status=%d body=%s", response.StatusCode, body)
	}
}

func TestOpenAIChatErrorMapping(t *testing.T) {
	previous := upstreamFastRetryBackoff
	upstreamFastRetryBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { upstreamFastRetryBackoff = previous })

	var attempts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		writer.Header().Set("Retry-After", "30")
		writer.Header().Set("X-Request-Id", "req-1")
		writer.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(writer, `{"error":{"message":"rate limited"}}`)
	}))
	defer upstream.Close()
	runtime, err := StartOpenAIChatAPI(context.Background(), upstream.URL+"/v1", "key", "gpt-test")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Stop()
	payload := strings.NewReader(`{"model":"gpt-test","max_output_tokens":32,"stream":true,"input":[{"role":"user","content":"hi"}]}`)
	request, _ := http.NewRequest(http.MethodPost, runtime.Endpoint()+"/responses", payload)
	request.Header.Set("Authorization", "Bearer "+runtime.APIKey())
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%s", response.StatusCode, body)
	}
	if response.Header.Get("Retry-After") != "30" || response.Header.Get("X-Request-Id") != "req-1" {
		t.Fatalf("forwarded headers = %+v", response.Header)
	}
	if !strings.Contains(string(body), `"type":"rate_limit_error"`) {
		t.Fatalf("error body = %s", body)
	}
	if attempts.Load() != 1 {
		t.Fatalf("upstream attempts = %d, want 1 when upstream requests a wait", attempts.Load())
	}
}

func TestOpenAIChatStreamingHandlesNonStreamJSONResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/chat/completions" {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(writer, `{
			"id":"chatcmpl_nonstream",
			"object":"chat.completion",
			"choices":[{
				"index":0,
				"message":{
					"role":"assistant",
					"reasoning_content":"plan first",
					"content":"hello from json",
					"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"go\"}"}}]
				},
				"finish_reason":"tool_calls"
			}],
			"usage":{"prompt_tokens":12,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":2}}
		}`)
	}))
	defer upstream.Close()

	runtime, err := StartOpenAIChatAPI(context.Background(), upstream.URL+"/v1", "key", "gpt-test")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Stop()

	payload := `{
		"model":"gpt-test",
		"stream":true,
		"tools":[{"type":"function","name":"lookup","description":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}],
		"input":[{"role":"user","content":"hi"}]
	}`
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, runtime.Endpoint()+"/responses", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+runtime.APIKey())
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(resp.Body)
	body := string(bodyBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type = %q, want text/event-stream", ct)
	}
	for _, want := range []string{
		"response.created",
		"response.reasoning_summary_text.delta",
		"plan first",
		"response.output_text.delta",
		"hello from json",
		"response.function_call_arguments.done",
		"lookup",
		"response.completed",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("stream response missing %q: %s", want, body)
		}
	}
	totals, ok := runtime.Usage().Snapshot()
	if !ok || len(totals) == 0 || totals[0].InputTokens != 10 || totals[0].CacheReadTokens != 2 || totals[0].OutputTokens != 7 {
		t.Fatalf("usage snapshot = %+v (ok=%v)", totals, ok)
	}
}

func TestOpenAIChatStreamingHandlesNDJSONChunks(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(writer, "{\"choices\":[{\"delta\":{\"content\":\"hi \"}}]}\n")
		_, _ = io.WriteString(writer, "{\"choices\":[{\"delta\":{\"content\":\"there\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n")
	}))
	defer upstream.Close()

	runtime, err := StartOpenAIChatAPI(context.Background(), upstream.URL+"/v1", "key", "gpt-test")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Stop()

	body := postClaudeMessage(t, context.Background(), runtime, "gpt-test")
	for _, want := range []string{"response.created", "hi ", "there", "response.completed"} {
		if !strings.Contains(body, want) {
			t.Fatalf("ndjson stream missing %q: %s", want, body)
		}
	}
}

func TestOpenAIChatStreamingHandlesSSEMessagePayloadWithJSONContentType(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\"wrapped message\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()

	runtime, err := StartOpenAIChatAPI(context.Background(), upstream.URL+"/v1", "key", "gpt-test")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Stop()

	body := postClaudeMessage(t, context.Background(), runtime, "gpt-test")
	for _, want := range []string{"response.created", "wrapped message", "response.completed"} {
		if !strings.Contains(body, want) {
			t.Fatalf("sse message payload missing %q: %s", want, body)
		}
	}
}

func TestOpenAIChatHTTP200JSONErrorEnvelopes(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		wantStatus  int
		wantCode    string
		wantSnippet string
	}{
		{
			name:        "fastapi detail error",
			body:        `{"detail":"Model not supported on /codex/chat/completions"}`,
			wantStatus:  http.StatusBadGateway,
			wantCode:    "server_error",
			wantSnippet: "Model not supported",
		},
		{
			name:        "success false insufficient balance",
			body:        `{"success":false,"message":"insufficient balance"}`,
			wantStatus:  http.StatusTooManyRequests,
			wantCode:    "insufficient_quota",
			wantSnippet: "insufficient balance",
		},
		{
			name:        "numeric 401 code",
			body:        `{"code":401,"msg":"invalid token"}`,
			wantStatus:  http.StatusUnauthorized,
			wantSnippet: "invalid token",
		},
		{
			name:        "numeric 429 status",
			body:        `{"status":429,"message":"rate limit exceeded"}`,
			wantStatus:  http.StatusTooManyRequests,
			wantCode:    "rate_limit_exceeded",
			wantSnippet: "rate limit exceeded",
		},
		{
			name:        "boolean error true with context length",
			body:        `{"error":true,"message":"context_length_exceeded: too many tokens"}`,
			wantStatus:  http.StatusBadRequest,
			wantCode:    "context_length_exceeded",
			wantSnippet: "context_length_exceeded",
		},
		{
			name:        "code 400 with detail",
			body:        `{"code":400,"detail":"bad parameter"}`,
			wantStatus:  http.StatusBadRequest,
			wantSnippet: "bad parameter",
		},
		{
			name:        "code 0 with msg and null data",
			body:        `{"code":0,"msg":"gateway chat route disabled","data":null}`,
			wantStatus:  http.StatusBadGateway,
			wantCode:    "server_error",
			wantSnippet: "gateway chat route disabled",
		},
		{
			name:        "bare message without choices or data",
			body:        `{"message":"Route not found"}`,
			wantStatus:  http.StatusBadGateway,
			wantCode:    "server_error",
			wantSnippet: "Route not found",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()

			svc := &chatCompletionsService{
				apiKey:     "local-key",
				endpoint:   upstream.URL,
				authorizer: &chatStaticAuthorizer{token: "up-key"},
				client:     upstream.Client(),
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-test","stream":true,"input":"hi"}`))
			req.Header.Set("Authorization", "Bearer local-key")
			rec := httptest.NewRecorder()
			svc.handleResponses(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if strings.Contains(rec.Header().Get("Content-Type"), "event-stream") {
				t.Fatalf("leaked SSE content-type on pre-stream failure: %v", rec.Header())
			}
			if !strings.Contains(rec.Body.String(), tc.wantSnippet) {
				t.Fatalf("error body missing %q: %s", tc.wantSnippet, rec.Body.String())
			}
			if tc.wantCode != "" && !strings.Contains(rec.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("error body missing code %q: %s", tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestOpenAIChatStreamingNonStreamToolValidationPreStreamGate(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"should not leak","tool_calls":[{"id":"call_1","type":"function","function":{"name":"undeclared_tool","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
	}))
	defer upstream.Close()

	svc := &chatCompletionsService{
		apiKey:     "local-key",
		endpoint:   upstream.URL,
		authorizer: &chatStaticAuthorizer{token: "up-key"},
		client:     upstream.Client(),
	}
	reqBody := `{"model":"gpt-test","stream":true,"tools":[{"type":"function","name":"allowed_tool","parameters":{"type":"object"}}],"input":"hi"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer local-key")
	rec := httptest.NewRecorder()
	svc.handleResponses(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Header().Get("Content-Type"), "event-stream") || strings.Contains(rec.Body.String(), "should not leak") {
		t.Fatalf("pre-stream gate leaked content/SSE: ct=%q body=%s", rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestOpenAIChatStreamingProtocolMismatchAndDebugDiagnostics(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "chat-debug.log")
	if err := SetLogLevel(LogLevelDebug, logPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetLogLevel(LogLevelOff, "") })

	t.Run("non-stream Responses object on openai-chat", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, `{"id":"resp_1","object":"response","status":"completed","output":[]}`)
		}))
		defer upstream.Close()

		svc := &chatCompletionsService{
			apiKey:     "local-key",
			endpoint:   upstream.URL,
			authorizer: &chatStaticAuthorizer{token: "up-key"},
			client:     upstream.Client(),
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-test","stream":true,"input":"hi"}`))
		req.Header.Set("Authorization", "Bearer local-key")
		rec := httptest.NewRecorder()
		svc.handleResponses(rec, req)

		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "Responses object") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("SSE Responses events on openai-chat", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n")
		}))
		defer upstream.Close()

		svc := &chatCompletionsService{
			apiKey:     "local-key",
			endpoint:   upstream.URL,
			authorizer: &chatStaticAuthorizer{token: "up-key"},
			client:     upstream.Client(),
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-test","stream":true,"input":"hi"}`))
		req.Header.Set("Authorization", "Bearer local-key")
		rec := httptest.NewRecorder()
		svc.handleResponses(rec, req)

		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "Responses API events") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("non-SSE HTML body wraps ErrUnexpectedEOF", func(t *testing.T) {
		a := newResponseAssembler(&adapterRequest{clientModel: "gpt-test"}, nil)
		err := processChatCompletionsStream(strings.NewReader("<html>502 Bad Gateway</html>"), a)
		if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "non-SSE") {
			t.Fatalf("err = %v, want non-SSE wrapping ErrUnexpectedEOF", err)
		}
	})

	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(rawLog)
	for _, want := range []string{
		"stream_conversion_failed",
		`content_type="application/json; charset=utf-8"`,
		"non_stream_json=true",
		"data_frames=1",
		"openai chat stream failure",
		`\"object\":\"response\"`,
		`\"type\":\"response.created\"`,
	} {
		if !strings.Contains(logText, want) {
			t.Fatalf("debug log missing %q:\n%s", want, logText)
		}
	}
}
