package oauthproxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/grokbuildx/gbx/internal/protocol"
	"github.com/tidwall/gjson"
)

func TestRequestXaiModelsUsesOfficialSessionContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/v1/models" {
			t.Errorf("request = %s %s", request.Method, request.URL.Path)
		}
		wantHeaders := map[string]string{
			"Authorization":            "Bearer access-test",
			"X-XAI-Token-Auth":         "xai-grok-cli",
			"x-grok-client-version":    xaiClientVersion,
			"x-grok-client-identifier": xaiClientIdentifier,
			"x-grok-client-mode":       xaiClientMode,
			"x-authenticateresponse":   "authenticate-response",
			"x-userid":                 "user-test",
			"x-email":                  "grok@example.com",
		}
		for name, want := range wantHeaders {
			if got := request.Header.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"object":"list","data":[`+
			`{"id":"grok-4.6","name":"Grok 4.6","context_window":500000,"api_backend":"responses"},`+
			`{"model":"grok-4.5","name":"Grok 4.5","context_window":500000,"api_backend":"responses"},`+
			`{"id":"legacy-chat","api_backend":"chat"}]}`)
	}))
	defer server.Close()

	models, status, err := requestXaiModels(context.Background(), server.Client(), server.URL+"/v1", codexResponsesAuthorization{
		token: "access-test", userID: "user-test", email: "grok@example.com",
	})
	if err != nil {
		t.Fatalf("requestXaiModels() error: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if got, want := xaiModelIDs(models), []string{"grok-4.6", "grok-4.5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %v, want %v", got, want)
	}
	if models[0].ContextWindow != 500_000 {
		t.Fatalf("context window = %d", models[0].ContextWindow)
	}
}

func TestXaiInferenceHeadersSelectFinalRoutedModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/responses" {
			t.Errorf("path = %q", request.URL.Path)
		}
		wantHeaders := map[string]string{
			"Authorization":         "Bearer access-test",
			"x-grok-model-override": "grok-4.6",
			"x-grok-conv-id":        "conversation-test",
			"x-grok-session-id":     "conversation-test",
			"x-grok-agent-id":       "agent-test",
			"x-userid":              "user-test",
			"x-email":               "grok@example.com",
		}
		for name, want := range wantHeaders {
			if got := request.Header.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		if strings.TrimSpace(request.Header.Get("x-grok-req-id")) == "" {
			t.Error("x-grok-req-id is empty")
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	service := newResponsesService("local", server.URL+"/v1", []runtimeModelRoute{{Name: "grok-4.6", Alias: "opus"}}, &codexStaticAuthorizer{token: "unused"}, NewUsageTracker(), true)
	service.installationID = "agent-test"
	response, err := service.callOnce(context.Background(), []byte(`{"model":"grok-4.6"}`), "conversation-test", codexResponsesAuthorization{
		token: "access-test", userID: "user-test", email: "grok@example.com",
	}, false)
	if err != nil {
		t.Fatalf("callOnce() error: %v", err)
	}
	_ = response.Body.Close()
}

func TestXaiAuthorizerCarriesAccountIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "xai-test.json")
	if err := os.WriteFile(path, []byte(`{"type":"xai","access_token":"access-test","sub":"user-test","email":"grok@example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	authorizer := &xaiOAuthAuthorizer{path: path, client: http.DefaultClient}
	auth, err := authorizer.authorize(context.Background(), false)
	if err != nil {
		t.Fatalf("authorize() error: %v", err)
	}
	if auth.userID != "user-test" || auth.email != "grok@example.com" {
		t.Fatalf("identity = user %q email %q", auth.userID, auth.email)
	}
}

func TestXaiFallbackCatalogTracksCurrentGrokBuildModels(t *testing.T) {
	if got, want := xaiModelIDs(xaiFallbackModels()), []string{"grok-4.6", "grok-4.5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("fallback models = %v, want %v", got, want)
	}
	if got := xaiModelSpec("grok-4.6[1m]", xaiFallbackModels()); got != "grok-4.6[1m],grok-4.6,grok-4.5" {
		t.Fatalf("model spec = %q", got)
	}
}

