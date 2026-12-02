package oauthproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grokbuildx/gbx/internal/protocol"
)

func TestLoopbackAuthorized(t *testing.T) {
	for name, testCase := range map[string]struct {
		header, value string
		want          bool
	}{
		"x-api-key":           {"x-api-key", "k-123", true},
		"bearer":              {"Authorization", "Bearer k-123", true},
		"wrong key":           {"x-api-key", "k-124", false},
		"prefix of the key":   {"x-api-key", "k-12", false},
		"no credentials":      {"", "", false},
		"bearer of wrong key": {"Authorization", "Bearer nope", false},
	} {
		request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		if testCase.header != "" {
			request.Header.Set(testCase.header, testCase.value)
		}
		if got := loopbackAuthorized(request, "k-123"); got != testCase.want {
			t.Fatalf("%s: authorized = %t", name, got)
		}
	}
}

// TestLoopbackFrontsServeTheSameShape pins R2: every runtime now serves the
// same paths and the same model-list shape (the per-model routers used to
// omit the pagination fields).
func TestLoopbackFrontsServeTheSameShape(t *testing.T) {
	routes := []runtimeModelRoute{{Name: "m1", Alias: "m1"}, {Name: "m2", Alias: "m2"}}
	fronts := map[string]http.Handler{
		"chat":  newChatCompletionsService("key", "http://upstream.invalid/v1", routes, "up", NewUsageTracker()).handler(),
		"mixed": (&mixedProtocolRouter{apiKey: "key", models: []string{"m1", "m2"}}).handler(),
	}
	for name, front := range fronts {
		for _, path := range []string{"/v1/models", "/models"} {
			request := httptest.NewRequest(http.MethodGet, path, nil)
			request.Header.Set("x-api-key", "key")
			recorder := httptest.NewRecorder()
			front.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("%s %s: status %d", name, path, recorder.Code)
			}
			var body struct {
				Object string           `json:"object"`
				Data   []map[string]any `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s %s: %v", name, path, err)
			}
			if body.Object != "list" || len(body.Data) != 2 {
				t.Fatalf("%s %s: model list = %s", name, path, recorder.Body.String())
			}
			for _, entry := range body.Data {
				if entry["api_backend"] != "responses" {
					t.Fatalf("%s %s: api_backend = %v, want responses", name, path, entry["api_backend"])
				}
			}
		}

		unauthorized := httptest.NewRecorder()
		front.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
		if unauthorized.Code != http.StatusUnauthorized {
			t.Fatalf("%s: unauthenticated model list = %d", name, unauthorized.Code)
		}
		for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
			// A rejected client gets the auth error even if its body is invalid.
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader("invalid JSON"))
			unauthorized := httptest.NewRecorder()
			front.ServeHTTP(unauthorized, request)
			if unauthorized.Code != http.StatusUnauthorized {
				t.Fatalf("%s: unauthenticated %s = %d", name, path, unauthorized.Code)
			}
		}
		for _, path := range []string{"/v1/messages", "/messages", "/v1/messages/count_tokens", "/messages/count_tokens"} {
			request := httptest.NewRequest(http.MethodPost, path, nil)
			request.Header.Set("Authorization", "Bearer key")
			removed := httptest.NewRecorder()
			front.ServeHTTP(removed, request)
			if removed.Code != http.StatusNotFound {
				t.Fatalf("%s: retired endpoint %s = %d", name, path, removed.Code)
			}
		}
		post := httptest.NewRequest(http.MethodPost, "/v1/models", nil)
		post.Header.Set("x-api-key", "key")
		wrongMethod := httptest.NewRecorder()
		front.ServeHTTP(wrongMethod, post)
		if wrongMethod.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: POST /v1/models = %d", name, wrongMethod.Code)
		}
		health := httptest.NewRecorder()
		front.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if health.Code != http.StatusOK {
			t.Fatalf("%s: /healthz = %d", name, health.Code)
		}
	}
}

func TestServeModelListEmitsNameAndDisambiguatesDuplicates(t *testing.T) {
	details := map[string]protocol.ModelInfo{
		"auto":   {ID: "auto", DisplayName: "Auto"},
		"smodel": {ID: "smodel", DisplayName: "Sonus"},
		"rev-1":  {ID: "rev-1", DisplayName: "Hy4 preview"},
		"rev-2":  {ID: "rev-2", DisplayName: "Hy4 preview"},
	}
	mux := loopbackFrontMux("key", func(w http.ResponseWriter, r *http.Request) {
		serveModelListWithDetails(w, r, "key", []string{"auto", "smodel", "rev-1", "rev-2"}, details)
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("x-api-key", "key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode /v1/models: %v", err)
	}
	want := map[string]string{
		"auto":   "Auto",
		"smodel": "Sonus",
		"rev-1":  "Hy4 preview [rev-1]",
		"rev-2":  "Hy4 preview [rev-2]",
	}
	if len(payload.Data) != len(want) {
		t.Fatalf("entries = %#v", payload.Data)
	}
	for _, entry := range payload.Data {
		id, _ := entry["id"].(string)
		wantLabel := want[id]
		if entry["name"] != wantLabel || entry["display_name"] != wantLabel {
			t.Fatalf("entry %q = name:%v display_name:%v, want %q", id, entry["name"], entry["display_name"], wantLabel)
		}
	}

	singleReq := httptest.NewRequest(http.MethodGet, "/v1/models/sonus", nil)
	singleReq.Header.Set("x-api-key", "key")
	singleRec := httptest.NewRecorder()
	mux.ServeHTTP(singleRec, singleReq)
	if singleRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models/sonus = %d: %s", singleRec.Code, singleRec.Body.String())
	}
	var single map[string]any
	if err := json.Unmarshal(singleRec.Body.Bytes(), &single); err != nil {
		t.Fatalf("decode single model: %v", err)
	}
	if single["id"] != "smodel" || single["name"] != "Sonus" {
		t.Fatalf("single model = %#v", single)
	}
}

func TestStartProviderAppliesFallbackModelLabels(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	rt, err := StartProvider(context.Background(), StartOptions{
		Protocol:  ProtocolOpenAIChat,
		Endpoint:  "http://127.0.0.1:1/v1",
		APIKey:    "upstream-key",
		ModelSpec: "auto,smodel",
		ModelLabels: map[string]string{
			"auto":   "Auto",
			"smodel": "Sonus",
		},
	})
	if err != nil {
		t.Fatalf("StartProvider: %v", err)
	}
	defer rt.Stop()

	names := rt.ModelDisplayNames()
	if names["auto"] != "Auto" || names["smodel"] != "Sonus" {
		t.Fatalf("ModelDisplayNames = %#v", names)
	}

	req, _ := http.NewRequest(http.MethodGet, rt.Endpoint()+"/models", nil)
	req.Header.Set("Authorization", "Bearer "+rt.APIKey())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /models: %v", err)
	}
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		_ = resp.Body.Close()
		t.Fatalf("decode /models: %v", err)
	}
	_ = resp.Body.Close()
	got := make(map[string]string, len(payload.Data))
	for _, entry := range payload.Data {
		id, _ := entry["id"].(string)
		name, _ := entry["name"].(string)
		display, _ := entry["display_name"].(string)
		if name != display {
			t.Fatalf("entry %q name=%q display_name=%q mismatch", id, name, display)
		}
		got[id] = name
	}
	if got["auto"] != "Auto" || got["smodel"] != "Sonus" {
		t.Fatalf("/models labels = %#v", got)
	}

	singleReq, _ := http.NewRequest(http.MethodGet, rt.Endpoint()+"/models/Sonus", nil)
	singleReq.Header.Set("Authorization", "Bearer "+rt.APIKey())
	singleResp, err := http.DefaultClient.Do(singleReq)
	if err != nil {
		t.Fatalf("GET /models/Sonus: %v", err)
	}
	var single map[string]any
	if err := json.NewDecoder(singleResp.Body).Decode(&single); err != nil {
		_ = singleResp.Body.Close()
		t.Fatalf("decode /models/Sonus: %v", err)
	}
	_ = singleResp.Body.Close()
	if singleResp.StatusCode != http.StatusOK || single["id"] != "smodel" || single["name"] != "Sonus" {
		t.Fatalf("GET /models/Sonus = %d %#v", singleResp.StatusCode, single)
	}
}

func TestWithModelListFallbackLabelsPrefersLiveNames(t *testing.T) {
	base := func(w http.ResponseWriter, r *http.Request) {
		serveModelListWithDetails(w, r, "key", []string{"qmodel_latest", "plain_model"}, map[string]protocol.ModelInfo{
			"qmodel_latest": {ID: "qmodel_latest", DisplayName: "Qwen4-Max"},
		})
	}
	ctx := withFallbackModelLabels(context.Background(), map[string]string{
		"qmodel_latest": "Qwen3.5-Max",
		"plain_model":   "Plain Display",
	})
	mux := loopbackFrontMuxForContext(ctx, "key", base, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("x-api-key", "key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode /v1/models: %v", err)
	}
	got := make(map[string]string, len(payload.Data))
	for _, entry := range payload.Data {
		id, _ := entry["id"].(string)
		got[id], _ = entry["name"].(string)
	}
	if got["qmodel_latest"] != "Qwen4-Max" || got["plain_model"] != "Plain Display" {
		t.Fatalf("fallback labels did not preserve live priority: %#v", got)
	}
}
