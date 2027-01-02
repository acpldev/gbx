package oauthproxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoginQoderUsesDirectBrowserOAuth(t *testing.T) {
	var loginQuery, pollQuery string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/v1/deviceToken/poll":
			pollQuery = request.URL.RawQuery
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"token": "qoder-access", "refresh_token": "qoder-refresh", "user_id": "user-42", "expires_in": 3600,
			})
		case "/api/v1/userinfo":
			if request.Header.Get("Authorization") != "Bearer qoder-access" {
				t.Fatalf("userinfo authorization = %q", request.Header.Get("Authorization"))
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{"email": "qoder@example.com", "name": "Qoder User"})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	originalLogin, originalOpenAPI := qoderLoginBaseURL, qoderOpenAPIBaseURL
	originalInterval, originalOpener := qoderPollInterval, qoderBrowserOpener
	qoderLoginBaseURL = server.URL + "/device/selectAccounts"
	qoderOpenAPIBaseURL = server.URL
	qoderPollInterval = time.Millisecond
	qoderBrowserOpener = func(target string) error {
		parsed := strings.SplitN(target, "?", 2)
		if len(parsed) == 2 {
			loginQuery = parsed[1]
		}
		return nil
	}
	t.Cleanup(func() {
		qoderLoginBaseURL, qoderOpenAPIBaseURL = originalLogin, originalOpenAPI
		qoderPollInterval, qoderBrowserOpener = originalInterval, originalOpener
	})

	authDir := t.TempDir()
	result, err := loginQoder(context.Background(), authDir, LoginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Provider != ProviderQoder || result.Backend != ProviderQoder {
		t.Fatalf("result = %+v", result)
	}
	if filepath.Base(result.Path) != "qoder-qoder@example.com.json" {
		t.Fatalf("credential path = %q", result.Path)
	}
	loginValues, _ := url.ParseQuery(loginQuery)
	pollValues, _ := url.ParseQuery(pollQuery)
	if loginValues.Get("nonce") == "" || loginValues.Get("nonce") != pollValues.Get("nonce") {
		t.Fatalf("nonce mismatch: login=%q poll=%q", loginValues.Get("nonce"), pollValues.Get("nonce"))
	}
	verifier := pollValues.Get("verifier")
	sum := sha256.Sum256([]byte(verifier))
	if want := base64.RawURLEncoding.EncodeToString(sum[:]); loginValues.Get("challenge") != want {
		t.Fatalf("PKCE challenge = %q, want %q", loginValues.Get("challenge"), want)
	}
	if loginValues.Get("machine_id") == "" || loginValues.Get("challenge_method") != "S256" {
		t.Fatalf("login query = %v", loginValues)
	}

	raw, err := os.ReadFile(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored["type"] != ProviderQoder || stored["access_token"] != "qoder-access" || stored["refresh_token"] != "qoder-refresh" || stored["user_id"] != "user-42" {
		t.Fatalf("stored credential = %+v", stored)
	}
	if info, err := os.Stat(result.Path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("credential permissions = %v, %v", info, err)
	}
}

func TestQoderEncodeBodyMatchesProtocol(t *testing.T) {
	for _, input := range [][]byte{nil, []byte("a"), []byte("hello"), []byte(`{"key":"value"}`), {0x00, 0xff, 0x80, 0x7f}} {
		encoded := qoderEncodeBody(input)
		decoded, err := decodeQoderBody(encoded)
		if err != nil {
			t.Fatalf("decode %q: %v", encoded, err)
		}
		if !bytes.Equal(decoded, input) {
			t.Fatalf("round trip = %x, want %x", decoded, input)
		}
		if strings.Contains(encoded, "=") {
			t.Fatalf("encoded body contains standard padding: %q", encoded)
		}
	}
}

func TestQoderEnvelopeRecognizesNestedQueueResponse(t *testing.T) {
	queue, _ := json.Marshal(map[string]any{
		"isQueued": true, "modelKey": "qmodel_38max", "queueCount": 5266,
		"queueType": "slow", "retryAfterSeconds": 30, "serviceAvailable": true, "waitTime": 15305,
	})
	inner, _ := json.Marshal(map[string]any{"code": "10605", "message": string(queue)})
	outer, _ := json.Marshal(map[string]any{"code": "403", "message": string(inner)})
	envelope, _ := json.Marshal(map[string]any{"statusCodeValue": 403, "body": string(outer)})

	_, err := qoderEnvelopeBody(envelope)
	var streamErr *qoderStreamError
	if !errors.As(err, &streamErr) || streamErr.queue == nil {
		t.Fatalf("queue error = %#v, %v", streamErr, err)
	}
	if streamErr.queue.ModelKey != "qmodel_38max" || streamErr.queue.QueueCount != 5266 || streamErr.queue.RetryAfterSeconds != 30 || !streamErr.queue.ServiceAvailable {
		t.Fatalf("queue info = %#v", streamErr.queue)
	}
	if qoderStreamErrorType(err) != "rate_limit_error" || !strings.Contains(err.Error(), "5266 requests ahead") {
		t.Fatalf("translated queue error = %q (%s)", err, qoderStreamErrorType(err))
	}
}

func TestQoderAuthHeadersUseCOSYProtocolWithoutPlaintextToken(t *testing.T) {
	body := []byte("encoded-body")
	headers, err := qoderBuildAuthHeaders(body, "https://api3.qoder.sh/algo/api/v2/model/list?Encode=1", qoderSigningCredential{
		userID: "user-1", accessToken: "secret-access", name: "User", email: "user@example.com", machineID: "machine-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"Authorization", "Cosy-Key", "Cosy-User", "Cosy-Date", "Cosy-Bodyhash", "Cosy-Bodylength", "Cosy-Sigpath", "Cosy-Machineid"} {
		if headers.Get(required) == "" {
			t.Fatalf("missing %s: %+v", required, headers)
		}
	}
	if headers.Get("Cosy-Sigpath") != "/api/v2/model/list" || headers.Get("Cosy-Bodylength") != fmt.Sprintf("%d", len(body)) {
		t.Fatalf("signature headers = %+v", headers)
	}
	for name, values := range headers {
		if strings.Contains(strings.Join(values, ""), "secret-access") {
			t.Fatalf("header %s contains plaintext token", name)
		}
	}
}

func TestQoderRuntimeRefreshesCredentialDiscoversModelsAndTranslatesMessages(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	authDir, err := ensureAuthDir()
	if err != nil {
		t.Fatal(err)
	}
	credentialPath := filepath.Join(authDir, "qoder-test.json")
	credential := map[string]any{
		"type": ProviderQoder, "access_token": "expired", "refresh_token": "refresh", "user_id": "user-1",
		"machine_id": "machine-1", "email": "qoder@example.com", "expires_at": time.Now().Add(-time.Hour).Format(time.RFC3339),
	}
	raw, _ := json.Marshal(credential)
	if err := os.WriteFile(credentialPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var refreshCalls atomic.Int32
	requestBody := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/algo/api/v3/user/refresh_token":
			refreshCalls.Add(1)
			_ = json.NewEncoder(writer).Encode(map[string]any{"token": "fresh-access", "refresh_token": "fresh-refresh", "expires_in": 3600})
		case "/algo/api/v2/model/list":
			if request.URL.Query().Get("Encode") != "1" || !strings.HasPrefix(request.Header.Get("Authorization"), "Bearer COSY.") {
				t.Fatalf("model discovery request headers/query invalid")
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{"chat": []any{
				map[string]any{
					"key": "qmodel", "enable": true, "display_name": "Qwen Plus", "max_input_tokens": 180000,
					"max_output_tokens": 32768, "price_factor": 0.5, "is_reasoning": true, "is_vl": true,
					"is_new": true, "promotion": map[string]any{"active": false}, "source": "system",
					"context_config": map[string]any{"200k": map[string]any{"token_count": 200000}, "1m": map[string]any{"token_count": 1000000}},
				},
			}})
		case "/algo/api/v2/service/pro/sse/agent_chat_generation":
			encoded, _ := io.ReadAll(request.Body)
			decoded, err := decodeQoderBody(string(encoded))
			if err != nil {
				t.Fatalf("decode upstream request: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal(decoded, &body); err != nil {
				t.Fatalf("decode upstream JSON: %v", err)
			}
			requestBody <- body
			writer.Header().Set("Content-Type", "text/event-stream")
			writeQoderTestSSE(writer, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"reasoning_content": "think"}}}})
			writeQoderTestSSE(writer, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "answer"}}}})
			writeQoderTestSSE(writer, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
				map[string]any{"index": 0, "id": "call-1", "function": map[string]any{"name": "shell", "arguments": `{"command":"pwd"}`}},
			}}}}})
			writeQoderTestSSE(writer, map[string]any{
				"choices": []any{map[string]any{"finish_reason": "tool_calls", "delta": map[string]any{}}},
				"usage":   map[string]any{"prompt_tokens": 42, "completion_tokens": 7, "prompt_tokens_details": map[string]any{"cached_tokens": 5, "cache_write_tokens": 2}},
			})
			_, _ = io.WriteString(writer, "data: [DONE]\n\n")
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	originalAPI, originalCenter := qoderAPIBaseURL, qoderCenterBaseURL
	qoderAPIBaseURL, qoderCenterBaseURL = server.URL, server.URL
	t.Cleanup(func() { qoderAPIBaseURL, qoderCenterBaseURL = originalAPI, originalCenter })

	runtime, err := StartOAuth(context.Background(), ProviderQoder, "qmodel[1m]", filepath.Base(credentialPath))
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Stop()
	if refreshCalls.Load() != 1 {
		t.Fatalf("refresh calls = %d, want 1", refreshCalls.Load())
	}
	if models := runtime.Models(); len(models) != 1 || models[0] != "qmodel" {
		t.Fatalf("runtime models = %v", models)
	}
	modelsRequest, _ := http.NewRequest(http.MethodGet, runtime.Endpoint()+"/models", nil)
	modelsRequest.Header.Set("x-api-key", runtime.APIKey())
	modelsResponse, err := http.DefaultClient.Do(modelsRequest)
	if err != nil {
		t.Fatal(err)
	}
	var modelCatalog struct {
		Data []struct {
			ID                 string   `json:"id"`
			Name               string   `json:"name"`
			DisplayName        string   `json:"display_name"`
			RateMultiplier     *float64 `json:"rate_multiplier"`
			IsNew              bool     `json:"is_new"`
			PromotionAvailable bool     `json:"promotion_available"`
		} `json:"data"`
	}
	if err := json.NewDecoder(modelsResponse.Body).Decode(&modelCatalog); err != nil {
		_ = modelsResponse.Body.Close()
		t.Fatal(err)
	}
	_ = modelsResponse.Body.Close()
	if len(modelCatalog.Data) != 1 || modelCatalog.Data[0].ID != "qmodel" || modelCatalog.Data[0].Name != "Qwen Plus" || modelCatalog.Data[0].DisplayName != "Qwen Plus" {
		t.Fatalf("local model catalog = %#v", modelCatalog.Data)
	}
	singleReq, _ := http.NewRequest(http.MethodGet, runtime.Endpoint()+"/models/Qwen%20Plus", nil)
	singleReq.Header.Set("x-api-key", runtime.APIKey())
	singleResp, err := http.DefaultClient.Do(singleReq)
	if err != nil {
		t.Fatal(err)
	}
	var singleEntry map[string]any
	if err := json.NewDecoder(singleResp.Body).Decode(&singleEntry); err != nil {
		_ = singleResp.Body.Close()
		t.Fatal(err)
	}
	_ = singleResp.Body.Close()
	if singleResp.StatusCode != http.StatusOK || singleEntry["id"] != "qmodel" || singleEntry["name"] != "Qwen Plus" {
		t.Fatalf("GET /models/Qwen%%20Plus = %d %#v", singleResp.StatusCode, singleEntry)
	}
	if names := runtime.ModelDisplayNames(); names["qmodel"] != "Qwen Plus" {
		t.Fatalf("runtime model display names = %#v", names)
	}
	if info := runtime.ModelDetails()["qmodel"]; info.ContextWindow != 1_000_000 || info.MaxOutputTokens != 32768 || info.DisplayName != "Qwen Plus" {
		t.Fatalf("model detail context = %+v", info)
	}
	if modelCatalog.Data[0].RateMultiplier == nil || *modelCatalog.Data[0].RateMultiplier != 0.5 || !modelCatalog.Data[0].IsNew || !modelCatalog.Data[0].PromotionAvailable {
		t.Fatalf("local model metadata = %#v", modelCatalog.Data[0])
	}

	payload := map[string]any{
		"model": "qmodel[1m]", "max_output_tokens": 100, "stream": false,
		"reasoning":    map[string]any{"effort": "high"},
		"instructions": "follow the system",
		"tools":        []any{map[string]any{"type": "function", "name": "shell", "description": "run command", "parameters": map[string]any{"type": "object"}}},
		"input":        []any{map[string]any{"role": "user", "content": "hello"}},
	}
	payloadRaw, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, runtime.Endpoint()+"/responses", bytes.NewReader(payloadRaw))
	req.Header.Set("Authorization", "Bearer "+runtime.APIKey())
	req.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	responseRaw, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("responses status=%d body=%s", response.StatusCode, responseRaw)
	}
	var output struct {
		Status string `json:"status"`
		Output []struct {
			Type    string `json:"type"`
			Summary []struct {
				Text string `json:"text"`
			} `json:"summary"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"output"`
	}
	if err := json.Unmarshal(responseRaw, &output); err != nil {
		t.Fatal(err)
	}
	if output.Status != "completed" || len(output.Output) != 3 {
		t.Fatalf("translated response = %+v", output)
	}
	if output.Output[0].Type != "reasoning" || len(output.Output[0].Summary) != 1 || output.Output[0].Summary[0].Text != "think" {
		t.Fatalf("reasoning item = %+v", output.Output[0])
	}
	if output.Output[1].Type != "message" || len(output.Output[1].Content) != 1 || output.Output[1].Content[0].Text != "answer" {
		t.Fatalf("message item = %+v", output.Output[1])
	}
	if output.Output[2].Type != "function_call" || output.Output[2].Name != "shell" || output.Output[2].Arguments != `{"command":"pwd"}` {
		t.Fatalf("tool item = %+v", output.Output[2])
	}

	upstreamBody := <-requestBody
	if upstreamBody["session_type"] != "qodercli" {
		t.Fatalf("session_type = %v", upstreamBody["session_type"])
	}
	modelConfig := upstreamBody["model_config"].(map[string]any)
	if modelConfig["key"] != "qmodel" {
		t.Fatalf("model_config = %+v", modelConfig)
	}
	business := upstreamBody["business"].(map[string]any)
	if business["model_key"] != "qmodel" || business["version"] != qoderIDEVersion {
		t.Fatalf("business = %+v, want model_key=qmodel version=%s", business, qoderIDEVersion)
	}
	messages := upstreamBody["messages"].([]any)
	if messages[0].(map[string]any)["role"] != "system" || messages[1].(map[string]any)["content"] != "hello" {
		t.Fatalf("upstream messages = %+v", messages)
	}
	usage, ok := runtime.Usage().Snapshot()
	if !ok || len(usage) != 1 || usage[0].Model != "Qwen Plus" || usage[0].InputTokens != 35 || usage[0].OutputTokens != 7 || usage[0].CacheReadTokens != 5 || usage[0].CacheWriteTokens != 2 {
		t.Fatalf("usage = %+v", usage)
	}

	storedRaw, _ := os.ReadFile(credentialPath)
	if !bytes.Contains(storedRaw, []byte("fresh-access")) || !bytes.Contains(storedRaw, []byte("fresh-refresh")) {
		t.Fatalf("refreshed credential not persisted: %s", storedRaw)
	}
}