func TestXaiNormalizesCodexIncludeFieldsAndTools(t *testing.T) {
	var captured []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		captured = append(captured, string(body))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_xai_norm\",\"object\":\"response\",\"model\":\"grok-4.6\",\"status\":\"completed\",\"output\":[{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")
	}))
	defer upstream.Close()

	grokSvc := newXaiResponsesService("local-key", upstream.URL+"/v1", []runtimeModelRoute{{Name: "grok-4.6", Alias: "grok-4.6"}}, &codexStaticAuthorizer{token: "up-key"}, NewUsageTracker())
	grokSvc.client = upstream.Client()

	post := func(svc *codexResponsesService, body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local-key")
		rec := httptest.NewRecorder()
		svc.handleResponses(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	// 1. Converted path (Codex code-mode custom tool + web_search with external_web_access).
	post(grokSvc, `{
		"model":"grok-4.6",
		"stream":false,
		"include":["reasoning.encrypted_content","output.encrypted_content","message.input_image.image_url"],
		"client_metadata":{"turn_id":"turn-1"},
		"service_tier":"priority",
		"prompt_cache_retention":"24h",
		"prompt_cache_options":{"ttl":"30m"},
		"safety_identifier":"safe-1",
		"context_management":{"strategy":"auto"},
		"text":{"verbosity":"low","format":{"type":"json_object"}},
		"reasoning":{"effort":"high","context":"all_turns"},
		"tools":[
			{"type":"custom","name":"exec","description":"Run JS"},
			{"type":"web_search","external_web_access":true}
		],
		"input":[{"role":"user","content":"hi"}]
	}`)

	// 2. Passthrough path (no custom tools, e.g., compaction summary or title gen).
	post(grokSvc, `{
		"model":"grok-4.6",
		"stream":false,
		"include":["output.encrypted_content","verbose_streaming"],
		"client_metadata":{"turn_id":"turn-2"},
		"service_tier":"fast",
		"prompt_cache_retention":"24h",
		"prompt_cache_options":{"ttl":"30m"},
		"safety_identifier":"safe-2",
		"context_management":{"strategy":"auto"},
		"text":{"verbosity":"low"},
		"reasoning":{"effort":"high","context":"all_turns"},
		"input":[{"role":"user","content":"summarize"}]
	}`)

	// 3. Plain function tool + Codex web_search with external_web_access flattens and drops web_search.
	post(grokSvc, `{
		"model":"grok-4.6",
		"stream":false,
		"include":["output.encrypted_content"],
		"tools":[
			{"type":"function","name":"read_file","parameters":{"type":"object","properties":{}}},
			{"type":"web_search","external_web_access":true}
		],
		"input":[{"role":"user","content":"read"}]
	}`)

	// 4. Native Grok Build xAI web_search (no OpenAI-only fields) stays on passthrough.
	post(grokSvc, `{
		"model":"grok-4.6",
		"stream":false,
		"tools":[{"type":"web_search","filters":{"allowed_domains":["x.ai"]}}],
		"input":[{"role":"user","content":"search"}]
	}`)

	// 5. xAI API-key backend preserves valid xAI service_tier="priority" while stripping OpenAI-only tiers & includes.
	xaiAPISvc := newCodexResponsesService("local-key", upstream.URL+"/v1", []runtimeModelRoute{{Name: "grok-4.6", Alias: "grok-4.6"}}, &codexStaticAuthorizer{token: "up-key"}, NewUsageTracker())
	xaiAPISvc.modelsDevProvider = "xai"
	xaiAPISvc.flattenTools = true
	xaiAPISvc.client = upstream.Client()
	post(xaiAPISvc, `{
		"model":"grok-4.6",
		"stream":false,
		"include":["reasoning.encrypted_content","output.encrypted_content"],
		"service_tier":"priority",
		"input":[{"role":"user","content":"api priority"}]
	}`)
	post(xaiAPISvc, `{
		"model":"grok-4.6",
		"stream":false,
		"include":["output.encrypted_content"],
		"service_tier":"scale",
		"input":[{"role":"user","content":"api scale"}]
	}`)

	if len(captured) != 6 {
		t.Fatalf("captured %d requests, want 6", len(captured))
	}

	// Verify 1 (converted Grok OAuth)
	c1 := gjson.Parse(captured[0])
	var inc1 []string
	_ = json.Unmarshal([]byte(c1.Get("include").Raw), &inc1)
	if !reflect.DeepEqual(inc1, []string{"reasoning.encrypted_content"}) {
		t.Fatalf("converted xAI include = %v, want [reasoning.encrypted_content]", inc1)
	}
	for _, forbidden := range []string{"client_metadata", "service_tier", "prompt_cache_retention", "prompt_cache_options", "safety_identifier", "context_management", "text.verbosity", "reasoning.context"} {
		if c1.Get(forbidden).Exists() {
			t.Fatalf("converted xAI payload leaked %s: %s", forbidden, captured[0])
		}
	}
	if c1.Get("text.format.type").String() != "json_object" || c1.Get("reasoning.effort").String() != "high" {
		t.Fatalf("converted xAI lost supported text.format or reasoning.effort: %s", captured[0])
	}
	if strings.Contains(captured[0], "external_web_access") {
		t.Fatalf("converted xAI leaked OpenAI web_search: %s", captured[0])
	}

	// Verify 2 (passthrough Grok OAuth)
	c2 := gjson.Parse(captured[1])
	var inc2 []string
	_ = json.Unmarshal([]byte(c2.Get("include").Raw), &inc2)
	if !reflect.DeepEqual(inc2, []string{"verbose_streaming", "reasoning.encrypted_content"}) {
		t.Fatalf("passthrough xAI include = %v, want [verbose_streaming reasoning.encrypted_content]", inc2)
	}
	for _, forbidden := range []string{"client_metadata", "service_tier", "prompt_cache_retention", "prompt_cache_options", "safety_identifier", "context_management", "text", "reasoning.context"} {
		if c2.Get(forbidden).Exists() {
			t.Fatalf("passthrough xAI payload leaked %s: %s", forbidden, captured[1])
		}
	}

	// Verify 3 (function + OpenAI web_search flattened)
	c3 := gjson.Parse(captured[2])
	if strings.Contains(captured[2], "external_web_access") || len(c3.Get("tools").Array()) != 1 || c3.Get("tools.0.name").String() != "read_file" {
		t.Fatalf("expected Codex web_search to be dropped while keeping read_file: %s", captured[2])
	}

	// Verify 4 (native Grok Build web_search preserved)
	c4 := gjson.Parse(captured[3])
	if c4.Get("tools.0.type").String() != "web_search" || c4.Get("tools.0.filters.allowed_domains.0").String() != "x.ai" {
		t.Fatalf("native xAI web_search was modified: %s", captured[3])
	}

	// Verify 5 & 6 (xAI API-key service_tier)
	c5 := gjson.Parse(captured[4])
	if c5.Get("service_tier").String() != "priority" || strings.Contains(c5.Get("include").Raw, "output.encrypted_content") {
		t.Fatalf("xAI API-key priority/include mismatch: %s", captured[4])
	}
	c6 := gjson.Parse(captured[5])
	if c6.Get("service_tier").Exists() || strings.Contains(c6.Get("include").Raw, "output.encrypted_content") {
		t.Fatalf("xAI API-key should strip scale tier and output.encrypted_content: %s", captured[5])
	}
}

func TestResponsesFallbackStripsRejectedIncludeAndOptionalFields(t *testing.T) {
	t.Run("exact xAI output.encrypted_content rejection keeps reasoning.encrypted_content", func(t *testing.T) {
		var captured []string
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			captured = append(captured, string(b))
			if calls.Add(1) == 1 && strings.Contains(gjson.GetBytes(b, "include").Raw, "output.encrypted_content") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"code":"400","error":"Argument not supported: \"output.encrypted_content\" in \"include\" field"}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")
		}))
		defer upstream.Close()

		svc := newCodexResponsesService("local-key", upstream.URL+"/v1", []runtimeModelRoute{{Name: "custom-model", Alias: "custom-model"}}, &codexStaticAuthorizer{token: "up-key"}, NewUsageTracker())
		svc.client = upstream.Client()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
			"model":"custom-model",
			"stream":false,
			"include":["reasoning.encrypted_content","output.encrypted_content"],
			"input":[{"role":"user","content":"hi"}]
		}`))
		req.Header.Set("Authorization", "Bearer local-key")
		rec := httptest.NewRecorder()
		svc.handleResponses(rec, req)
		if rec.Code != http.StatusOK || len(captured) != 2 {
			t.Fatalf("status=%d calls=%d body=%s", rec.Code, len(captured), rec.Body.String())
		}
		var retriedInclude []string
		_ = json.Unmarshal([]byte(gjson.Get(captured[1], "include").Raw), &retriedInclude)
		if !reflect.DeepEqual(retriedInclude, []string{"reasoning.encrypted_content"}) {
			t.Fatalf("retried include = %v, want [reasoning.encrypted_content]", retriedInclude)
		}
	})

	t.Run("error listing supported include narrows first then drops include if still rejected", func(t *testing.T) {
		var captured []string
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			captured = append(captured, string(b))
			inc := gjson.GetBytes(b, "include")
			if inc.Exists() {
				if strings.Contains(inc.Raw, "output.encrypted_content") {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":{"message":"Invalid value: 'output.encrypted_content'. Supported values are: 'reasoning.encrypted_content'","param":"include"}}`)
					return
				}
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"code":"400","error":"Argument not supported: \"reasoning.encrypted_content\" in \"include\" field"}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r2\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")
		}))
		defer upstream.Close()

		svc := newCodexResponsesService("local-key", upstream.URL+"/v1", []runtimeModelRoute{{Name: "custom-model", Alias: "custom-model"}}, &codexStaticAuthorizer{token: "up-key"}, NewUsageTracker())
		svc.client = upstream.Client()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
			"model":"custom-model",
			"stream":false,
			"include":["reasoning.encrypted_content","output.encrypted_content"],
			"input":[{"role":"user","content":"hi"}]
		}`))
		req.Header.Set("Authorization", "Bearer local-key")
		rec := httptest.NewRecorder()
		svc.handleResponses(rec, req)
		if rec.Code != http.StatusOK || len(captured) != 3 {
			t.Fatalf("status=%d calls=%d body=%s", rec.Code, len(captured), rec.Body.String())
		}
		var step2Include []string
		_ = json.Unmarshal([]byte(gjson.Get(captured[1], "include").Raw), &step2Include)
		if !reflect.DeepEqual(step2Include, []string{"reasoning.encrypted_content"}) {
			t.Fatalf("step 2 include = %v, want [reasoning.encrypted_content]", step2Include)
		}
		if gjson.Get(captured[2], "include").Exists() {
			t.Fatalf("step 3 should omit include after reasoning.encrypted_content rejection: %s", captured[2])
		}
	})

	t.Run("strips rejected optional Responses fields sequentially", func(t *testing.T) {
		var captured []string
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			captured = append(captured, string(b))
			if gjson.GetBytes(b, "prompt_cache_retention").Exists() {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"code":"400","error":"Argument not supported: \"prompt_cache_retention\""}`)
				return
			}
			if gjson.GetBytes(b, "text.verbosity").Exists() {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"code":"400","error":"Unsupported parameter: text.verbosity"}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r3\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")
		}))
		defer upstream.Close()

		svc := newCodexResponsesService("local-key", upstream.URL+"/v1", []runtimeModelRoute{{Name: "custom-model", Alias: "custom-model"}}, &codexStaticAuthorizer{token: "up-key"}, NewUsageTracker())
		svc.client = upstream.Client()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
			"model":"custom-model",
			"stream":false,
			"prompt_cache_retention":"24h",
			"text":{"verbosity":"low"},
			"input":[{"role":"user","content":"hi"}]
		}`))
		req.Header.Set("Authorization", "Bearer local-key")
		rec := httptest.NewRecorder()
		svc.handleResponses(rec, req)
		if rec.Code != http.StatusOK || len(captured) != 3 {
			t.Fatalf("status=%d calls=%d body=%s", rec.Code, len(captured), rec.Body.String())
		}
		if gjson.Get(captured[2], "prompt_cache_retention").Exists() || gjson.Get(captured[2], "text").Exists() {
			t.Fatalf("optional rejected fields remained in final attempt: %s", captured[2])
		}
	})
}

func TestParseXaiModelsSortsDescendingReasoningEffortsAscending(t *testing.T) {
	body := []byte(`{"data":[{
		"id":"grok-4.7",
		"name":"Grok 4.7",
		"api_backend":"responses",
		"context_window":500000,
		"supports_reasoning_effort":true,
		"reasoning_efforts":[
			{"value":"xhigh","label":"Extra High Effort"},
			{"value":"high","label":"High Effort","default":true},
			{"value":"medium","label":"Medium Effort"},
			{"value":"low","label":"Low Effort"}
		]
	}]}`)
	models, err := parseXaiModels(body)
	if err != nil || len(models) != 1 {
		t.Fatalf("parseXaiModels = %+v, %v", models, err)
	}
	want := []string{"low", "medium", "high", "xhigh"}
	if len(models[0].ReasoningLevels) != len(want) || models[0].DefaultReasoningLevel != "high" {
		t.Fatalf("unexpected reasoning metadata: %+v", models[0])
	}
	for i, w := range want {
		if models[0].ReasoningLevels[i].Effort != w {
			t.Fatalf("ReasoningLevels[%d] = %q, want %q (%+v)", i, models[0].ReasoningLevels[i].Effort, w, models[0].ReasoningLevels)
		}
	}

	entry := map[string]any{"id": "grok-4.7"}
	applyModelEntryReasoning(entry, models[0].ReasoningLevels, models[0].DefaultReasoningLevel, true)
	codexLevels, _ := entry["supported_reasoning_levels"].([]protocol.ReasoningLevel)
	if len(codexLevels) != 4 || codexLevels[0].Effort != "low" || codexLevels[3].Effort != "xhigh" {
		t.Fatalf("supported_reasoning_levels = %+v, want ascending low..xhigh", codexLevels)
	}
}
