package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/groklaunch"
	"github.com/acpldev/gbx/internal/protocol"
	"github.com/acpldev/gbx/internal/provider"
)

func TestModelChoicesSurfaceWrappedDisplayNamesAndRateMultipliers(t *testing.T) {
	isolateConfig(t)
	paidRate := 0.5
	freeRate := 0.0
	p := provider.Provider{
		Name:         "qoder-pro",
		Type:         "openai",
		Endpoint:     "https://example.invalid/v1",
		Model:        "dfmodel,free-model,auto,plain-model",
		DefaultModel: "dfmodel",
		ModelLabels: map[string]string{
			"dfmodel": "DeepSeek-V4-Flash",
			"auto":    "Auto",
		},
	}
	cached := &providerRuntimeCatalog{
		models: []string{"dfmodel", "free-model", "auto", "plain-model"},
		labels: map[string]string{
			"dfmodel":    "DeepSeek-V4-Flash",
			"free-model": "Lite Free",
			"auto":       "Auto",
		},
		details: map[string]protocol.ModelInfo{
			"dfmodel": {
				ID:             "dfmodel",
				DisplayName:    "DeepSeek-V4-Flash",
				RateMultiplier: &paidRate,
				RateUnit:       "credits",
			},
			"free-model": {
				ID:             "free-model",
				DisplayName:    "Lite Free",
				RateMultiplier: &freeRate,
				RateUnit:       "credits",
			},
			"plain-model": {
				ID: "plain-model",
				// RateMultiplier is nil -> RateUnit must also be omitted!
				RateUnit: "credits",
			},
		},
		fetchedAt: time.Now(),
	}

	choices := modelChoicesWithCatalog(p, cached)
	byVal := make(map[string]ModelChoice, len(choices))
	for _, c := range choices {
		byVal[c.Value] = c
	}

	df := byVal["dfmodel"]
	if df.DisplayName != "DeepSeek-V4-Flash" || df.Label != "DeepSeek-V4-Flash (dfmodel)" {
		t.Fatalf("dfmodel display = %+v", df)
	}
	if df.RateMultiplier == nil || *df.RateMultiplier != 0.5 || df.RateUnit != "credits" {
		t.Fatalf("dfmodel rate = %+v", df)
	}
	dfJSON, _ := json.Marshal(df)
	if !strings.Contains(string(dfJSON), `"rate_multiplier":0.5`) || !strings.Contains(string(dfJSON), `"rate_unit":"credits"`) {
		t.Fatalf("dfmodel JSON = %s", dfJSON)
	}

	free := byVal["free-model"]
	if free.RateMultiplier == nil || *free.RateMultiplier != 0 || free.RateUnit != "credits" {
		t.Fatalf("free-model rate = %+v", free)
	}
	freeJSON, _ := json.Marshal(free)
	if !strings.Contains(string(freeJSON), `"rate_multiplier":0`) || !strings.Contains(string(freeJSON), `"rate_unit":"credits"`) {
		t.Fatalf("zero rate_multiplier must serialize explicitly: %s", freeJSON)
	}

	autoChoice := byVal["auto"]
	if autoChoice.DisplayName != "Auto" || autoChoice.Label != "Auto" {
		t.Fatalf("case-only display name auto = %+v, want Label=Auto DisplayName=Auto", autoChoice)
	}

	plain := byVal["plain-model"]
	if plain.RateMultiplier != nil || plain.RateUnit != "" {
		t.Fatalf("plain-model should omit multiplier & unit: %+v", plain)
	}
	plainJSON, _ := json.Marshal(plain)
	if strings.Contains(string(plainJSON), "rate_multiplier") || strings.Contains(string(plainJSON), "rate_unit") {
		t.Fatalf("plain-model JSON must omit rate_multiplier and rate_unit: %s", plainJSON)
	}

	view := providerViewWithChoices(&provider.Config{ActiveProvider: "qoder-pro"}, "qoder-pro", p, choices)
	if view.DefaultModel != "dfmodel" || view.DefaultModelName != "DeepSeek-V4-Flash" {
		t.Fatalf("ProviderView default model = (%q, %q)", view.DefaultModel, view.DefaultModelName)
	}
}