func TestQoderTransformTurnsAcceptsDeveloperRole(t *testing.T) {
	turns := []conversationTurn{
		{
			Role: "developer",
			Parts: []conversationPart{
				{Kind: partText, Text: "first instruction"},
				{Kind: partText, Text: "second instruction"},
			},
		},
		{
			Role:  "user",
			Parts: []conversationPart{{Kind: partText, Text: "hello"}},
		},
	}

	transformed, lastUser := qoderTransformTurns(turns)
	if lastUser != "hello" {
		t.Fatalf("last user = %q", lastUser)
	}
	if len(transformed) != 2 {
		t.Fatalf("transformed messages = %+v", transformed)
	}
	user0 := transformed[0].(map[string]any)
	if user0["role"] != "user" || user0["content"] != "first instruction\nsecond instruction" {
		t.Fatalf("developer message = %+v", user0)
	}
	user1 := transformed[1].(map[string]any)
	if user1["role"] != "user" || user1["content"] != "hello" {
		t.Fatalf("user message = %+v", user1)
	}
}

func TestQoderTransformTurnsSendsDeveloperTurnsInsideTheConversationAsUser(t *testing.T) {
	turns := []conversationTurn{
		{Role: "user", Parts: []conversationPart{{Kind: partText, Text: "run echo hi"}}},
		{Role: "developer", Parts: []conversationPart{{Kind: partText, Text: "# Environment"}}},
		{Role: "assistant", Parts: []conversationPart{{Kind: partToolCall, CallID: "toolu_01", Name: "Bash", Arguments: json.RawMessage(`{"command":"echo hi"}`)}}},
		{Role: "user", Parts: []conversationPart{{Kind: partToolResult, CallID: "toolu_01", Output: []conversationPart{{Kind: partText, Text: "hi"}}}}},
		{Role: "developer", Parts: []conversationPart{{Kind: partText, Text: "<total_tokens>1 tokens left</total_tokens>"}}},
	}
	transformed, lastUser := qoderTransformTurns(turns)
	var roles []string
	for _, message := range transformed {
		roles = append(roles, message.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, ",") != "user,user,assistant,tool,user" {
		t.Fatalf("roles = %v", roles)
	}
	if last := transformed[4].(map[string]any); last["content"] != "<total_tokens>1 tokens left</total_tokens>" {
		t.Fatalf("reminder = %+v", last)
	}
	if lastUser != "run echo hi" {
		t.Fatalf("last user = %q; a reminder must not become the chat prompt", lastUser)
	}
}

func TestQoderSelectModelAcceptsDisplayAlias(t *testing.T) {
	catalog := []qoderModel{{ID: "dfmodel", Name: "DeepSeek-V4-Flash"}}
	selected, ok := qoderSelectModel("DeepSeek-V4-Flash[1m]", catalog)
	if !ok || selected.ID != "dfmodel" {
		t.Fatalf("selected = %+v, ok=%t", selected, ok)
	}
}

func TestQoderStartProviderLiveCatalogOverridesStaleModelLabels(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	authDir, err := ensureAuthDir()
	if err != nil {
		t.Fatal(err)
	}
	credentialPath := filepath.Join(authDir, "qoder-labels.json")
	raw, _ := json.Marshal(map[string]any{
		"type": ProviderQoder, "access_token": "valid-access", "refresh_token": "refresh",
		"user_id": "user-1", "machine_id": "machine-1", "email": "qoder@example.com",
		"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
	})
	if err := os.WriteFile(credentialPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/algo/api/v2/model/list" {
			http.NotFound(writer, request)
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{"chat": []any{
			map[string]any{"key": "smodel", "enable": true, "display_name": "Sonus", "source": "system"},
			map[string]any{"key": "qmodel_latest", "enable": true, "display_name": "Qwen4-Max", "source": "system"},
			map[string]any{"key": "unlabeled", "enable": true, "source": "system"},
		}})
	}))
	defer server.Close()

	originalAPI, originalCenter := qoderAPIBaseURL, qoderCenterBaseURL
	qoderAPIBaseURL, qoderCenterBaseURL = server.URL, server.URL
	t.Cleanup(func() { qoderAPIBaseURL, qoderCenterBaseURL = originalAPI, originalCenter })

	rt, err := StartProvider(context.Background(), StartOptions{
		OAuthProvider:          ProviderQoder,
		OAuthAccountCredential: filepath.Base(credentialPath),
		ModelLabels: map[string]string{
			"qmodel_latest": "Qwen3.5-Max",
			"unlabeled":     "Fallback Label",
		},
	})
	if err != nil {
		t.Fatalf("StartProvider: %v", err)
	}
	defer rt.Stop()

	names := rt.ModelDisplayNames()
	if names["smodel"] != "Sonus" || names["qmodel_latest"] != "Qwen4-Max" || names["unlabeled"] != "Fallback Label" {
		t.Fatalf("ModelDisplayNames = %#v", names)
	}

	req, _ := http.NewRequest(http.MethodGet, rt.Endpoint()+"/models", nil)
	req.Header.Set("x-api-key", rt.APIKey())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		_ = resp.Body.Close()
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	got := make(map[string]string, len(payload.Data))
	for _, entry := range payload.Data {
		id, _ := entry["id"].(string)
		name, _ := entry["name"].(string)
		display, _ := entry["display_name"].(string)
		if name != display {
			t.Fatalf("entry %q name=%q display_name=%q", id, name, display)
		}
		got[id] = name
	}
	if got["smodel"] != "Sonus" || got["qmodel_latest"] != "Qwen4-Max" || got["unlabeled"] != "Fallback Label" {
		t.Fatalf("/v1/models labels = %#v", got)
	}
}

func TestQoderSelectModelResolvesKimiVariantsAndRefusesSilentAutoFallback(t *testing.T) {
	catalog := []qoderModel{
		{ID: "auto", Name: "Auto"},
		{ID: "kmodel_latest", Name: "Kimi-K3.1-Pro"},
		{ID: "kmodel", Name: "Kimi-K2.8-Preview"},
		{ID: "gmodel", Name: "GLM-5.3"},
		{ID: "gfmodel", Name: "GLM-5.3-Flash"},
		{ID: "dfmodel", Name: "DeepSeek-Flash"},
	}

	for _, requested := range []string{
		"kmodel_latest",
		"kmodel_latest[1m]",
		"Kimi-K3.1-Pro",
		"Kimi-K3.1-Pro[1m]",
		"Kimi K3.1 Pro",
		"kimi_k3.1_pro",
		"kimi-k3.1-pro",
		"Kimi-K3.1-Pro (kmodel_latest)",
		"Kimi-K3.1-Pro (kmodel_latest)[1m]",
		"qoder/kmodel_latest",
		"moonshotai/kimi-k3.1-pro",
	} {
		selected, ok := qoderSelectModel(requested, catalog)
		if !ok || selected.ID != "kmodel_latest" {
			t.Fatalf("qoderSelectModel(%q) = %+v (ok=%t), want kmodel_latest", requested, selected, ok)
		}
	}

	// Catalog still carrying older display_name "Kimi-K3" must still resolve "Kimi-K3.1-Pro".
	renamedCatalog := []qoderModel{
		{ID: "auto", Name: "Auto"},
		{ID: "kmodel_latest", Name: "Kimi-K3"},
	}
	if selected, ok := qoderSelectModel("Kimi-K3.1-Pro", renamedCatalog); !ok || selected.ID != "kmodel_latest" {
		t.Fatalf("renamed catalog lookup = %+v (ok=%t), want kmodel_latest", selected, ok)
	}

	// Unknown explicit non-Claude model must not silently degrade to auto.
	if selected, ok := qoderSelectModel("nonexistent-model", catalog); ok {
		t.Fatalf("unknown model silently resolved to %+v, want ok=false", selected)
	}

	// Legacy Claude tier aliases and empty model still resolve.
	if selected, ok := qoderSelectModel("claude-sonnet-4-6", catalog); !ok || selected.ID == "" {
		t.Fatalf("claude tier lookup = %+v (ok=%t)", selected, ok)
	}
	if selected, ok := qoderSelectModel("", catalog); !ok || selected.ID != "auto" {
		t.Fatalf("empty model lookup = %+v (ok=%t), want auto", selected, ok)
	}
}