func TestUsageEndpointAuthGuardQuotaAndRedaction(t *testing.T) {
	isolateConfig(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"dfmodel","name":"DeepSeek-V4-Flash","rate_multiplier":0.5,"rate_unit":"credits"}]}`))
	}))
	defer upstream.Close()

	seedConfig(t, func(cfg *provider.Config) {
		cfg.ActiveProvider = "work"
		cfg.Providers["work"] = provider.Provider{
			Name:         "work",
			Type:         "openai",
			Endpoint:     upstream.URL + "/v1",
			APIKey:       "sk-top-secret-usage-token-9999",
			Model:        "dfmodel",
			DefaultModel: "dfmodel",
			Usage: &provider.UsageConfig{
				Plan:             "Team Plan",
				MonthlyBudgetUSD: 100,
			},
		}
	})

	srv, err := New(Config{
		Workspace: t.TempDir(),
		StoreRoot: t.TempDir(),
		Token:     "usage-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })
	ts := registerHTTPTestServer(t, srv.Handler())

	// 1. Auth & method & guard checks.
	if status, _ := doJSON(t, "GET", ts.URL+"/api/usage", "", ""); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/usage without token = %d, want 401", status)
	}
	if status, _ := doJSON(t, "POST", ts.URL+"/api/usage", "usage-secret", `{}`); status != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/usage = %d, want 405", status)
	}
	badHostReq := httptest.NewRequest(http.MethodGet, "/api/usage", nil)
	badHostReq.Host = "evil.example.com:8099"
	badHostReq.Header.Set("Authorization", "Bearer usage-secret")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, badHostReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback Host /api/usage = %d, want 403", rec.Code)
	}

	// 2. Native default provider returns clean native UsageResponse.
	status, body := doJSON(t, "GET", ts.URL+"/api/usage?provider=default", "usage-secret", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/usage?provider=default = %d: %s", status, body)
	}
	var nativeResp groklaunch.UsageResponse
	if err := json.Unmarshal(body, &nativeResp); err != nil {
		t.Fatal(err)
	}
	if nativeResp.Provider.Name != provider.DefaultProvider || nativeResp.Provider.Kind != "native" {
		t.Fatalf("native usage = %+v", nativeResp)
	}

	// 3. Unknown provider returns 404.
	if status, _ := doJSON(t, "GET", ts.URL+"/api/usage?provider=missing", "usage-secret", ""); status != http.StatusNotFound {
		t.Fatalf("unknown provider /api/usage = %d, want 404", status)
	}

	// 4. Refreshing /api/providers/{name}/models discovers upstream display names & rate multipliers
	// and persists ModelLabels so /api/providers, /api/config, and /api/usage all agree.
	status, modelsBody := doJSON(t, "GET", ts.URL+"/api/providers/work/models?refresh=1", "usage-secret", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/providers/work/models?refresh=1 = %d: %s", status, modelsBody)
	}
	if !strings.Contains(string(modelsBody), `"displayName":"DeepSeek-V4-Flash"`) || !strings.Contains(string(modelsBody), `"rate_multiplier":0.5`) || !strings.Contains(string(modelsBody), `"rate_unit":"credits"`) {
		t.Fatalf("GET /api/providers/work/models missing display name or multiplier: %s", modelsBody)
	}

	status, provBody := doJSON(t, "GET", ts.URL+"/api/providers", "usage-secret", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/providers = %d: %s", status, provBody)
	}
	if !strings.Contains(string(provBody), `"defaultModelName":"DeepSeek-V4-Flash"`) || !strings.Contains(string(provBody), `"rate_multiplier":0.5`) {
		t.Fatalf("GET /api/providers missing display name or rate_multiplier: %s", provBody)
	}

	// 5. Managed provider uses ControlGateway.Usage (wrapped display model name, credits cap, zero leaked API keys).
	status, body = doJSON(t, "GET", ts.URL+"/api/usage", "usage-secret", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/usage = %d: %s", status, body)
	}
	if strings.Contains(string(body), "sk-top-secret-usage-token-9999") {
		t.Fatalf("raw API key leaked in /api/usage response: %s", body)
	}
	if strings.Contains(string(body), `"session":`) {
		t.Fatalf("/api/usage must not emit proxy-intercepted session tokens: %s", body)
	}
	var workResp groklaunch.UsageResponse
	if err := json.Unmarshal(body, &workResp); err != nil {
		t.Fatal(err)
	}
	if workResp.Provider.Name != "work" || workResp.Provider.Plan != "Team Plan" || workResp.Provider.DefaultModel != "DeepSeek-V4-Flash" {
		t.Fatalf("work usage provider = %+v", workResp.Provider)
	}
	if workResp.Credits == nil || workResp.Credits.CapUSD == nil || *workResp.Credits.CapUSD != 100 {
		t.Fatalf("expected monthly budget cap 100 in credits, got %+v", workResp.Credits)
	}

	// 6. Session query parameter (?session=<id>) resolves the session's provider cleanly.
	sess, err := srv.store.Create(Meta{Title: "usage-sess", Provider: "work", Workspace: srv.workspaces.list()[0].Path})
	if err != nil {
		t.Fatal(err)
	}
	status, sessBody := doJSON(t, "GET", ts.URL+"/api/usage?session="+sess.ID(), "usage-secret", "")
	if status != http.StatusOK || !strings.Contains(string(sessBody), `"DeepSeek-V4-Flash"`) {
		t.Fatalf("GET /api/usage?session=%s = %d: %s", sess.ID(), status, sessBody)
	}
	if status, _ := doJSON(t, "GET", ts.URL+"/api/usage?session=nonexistent", "usage-secret", ""); status != http.StatusNotFound {
		t.Fatalf("unknown session /api/usage = %d, want 404", status)
	}

	// 7. Error responses redact any embedded secrets (Bearer tokens / sk-* keys).
	srv.usageFetcher = func(_ context.Context, p provider.Provider, _ bool) groklaunch.UsageResponse {
		return groklaunch.UsageResponse{
			Provider: groklaunch.UsageProviderInfo{Name: p.Name, Kind: "oauth", Protocol: "qoder"},
			Error:    "upstream failed with Bearer sk-leak-should-be-redacted-1234567890",
		}
	}
	status, body = doJSON(t, "GET", ts.URL+"/api/usage?provider=work&refresh=1", "usage-secret", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/usage (redaction test) = %d: %s", status, body)
	}
	if strings.Contains(string(body), "sk-leak-should-be-redacted-1234567890") {
		t.Fatalf("secret was not redacted in /api/usage error: %s", body)
	}
}