func TestQoderKimiK31ProAttributionHeadersAppSceneAndModelNotFound(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	authDir, err := ensureAuthDir()
	if err != nil {
		t.Fatal(err)
	}
	credentialPath := filepath.Join(authDir, "qoder-kimi.json")
	credential := map[string]any{
		"type": ProviderQoder, "access_token": "valid-access", "refresh_token": "refresh", "user_id": "user-kimi",
		"machine_id": "machine-kimi", "email": "kimi@example.com", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	rawCred, _ := json.Marshal(credential)
	if err := os.WriteFile(credentialPath, rawCred, 0o600); err != nil {
		t.Fatal(err)
	}

	type capturedRequest struct {
		headers http.Header
		body    map[string]any
	}
	captured := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/algo/api/v2/model/list":
			if request.Header.Get("Cosy-Version") != qoderIDEVersion || request.Header.Get("Cosy-Scene") != "assistant" {
				t.Errorf("discovery headers = version:%q scene:%q", request.Header.Get("Cosy-Version"), request.Header.Get("Cosy-Scene"))
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"chat": []any{
					map[string]any{"key": "auto", "enable": true, "display_name": "Auto", "source": "system"},
					map[string]any{"key": "kmodel_latest", "enable": true, "display_name": "Kimi-K3.1-Pro", "price_factor": 1.4, "source": "system"},
					map[string]any{"key": "smodel", "enable": false, "display_name": "Sonus", "source": "system"},
				},
				"app": []any{
					map[string]any{"key": "kmodel_latest", "enable": true, "display_name": "App Override", "price_factor": 9.9, "source": "system"},
					map[string]any{"key": "smodel", "enable": true, "display_name": "Sonus", "source": "system"},
					map[string]any{"key": "lmodel", "enable": true, "display_name": "QoDuck", "source": "system"},
				},
			})
		case "/algo/api/v2/service/pro/sse/agent_chat_generation":
			encoded, _ := io.ReadAll(request.Body)
			decoded, decErr := decodeQoderBody(string(encoded))
			if decErr != nil {
				t.Errorf("decode upstream request: %v", decErr)
				http.Error(writer, "decode failed", http.StatusBadRequest)
				return
			}
			var body map[string]any
			_ = json.Unmarshal(decoded, &body)
			captured <- capturedRequest{headers: request.Header.Clone(), body: body}
			writer.Header().Set("Content-Type", "text/event-stream")
			writeQoderTestSSE(writer, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "ok"}}}})
			writeQoderTestSSE(writer, map[string]any{
				"choices": []any{map[string]any{"finish_reason": "stop", "delta": map[string]any{}}},
				"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 12, "cached_tokens": 40},
			})
			_, _ = io.WriteString(writer, "data: [DONE]\n\n")
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	originalAPI, originalCenter := qoderAPIBaseURL, qoderCenterBaseURL
	qoderAPIBaseURL, qoderCenterBaseURL = server.URL, server.URL
	t.Cleanup(func() { qoderAPIBaseURL, qoderCenterBaseURL = originalAPI, originalCenter })

	rt, err := StartOAuth(context.Background(), ProviderQoder, "", filepath.Base(credentialPath))
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Stop()

	// chat takes precedence over app (smodel stays disabled, kmodel_latest keeps chat name/price),
	// while app-only lmodel is appended.
	if got := strings.Join(rt.Models(), ","); got != "auto,kmodel_latest,lmodel" {
		t.Fatalf("models = %q, want auto,kmodel_latest,lmodel", got)
	}
	if rt.ModelDisplayNames()["kmodel_latest"] != "Kimi-K3.1-Pro" || rt.ModelDisplayNames()["lmodel"] != "QoDuck" {
		t.Fatalf("display names = %+v", rt.ModelDisplayNames())
	}
	if detail := rt.ModelDetails()["kmodel_latest"]; detail.RateMultiplier == nil || *detail.RateMultiplier != 1.4 {
		t.Fatalf("kmodel_latest price_factor overwritten by app scene: %+v", detail)
	}

	// Request with spaced display name maps to kmodel_latest and sends business.model_key + CLI headers.
	reqBody := []byte(`{"model":"Kimi K3.1 Pro","stream":false,"input":[{"role":"user","content":"hi"}]}`)
	req, _ := http.NewRequest(http.MethodPost, rt.Endpoint()+"/responses", bytes.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer "+rt.APIKey())
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Kimi request status=%d body=%s", resp.StatusCode, respBody)
	}

	up := <-captured
	if up.headers.Get("X-Model-Key") != "kmodel_latest" ||
		up.headers.Get("Cosy-Version") != qoderIDEVersion ||
		up.headers.Get("Cosy-Scene") != "assistant" ||
		up.headers.Get("Cosy-Business-Product") != "cli" ||
		up.headers.Get("Cosy-Business-Type") != "agent" {
		t.Fatalf("upstream headers = %+v", up.headers)
	}
	mc := up.body["model_config"].(map[string]any)
	biz := up.body["business"].(map[string]any)
	if mc["key"] != "kmodel_latest" || biz["model_key"] != "kmodel_latest" || biz["version"] != qoderIDEVersion {
		t.Fatalf("upstream model attribution mismatch: model_config=%+v business=%+v", mc, biz)
	}
	usage, ok := rt.Usage().Snapshot()
	if !ok || len(usage) != 1 || usage[0].Model != "Kimi-K3.1-Pro" || usage[0].InputTokens != 60 || usage[0].CacheReadTokens != 40 || usage[0].OutputTokens != 12 {
		t.Fatalf("top-level cached_tokens usage = %+v", usage)
	}

	// Disabled model returns 404 model_not_found instead of silently falling back to auto.
	disabledReq, _ := http.NewRequest(http.MethodPost, rt.Endpoint()+"/responses", bytes.NewReader([]byte(`{"model":"smodel","stream":false,"input":"hi"}`)))
	disabledReq.Header.Set("Authorization", "Bearer "+rt.APIKey())
	disabledReq.Header.Set("Content-Type", "application/json")
	disabledResp, err := http.DefaultClient.Do(disabledReq)
	if err != nil {
		t.Fatal(err)
	}
	disabledBody, _ := io.ReadAll(disabledResp.Body)
	_ = disabledResp.Body.Close()
	if disabledResp.StatusCode != http.StatusNotFound || !strings.Contains(string(disabledBody), `"model_not_found"`) {
		t.Fatalf("disabled model response = %d %s, want 404 model_not_found", disabledResp.StatusCode, disabledBody)
	}
}

func TestQoderCatalogFallbackPreservesConfiguredKimiWithoutDowngradingToAuto(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	authDir, err := ensureAuthDir()
	if err != nil {
		t.Fatal(err)
	}
	credentialPath := filepath.Join(authDir, "qoder-fallback.json")
	credential := map[string]any{
		"type": ProviderQoder, "access_token": "valid-access", "refresh_token": "refresh", "user_id": "user-fb",
		"machine_id": "machine-fb", "email": "fb@example.com", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	rawCred, _ := json.Marshal(credential)
	if err := os.WriteFile(credentialPath, rawCred, 0o600); err != nil {
		t.Fatal(err)
	}

	gotModels := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/algo/api/v2/model/list":
			http.Error(writer, "upstream temporary error", http.StatusInternalServerError)
		case "/algo/api/v2/service/pro/sse/agent_chat_generation":
			encoded, _ := io.ReadAll(request.Body)
			decoded, _ := decodeQoderBody(string(encoded))
			var body map[string]any
			_ = json.Unmarshal(decoded, &body)
			biz, _ := body["business"].(map[string]any)
			gotModels <- fmt.Sprintf("%s|%v", request.Header.Get("X-Model-Key"), biz["model_key"])
			writer.Header().Set("Content-Type", "text/event-stream")
			writeQoderTestSSE(writer, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "ok"}}}})
			writeQoderTestSSE(writer, map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "delta": map[string]any{}}}})
			_, _ = io.WriteString(writer, "data: [DONE]\n\n")
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	originalAPI, originalCenter := qoderAPIBaseURL, qoderCenterBaseURL
	qoderAPIBaseURL, qoderCenterBaseURL = server.URL, server.URL
	t.Cleanup(func() { qoderAPIBaseURL, qoderCenterBaseURL = originalAPI, originalCenter })

	rt, err := StartOAuth(context.Background(), ProviderQoder, "auto,kmodel_latest[1m]", filepath.Base(credentialPath))
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Stop()

	if !rt.ModelCatalogIsFallback() {
		t.Fatal("expected ModelCatalogIsFallback() == true when /model/list fails")
	}
	hasKimi := false
	for _, id := range rt.Models() {
		if id == "kmodel_latest" {
			hasKimi = true
			break
		}
	}
	if !hasKimi {
		t.Fatalf("fallback runtime dropped configured kmodel_latest: %v", rt.Models())
	}

	for _, requested := range []string{"kmodel_latest", "Kimi-K3.1-Pro"} {
		req, _ := http.NewRequest(http.MethodPost, rt.Endpoint()+"/responses", bytes.NewReader([]byte(fmt.Sprintf(`{"model":%q,"stream":false,"input":"hi"}`, requested))))
		req.Header.Set("Authorization", "Bearer "+rt.APIKey())
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("fallback request %q failed: %d %s", requested, resp.StatusCode, body)
		}
		if routed := <-gotModels; routed != "kmodel_latest|kmodel_latest" {
			t.Fatalf("fallback request %q routed as %q, want kmodel_latest|kmodel_latest", requested, routed)
		}
	}
}

func writeQoderTestSSE(writer io.Writer, body any) {
	inner, _ := json.Marshal(body)
	envelope, _ := json.Marshal(map[string]any{"statusCodeValue": 200, "statusCode": "OK", "body": string(inner)})
	_, _ = fmt.Fprintf(writer, "data:%s\n\n", envelope)
}

func decodeQoderBody(encoded string) ([]byte, error) {
	standardized := make([]byte, len(encoded))
	for index, character := range []byte(encoded) {
		if character == '$' {
			standardized[index] = '='
			continue
		}
		customIndex := strings.IndexByte(qoderCustomBase64, character)
		if customIndex < 0 {
			return nil, fmt.Errorf("unknown custom character %q", character)
		}
		standardized[index] = qoderStandardBase64[customIndex]
	}
	n := len(standardized)
	a := n / 3
	restored := append([]byte{}, standardized[n-a:]...)
	restored = append(restored, standardized[a:n-a]...)
	restored = append(restored, standardized[:a]...)
	return base64.StdEncoding.DecodeString(string(restored))
}

func TestQoderOutputTokensAvoidsHardcoded32KCap(t *testing.T) {
	catalog := []qoderModel{
		{
			ID: "kmodel", Name: "Kimi-K3.2-Flash", Reasoning: true, Source: "system",
			Config: map[string]any{"key": "kmodel", "display_name": "Kimi-K3.2-Flash", "source": "system"},
		},
		{
			ID: "qmodel_big", Name: "Qwen Big", MaxTokens: 65_536, Reasoning: true, Source: "system",
			Config: map[string]any{"key": "qmodel_big", "display_name": "Qwen Big", "max_output_tokens": 65_536, "source": "system"},
		},
	}

	// 1. Live catalog omits max_output_tokens and client omits max_output_tokens:
	// do not fabricate 32768 in parameters or model_config.
	conv, err := convertResponsesToQoder([]byte(`{"model":"kmodel","input":"hi"}`), catalog)
	if err != nil {
		t.Fatal(err)
	}
	params := conv.body["parameters"].(map[string]any)
	mc := conv.body["model_config"].(map[string]any)
	if _, exists := params["max_tokens"]; exists {
		t.Fatalf("unexpected fabricated parameters.max_tokens = %v", params["max_tokens"])
	}
	if _, exists := mc["max_output_tokens"]; exists {
		t.Fatalf("unexpected fabricated model_config.max_output_tokens = %v", mc["max_output_tokens"])
	}
	if conv.maxTokens != 0 {
		t.Fatalf("conv.maxTokens = %d, want 0", conv.maxTokens)
	}

	// 2. Live catalog omits max_output_tokens, client sends explicit large budget:
	// pass through without clamping to 32768 and do not pollute model_config.
	convExplicit, err := convertResponsesToQoder([]byte(`{"model":"kmodel","max_output_tokens":65536,"input":"hi"}`), catalog)
	if err != nil {
		t.Fatal(err)
	}
	paramsExplicit := convExplicit.body["parameters"].(map[string]any)
	mcExplicit := convExplicit.body["model_config"].(map[string]any)
	if paramsExplicit["max_tokens"] != 65536 {
		t.Fatalf("explicit parameters.max_tokens = %v, want 65536", paramsExplicit["max_tokens"])
	}
	if _, exists := mcExplicit["max_output_tokens"]; exists {
		t.Fatalf("client budget leaked into model_config.max_output_tokens = %v", mcExplicit["max_output_tokens"])
	}

	// 3. Catalog declares max_output_tokens > 32768 and client omits max_output_tokens:
	// use the catalog's 65536 rather than truncating to 32768.
	convCatalog, err := convertResponsesToQoder([]byte(`{"model":"qmodel_big","input":"hi"}`), catalog)
	if err != nil {
		t.Fatal(err)
	}
	paramsCatalog := convCatalog.body["parameters"].(map[string]any)
	if paramsCatalog["max_tokens"] != 65536 {
		t.Fatalf("catalog parameters.max_tokens = %v, want 65536", paramsCatalog["max_tokens"])
	}

	// 4. Client budget exceeding declared catalog capacity still clamps to catalog capacity.
	convClamped, err := convertResponsesToQoder([]byte(`{"model":"qmodel_big","max_output_tokens":131072,"input":"hi"}`), catalog)
	if err != nil {
		t.Fatal(err)
	}
	if convClamped.body["parameters"].(map[string]any)["max_tokens"] != 65536 {
		t.Fatalf("clamped parameters.max_tokens = %v, want 65536", convClamped.body["parameters"].(map[string]any)["max_tokens"])
	}

	// 5. Fallback / synthesized models must not impose a hardcoded 32768 cap.
	fallback := qoderFallbackModels()
	for _, m := range fallback {
		if m.MaxTokens != 0 {
			t.Fatalf("fallback model %q MaxTokens = %d, want 0", m.ID, m.MaxTokens)
		}
		if _, exists := m.Config["max_output_tokens"]; exists {
			t.Fatalf("fallback model %q Config unexpectedly set max_output_tokens", m.ID)
		}
	}
	synth := qoderSynthesizeFallbackModel("kmodel", "Kimi-K3.2-Flash")
	if synth.MaxTokens != 0 {
		t.Fatalf("synthesized model MaxTokens = %d, want 0", synth.MaxTokens)
	}
	if _, exists := synth.Config["max_output_tokens"]; exists {
		t.Fatalf("synthesized model Config unexpectedly set max_output_tokens")
	}
}

func TestQoderConvertCapsLargeMergedUserTurnInChatContext(t *testing.T) {
	catalog := []qoderModel{{ID: "efficient", Name: "Efficient"}}

	// 1. Short prompt is preserved verbatim in chat_context and messages.
	shortPrompt := "Check status and report."
	shortPayload, err := json.Marshal(map[string]any{
		"model": "efficient",
		"input": []map[string]any{
			{"type": "message", "role": "user", "content": shortPrompt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	shortConv, err := convertResponsesToQoder(shortPayload, catalog)
	if err != nil {
		t.Fatal(err)
	}
	shortCtx := shortConv.body["chat_context"].(map[string]any)
	shortExtra := shortCtx["extra"].(map[string]any)
	if shortCtx["text"] != shortPrompt || shortExtra["originalContent"] != shortPrompt {
		t.Fatalf("short prompt should stay verbatim: text=%q original=%q", shortCtx["text"], shortExtra["originalContent"])
	}

	// 2. Large post-compaction merged user turn (~40 KB across consecutive user items,
	// including multi-byte UTF-8 runes) stays full in messages[] while chat_context
	// metadata is capped to qoderChatContextMaxRunes without splitting UTF-8 runes.
	partA := strings.Repeat("compaction-summary-★-", 1000) // 21,000 runes (> 20 KB)
	partB := strings.Repeat("system-reminder-Ω-", 1200)    // 21,600 runes (> 20 KB)
	partC := "continue"
	largePayload, err := json.Marshal(map[string]any{
		"model": "efficient",
		"input": []map[string]any{
			{"type": "message", "role": "user", "content": partA},
			{"type": "message", "role": "user", "content": partB},
			{"type": "message", "role": "user", "content": partC},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	largeConv, err := convertResponsesToQoder(largePayload, catalog)
	if err != nil {
		t.Fatal(err)
	}

	expectedFull := partA + "\n" + partB + "\n" + partC
	msgs := largeConv.body["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatalf("expected non-empty messages")
	}
	lastMsg := msgs[len(msgs)-1].(map[string]any)
	if lastMsg["content"] != expectedFull {
		t.Fatalf("messages[] content was modified or truncated: got len=%d, want len=%d", len(fmt.Sprint(lastMsg["content"])), len(expectedFull))
	}

	chatCtx := largeConv.body["chat_context"].(map[string]any)
	extra := chatCtx["extra"].(map[string]any)
	ctxText := chatCtx["text"].(string)
	origText := extra["originalContent"].(string)
	if ctxText != origText {
		t.Fatalf("chat_context.text and originalContent diverged")
	}
	if gotRunes := len([]rune(ctxText)); gotRunes != qoderChatContextMaxRunes {
		t.Fatalf("chat_context.text rune count = %d, want %d", gotRunes, qoderChatContextMaxRunes)
	}
	if !strings.HasPrefix(expectedFull, ctxText) {
		t.Fatalf("chat_context.text is not a valid prefix of merged user content")
	}

	biz := largeConv.body["business"].(map[string]any)
	if gotNameRunes := len([]rune(biz["name"].(string))); gotNameRunes != 30 {
		t.Fatalf("business.name rune count = %d, want 30", gotNameRunes)
	}
}

func TestQoderAndAnthropicStreamPassCleanUndeclaredToolNamesAndRejectTruncated(t *testing.T) {
	reqJSON := []byte(`{"model":"efficient","stream":true,"input":"hi","tools":[{"type":"function","name":"write","parameters":{"type":"object"}},{"type":"function","name":"read_file","parameters":{"type":"object"}}]}`)
	reqParsed, err := parseResponsesRequest(reqJSON)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Qoder stream: clean undeclared "write_file" passes through cleanly so runtime returns Tool-not-found.
	qoderChunk := func(toolName string) string {
		inner, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{
				"delta": map[string]any{
					"tool_calls": []map[string]any{{
						"index": 0,
						"id":    "call_1",
						"function": map[string]any{
							"name":      toolName,
							"arguments": "{}",
						},
					}},
				},
				"finish_reason": "tool_calls",
			}},
		})
		env, _ := json.Marshal(map[string]any{"statusCodeValue": 200, "body": string(inner)})
		return "data: " + string(env) + "\n\ndata: [DONE]\n\n"
	}
	adapter1 := reqParsed.adapter("efficient")
	rec1 := httptest.NewRecorder()
	asm1 := newResponseAssembler(&adapter1, rec1)
	if _, err := processQoderEventStream(context.Background(), strings.NewReader(qoderChunk("write_file")), asm1); err != nil {
		t.Fatalf("Qoder stream should pass clean undeclared tool name write_file, got err: %v", err)
	}
	if !strings.Contains(rec1.Body.String(), `"name":"write_file"`) {
		t.Fatalf("expected write_file in Qoder SSE response, got: %s", rec1.Body.String())
	}

	// Qoder stream must still reject truncated declared prefix ("read" vs "read_file") and malformed names.
	qoderBadCases := []struct {
		name    string
		wantSub string
	}{
		{name: "read", wantSub: "outside the declared tool list"},
		{name: "bad tool <DSML>", wantSub: "malformed"},
	}
	for _, tc := range qoderBadCases {
		adapterBad := reqParsed.adapter("efficient")
		asmBad := newResponseAssembler(&adapterBad, httptest.NewRecorder())
		if _, err := processQoderEventStream(context.Background(), strings.NewReader(qoderChunk(tc.name)), asmBad); err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("Qoder stream for %q err = %v, want substring %q", tc.name, err, tc.wantSub)
		}
	}

	// 2. Anthropic Messages stream: same policy.
	anthChunk := func(toolName string) string {
		return strings.Join([]string{
			`data: {"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10}}}`,
			fmt.Sprintf(`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":%q}}`, toolName),
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
			`data: {"type":"content_block_stop","index":0}`,
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
			`data: {"type":"message_stop"}`,
			"",
		}, "\n\n")
	}
	adapter2 := reqParsed.adapter("efficient")
	rec2 := httptest.NewRecorder()
	asm2 := newResponseAssembler(&adapter2, rec2)
	if err := processAnthropicMessagesStream(strings.NewReader(anthChunk("write_file")), asm2); err != nil {
		t.Fatalf("Anthropic stream should pass clean undeclared tool name write_file, got err: %v", err)
	}
	if !strings.Contains(rec2.Body.String(), `"name":"write_file"`) {
		t.Fatalf("expected write_file in Anthropic SSE response, got: %s", rec2.Body.String())
	}
	for _, bad := range []string{"read", "bad tool <DSML>"} {
		adapterBad := reqParsed.adapter("efficient")
		asmBad := newResponseAssembler(&adapterBad, httptest.NewRecorder())
		if err := processAnthropicMessagesStream(strings.NewReader(anthChunk(bad)), asmBad); err == nil || !strings.Contains(err.Error(), "outside the declared tool list") {
			t.Fatalf("Anthropic stream for %q err = %v, want outside the declared tool list", bad, err)
		}
	}
}

func TestQoderClientCancelBeforeResponseLogsDebugWithoutErrorOrRetry(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_CONFIG_DIR", t.TempDir())
	t.Setenv("GBX_OAUTH_MODEL_CACHE", "0")

	logPath := filepath.Join(t.TempDir(), "qoder-cancel.log")
	if err := SetLogLevel(LogLevelDebug, logPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(CloseLog)

	var upstreamHits atomic.Int32
	upstreamStarted := make(chan struct{}, 1)
	releaseUpstream := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/models"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"chat": []any{map[string]any{"name": "efficient", "display_name": "Efficient"}},
			})
		case strings.Contains(r.URL.Path, "agent_chat_generation"):
			upstreamHits.Add(1)
			select {
			case upstreamStarted <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-releaseUpstream:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer close(releaseUpstream)

	origAPI, origCenter := qoderAPIBaseURL, qoderCenterBaseURL
	qoderAPIBaseURL, qoderCenterBaseURL = server.URL, server.URL
	t.Cleanup(func() { qoderAPIBaseURL, qoderCenterBaseURL = origAPI, origCenter })

	authDir, err := ensureAuthDir()
	if err != nil {
		t.Fatal(err)
	}
	rawCred, err := json.Marshal(map[string]any{
		"type":          ProviderQoder,
		"access_token":  "qoder-tok",
		"refresh_token": "qoder-ref",
		"user_id":       "user-cancel-1",
		"machine_id":    "machine-cancel-1",
		"email":         "cancel-test@example.test",
		"expires_at":    time.Now().Add(2 * time.Hour).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	credFile := "qoder-cancel-test.json"
	if err := os.WriteFile(filepath.Join(authDir, credFile), rawCred, 0o600); err != nil {
		t.Fatal(err)
	}

	rt, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatalf("StartOAuth: %v", err)
	}
	defer rt.Stop()

	reqCtx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, rt.Endpoint()+"/responses", strings.NewReader(`{"model":"efficient","stream":true,"input":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+rt.APIKey())
	req.Header.Set("Content-Type", "application/json")

	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		done <- err
	}()

	select {
	case <-upstreamStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for upstream request")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Wait briefly for server handler to finish logging before closing logger.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(logPath)
		if strings.Contains(string(b), "msg=request_canceled") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if got := upstreamHits.Load(); got != 1 {
		t.Fatalf("upstreamHits = %d, want 1 (must not retry after client cancel)", got)
	}
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(logBytes)
	if !strings.Contains(logText, "level=DEBUG msg=request_canceled") {
		t.Fatalf("expected DEBUG request_canceled in log, got:\n%s", logText)
	}
	if strings.Contains(logText, "level=ERROR") || strings.Contains(logText, "msg=upstream_attempt_failed") {
		t.Fatalf("unexpected ERROR or upstream_attempt_failed on client cancel:\n%s", logText)
	}
}
