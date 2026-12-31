package groklaunch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/mcpserver"
	"github.com/acpldev/gbx/internal/oauthproxy"
	"github.com/acpldev/gbx/internal/protocol"
	"github.com/acpldev/gbx/internal/provider"
	"github.com/acpldev/gbx/internal/providersession"
)

func TestControlGatewayUsageProvidersAndHotSwitch(t *testing.T) {
	var quotaHits atomic.Int32
	fakeUpstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"model-a","object":"model"}]}`))
		case "/v1/key":
			if r.Header.Get("Authorization") != "Bearer secret-key-a" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			quotaHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"usage":4.5,"limit":20.0,"limit_remaining":15.5,"is_free_tier":false}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fakeUpstreamA.Close)

	fakeUpstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"model-b","object":"model"},{"id":"model-b-fast","object":"model"}]}`))
		case "/quota":
			if r.Header.Get("Authorization") != "Bearer secret-key-b" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"plan":"Relay Pro","quotas":[{"label":"5h window","used_pct":32,"reset_at":"15:00"}],"credits":{"balance_usd":12.25,"used_usd":7.75,"cap_usd":20.0}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fakeUpstreamB.Close)

	provA := provider.Provider{
		Name:     "prov-a",
		Type:     "openai",
		Endpoint: fakeUpstreamA.URL + "/v1",
		APIKey:   "secret-key-a",
		Model:    "model-a",
		Usage:    &provider.UsageConfig{Type: "openrouter", Plan: "OpenRouter Pro"},
	}
	provB := provider.Provider{
		Name:     "prov-b",
		Type:     "openai",
		Endpoint: fakeUpstreamB.URL + "/v1",
		APIKey:   "secret-key-b",
		Model:    "model-b,model-b-fast",
		Usage:    &provider.UsageConfig{Type: "custom", URL: fakeUpstreamB.URL + "/quota"},
	}
	cfg := &provider.Config{
		ActiveProvider: "prov-a",
		Providers: map[string]provider.Provider{
			"prov-a": provA,
			"prov-b": provB,
		},
	}

	sessA, err := providersession.Prepare(t.Context(), provA)
	if err != nil {
		t.Fatalf("prepare provA: %v", err)
	}
	// Seed some session token usage on provA before switching.
	sessA.Runtime.Usage().Add("model-a", 1200, 300, 500, 0)

	persistedActive := ""
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	gw, err := StartControlGateway(provA, sessA, "model-a", ControlOptions{
		LoadConfig: func() (*provider.Config, error) { return cfg, nil },
		UpdateConfig: func(fn func(*provider.Config) error) error {
			if err := fn(cfg); err != nil {
				return err
			}
			persistedActive = cfg.ActiveProvider
			return nil
		},
		PrepareSession: providersession.Prepare,
		LogFilePath:    func() string { return "/tmp/gbx-session.log" },
		Now:            func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("StartControlGateway: %v", err)
	}
	defer gw.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	doReq := func(method, url string, body []byte, withAuth bool) *http.Response {
		t.Helper()
		var reader *bytes.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		} else {
			reader = bytes.NewReader(nil)
		}
		req, err := http.NewRequestWithContext(context.Background(), method, url, reader)
		if err != nil {
			t.Fatal(err)
		}
		if withAuth {
			req.Header.Set("Authorization", "Bearer "+gw.APIKey())
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Unauthorized requests must be rejected.
	unauth := doReq(http.MethodGet, gw.ControlBaseURL()+"/usage", nil, false)
	unauth.Body.Close()
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d, want 401", unauth.StatusCode)
	}

	// 2. GET /gbx/v1/usage returns provider plan, OpenRouter quota, session tokens, and log path.
	resp := doReq(http.MethodGet, gw.ControlBaseURL()+"/usage", nil, true)
	var usage UsageResponse
	if err := json.NewDecoder(resp.Body).Decode(&usage); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("usage status = %d, want 200", resp.StatusCode)
	}
	if usage.Provider.Name != "prov-a" || usage.Provider.Plan != "OpenRouter Pro" {
		t.Fatalf("unexpected provider info: %+v", usage.Provider)
	}
	if len(usage.Quotas) != 1 || usage.Quotas[0].UsedPct != 22.5 {
		t.Fatalf("unexpected quotas: %+v", usage.Quotas)
	}
	if usage.Credits == nil || usage.Credits.BalanceUSD == nil || *usage.Credits.BalanceUSD != 15.5 {
		t.Fatalf("unexpected credits: %+v", usage.Credits)
	}
	if usage.ProxyLogPath != "/tmp/gbx-session.log" {
		t.Fatalf("unexpected proxy log path: %q", usage.ProxyLogPath)
	}

	// Second call within TTL hits in-memory cache without re-fetching upstream.
	resp2 := doReq(http.MethodGet, gw.ControlBaseURL()+"/usage", nil, true)
	resp2.Body.Close()
	if quotaHits.Load() != 1 {
		t.Fatalf("quotaHits = %d, want 1 (cached)", quotaHits.Load())
	}

	// 3. GET /gbx/v1/providers returns sanitized list without secrets.
	provResp := doReq(http.MethodGet, gw.ControlBaseURL()+"/providers", nil, true)
	var provBuf bytes.Buffer
	_, _ = provBuf.ReadFrom(provResp.Body)
	provResp.Body.Close()
	if strings.Contains(provBuf.String(), "secret-key-") {
		t.Fatalf("provider API key leaked in /gbx/v1/providers: %s", provBuf.String())
	}
	var providers ProvidersResponse
	if err := json.Unmarshal(provBuf.Bytes(), &providers); err != nil {
		t.Fatal(err)
	}
	if providers.Active != "prov-a" || len(providers.Providers) != 2 {
		t.Fatalf("unexpected providers response: %+v", providers)
	}

	// 4. POST /gbx/v1/provider/switch hot-switches to prov-b with explicit model + effort override, persists active, and routes /v1/models to prov-b.
	switchResp := doReq(http.MethodPost, gw.ControlBaseURL()+"/provider/switch", []byte(`{"provider":"prov-b","model":"model-b-fast","effort":"high","persist":true}`), true)
	var switched SwitchProviderResponse
	if err := json.NewDecoder(switchResp.Body).Decode(&switched); err != nil {
		t.Fatal(err)
	}
	switchResp.Body.Close()
	if switchResp.StatusCode != http.StatusOK || !switched.Persisted || persistedActive != "prov-b" || switched.DefaultModel != "model-b-fast" || switched.Effort != "high" {
		t.Fatalf("unexpected switch response: status=%d body=%+v persistedActive=%q", switchResp.StatusCode, switched, persistedActive)
	}
	if len(switched.ModelOptions) < 2 {
		t.Fatalf("expected rich model_options in switch response, got %+v", switched.ModelOptions)
	}

	// Inference /v1/models on the SAME gateway endpoint now serves prov-b's models.
	modelsResp := doReq(http.MethodGet, gw.Endpoint()+"/models", nil, true)
	var modelsBuf bytes.Buffer
	_, _ = modelsBuf.ReadFrom(modelsResp.Body)
	modelsResp.Body.Close()
	if modelsResp.StatusCode != http.StatusOK || !strings.Contains(modelsBuf.String(), `"model-b"`) {
		t.Fatalf("expected /v1/models to route to prov-b after hot switch, got %d: %s", modelsResp.StatusCode, modelsBuf.String())
	}

	// /gbx/v1/usage after switching shows prov-b's metadata & custom quota without proxy session token interception.
	afterResp := doReq(http.MethodGet, gw.ControlBaseURL()+"/usage", nil, true)
	var afterBuf bytes.Buffer
	_, _ = afterBuf.ReadFrom(afterResp.Body)
	afterResp.Body.Close()
	if strings.Contains(afterBuf.String(), `"session":`) {
		t.Fatalf("/gbx/v1/usage must not emit proxy-intercepted session field: %s", afterBuf.String())
	}
	var afterUsage UsageResponse
	if err := json.Unmarshal(afterBuf.Bytes(), &afterUsage); err != nil {
		t.Fatal(err)
	}
	if afterUsage.Provider.Name != "prov-b" || afterUsage.Provider.Plan != "Relay Pro" {
		t.Fatalf("unexpected provider after switch: %+v", afterUsage.Provider)
	}
	if len(afterUsage.Quotas) != 1 || afterUsage.Quotas[0].Label != "5h window" || afterUsage.Quotas[0].UsedPct != 32 {
		t.Fatalf("unexpected custom quotas after switch: %+v", afterUsage.Quotas)
	}
}

func TestControlGatewayQoderQuotaAndErrorFallback(t *testing.T) {
	fakeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"qmodel","object":"model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(fakeUpstream.Close)

	// Start a lightweight loopback runtime as backing session for a Qoder provider config.
	backingProv := provider.Provider{
		Name:     "backing",
		Type:     "openai",
		Endpoint: fakeUpstream.URL + "/v1",
		APIKey:   "local-test-key",
		Model:    "qmodel",
	}
	sess, err := providersession.Prepare(t.Context(), backingProv)
	if err != nil {
		t.Fatalf("prepare backing session: %v", err)
	}
	sess.Runtime.Usage().Add("qmodel", 450, 120, 0, 0)

	qoderProv := provider.Provider{
		Name:                   "qoder-team",
		Type:                   "openai",
		OAuthProvider:          oauthproxy.ProviderQoder,
		OAuthAccountCredential: "qoder-alice.json",
		Model:                  "qmodel",
	}

	usedPlan, totalPlan, remPlan := 3.0, 3000.0, 2997.0
	usedAddOn, totalAddOn, remAddOn := 200.0, 1000.0, 800.0
	var failQuota atomic.Bool
	gw, err := StartControlGateway(qoderProv, sess, "qmodel", ControlOptions{
		LoadConfig: func() (*provider.Config, error) {
			return &provider.Config{
				ActiveProvider: "qoder-team",
				Providers:      map[string]provider.Provider{"qoder-team": qoderProv},
			}, nil
		},
		FetchRuntimeQuota: func(_ context.Context, _ *oauthproxy.Runtime) (*oauthproxy.RuntimeQuotaSnapshot, error) {
			if failQuota.Load() {
				return nil, errors.New("Qoder quota HTTP 403")
			}
			return &oauthproxy.RuntimeQuotaSnapshot{
				Plan: "Team Plan",
				Quotas: []oauthproxy.QuotaWindowSnapshot{
					{
						Label:     "Team Plan",
						Used:      &usedPlan,
						Total:     &totalPlan,
						Remaining: &remPlan,
						UsedPct:   0.1,
						ResetAt:   "May 1, 00:00",
						Unit:      "credits",
					},
					{
						Label:     "Add-on Credits",
						Used:      &usedAddOn,
						Total:     &totalAddOn,
						Remaining: &remAddOn,
						UsedPct:   20,
						ResetAt:   "Jun 1, 00:00",
						Unit:      "credits",
					},
				},
			}, nil
		},
		LogFilePath: func() string { return "/tmp/gbx-qoder.log" },
	})
	if err != nil {
		t.Fatalf("StartControlGateway: %v", err)
	}
	defer gw.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	fetchUsage := func(query string) (UsageResponse, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, gw.ControlBaseURL()+"/usage"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+gw.APIKey())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /usage%s status = %d, want 200", query, resp.StatusCode)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		var out UsageResponse
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("decode usage: %v (raw=%s)", err, buf.String())
		}
		return out, buf.String()
	}

	// 1. Live Qoder quota response includes Team Plan + Add-on Credits and session tokens.
	usage, rawJSON := fetchUsage("")
	if usage.Provider.Plan != "Team Plan" || usage.Error != "" {
		t.Fatalf("unexpected qoder usage header: provider=%+v error=%q", usage.Provider, usage.Error)
	}
	if len(usage.Quotas) != 2 {
		t.Fatalf("quotas len = %d, want 2: %+v", len(usage.Quotas), usage.Quotas)
	}
	q0 := usage.Quotas[0]
	if q0.Label != "Team Plan" || q0.Used == nil || *q0.Used != 3 || q0.Total == nil || *q0.Total != 3000 || q0.Remaining == nil || *q0.Remaining != 2997 || q0.UsedPct != 0.1 || q0.ResetAt != "May 1, 00:00" || q0.Unit != "credits" {
		t.Fatalf("unexpected primary quota window: %+v", q0)
	}
	q1 := usage.Quotas[1]
	if q1.Label != "Add-on Credits" || q1.Used == nil || *q1.Used != 200 || q1.Total == nil || *q1.Total != 1000 || q1.Remaining == nil || *q1.Remaining != 800 || q1.UsedPct != 20 || q1.Unit != "credits" {
		t.Fatalf("unexpected add-on quota window: %+v", q1)
	}
	if strings.Contains(rawJSON, "local-test-key") {
		t.Fatalf("leaked backing key in /usage JSON: %s", rawJSON)
	}
	if strings.Contains(rawJSON, `"session":`) {
		t.Fatalf("unexpected proxy session field in /usage JSON: %s", rawJSON)
	}

	// 2. Upstream quota failure is non-fatal: falls back to "Qoder", sets error, preserves proxy log path.
	failQuota.Store(true)
	errUsage, _ := fetchUsage("?refresh=1")
	if errUsage.Provider.Plan != "Qoder" {
		t.Fatalf("fallback plan = %q, want Qoder", errUsage.Provider.Plan)
	}
	if errUsage.Error != "Qoder quota HTTP 403" {
		t.Fatalf("fallback error = %q, want Qoder quota HTTP 403", errUsage.Error)
	}
	if len(errUsage.Quotas) != 0 {
		t.Fatalf("expected no quotas on error fallback, got %+v", errUsage.Quotas)
	}
	if errUsage.ProxyLogPath != "/tmp/gbx-qoder.log" {
		t.Fatalf("lost proxy log path on quota failure: %q", errUsage.ProxyLogPath)
	}
}

func TestModelOptionRateMultiplierSerializationAndOmission(t *testing.T) {
	qoderRate := 0.5
	freeRate := 0.0
	kiroRate := 2.2

	// Qoder models: paid (0.5 credits), free (0 credits), and plain (omitted).
	qoderProv := provider.Provider{
		Name:          "qoder-work",
		OAuthProvider: oauthproxy.ProviderQoder,
		Model:         "qmodel_paid,qmodel_free,qmodel_plain",
	}
	qoderLive := discoveredProviderCatalog{
		models: []string{"qmodel_paid", "qmodel_free", "qmodel_plain"},
		labels: map[string]string{
			"qmodel_paid":  "Qwen Max",
			"qmodel_free":  "Qwen Lite",
			"qmodel_plain": "Qwen Plain",
		},
		details: map[string]protocol.ModelInfo{
			"qmodel_paid": {
				ID:             "qmodel_paid",
				DisplayName:    "Qwen Max",
				RateMultiplier: &qoderRate,
				RateUnit:       "credits",
			},
			"qmodel_free": {
				ID:             "qmodel_free",
				DisplayName:    "Qwen Lite",
				RateMultiplier: &freeRate,
				RateUnit:       "credits",
			},
			"qmodel_plain": {
				ID:          "qmodel_plain",
				DisplayName: "Qwen Plain",
				// No RateMultiplier -> RateUnit must also stay omitted.
				RateUnit: "credits",
			},
		},
	}
	qoderOpts := buildProviderModelOptions(qoderProv, "qmodel_paid", qoderLive, nil)
	byID := make(map[string]ModelOption, len(qoderOpts))
	for _, opt := range qoderOpts {
		byID[opt.ID] = opt
	}

	paid := byID["qmodel_paid"]
	if paid.RateMultiplier == nil || *paid.RateMultiplier != 0.5 || paid.RateUnit != "credits" {
		t.Fatalf("unexpected paid Qoder ModelOption: %+v", paid)
	}
	paidJSON, _ := json.Marshal(paid)
	if !strings.Contains(string(paidJSON), `"rate_multiplier":0.5`) || !strings.Contains(string(paidJSON), `"rate_unit":"credits"`) {
		t.Fatalf("unexpected paid JSON: %s", paidJSON)
	}

	free := byID["qmodel_free"]
	if free.RateMultiplier == nil || *free.RateMultiplier != 0 || free.RateUnit != "credits" {
		t.Fatalf("unexpected free Qoder ModelOption: %+v", free)
	}
	freeJSON, _ := json.Marshal(free)
	if !strings.Contains(string(freeJSON), `"rate_multiplier":0`) || !strings.Contains(string(freeJSON), `"rate_unit":"credits"`) {
		t.Fatalf("zero rate_multiplier must serialize explicitly, got: %s", freeJSON)
	}

	plain := byID["qmodel_plain"]
	if plain.RateMultiplier != nil || plain.RateUnit != "" {
		t.Fatalf("plain model must omit rate fields, got %+v", plain)
	}
	plainJSON, _ := json.Marshal(plain)
	if strings.Contains(string(plainJSON), "rate_multiplier") || strings.Contains(string(plainJSON), "rate_unit") {
		t.Fatalf("plain model JSON must omit rate_multiplier/rate_unit: %s", plainJSON)
	}

	// Kiro model with RateMultiplier / RateUnit.
	kiroProv := provider.Provider{
		Name:          "kiro-dev",
		OAuthProvider: oauthproxy.ProviderKiro,
		Model:         "claude-sonnet-4-6,claude-haiku-4-5",
	}
	kiroLive := discoveredProviderCatalog{
		models: []string{"claude-sonnet-4-6", "claude-haiku-4-5"},
		details: map[string]protocol.ModelInfo{
			"claude-sonnet-4-6": {
				ID:             "claude-sonnet-4-6",
				DisplayName:    "Claude Sonnet 4.6",
				RateMultiplier: &kiroRate,
				RateUnit:       "Credits",
			},
		},
	}
	kiroOpts := buildProviderModelOptions(kiroProv, "claude-sonnet-4-6", kiroLive, nil)
	kiroByID := make(map[string]ModelOption, len(kiroOpts))
	for _, opt := range kiroOpts {
		kiroByID[opt.ID] = opt
	}
	if sonnet := kiroByID["claude-sonnet-4-6"]; sonnet.RateMultiplier == nil || *sonnet.RateMultiplier != 2.2 || sonnet.RateUnit != "Credits" {
		t.Fatalf("unexpected Kiro sonnet option: %+v", sonnet)
	}
	if haiku := kiroByID["claude-haiku-4-5"]; haiku.RateMultiplier != nil || haiku.RateUnit != "" {
		t.Fatalf("expected Kiro haiku without multiplier omitted, got %+v", haiku)
	}

	// Plain OpenAI API-key provider omits rate fields completely.
	plainProv := provider.Provider{
		Name:     "openai-plain",
		Type:     "openai",
		Endpoint: "https://api.example.com/v1",
		APIKey:   "sk-test",
		Model:    "gpt-5",
	}
	plainOpts := buildProviderModelOptions(plainProv, "gpt-5", discoveredProviderCatalog{}, nil)
	if len(plainOpts) != 1 || plainOpts[0].RateMultiplier != nil || plainOpts[0].RateUnit != "" {
		t.Fatalf("unexpected plain OpenAI options: %+v", plainOpts)
	}
	rawPlain, _ := json.Marshal(plainOpts[0])
	if strings.Contains(string(rawPlain), "rate_multiplier") || strings.Contains(string(rawPlain), "rate_unit") {
		t.Fatalf("plain OpenAI JSON must omit rate fields: %s", rawPlain)
	}

	// Verify QuotaWindow omits credit-count fields when absent and emits 0 explicitly when present.
	pctOnlyJSON, _ := json.Marshal(QuotaWindow{Label: "5h window", UsedPct: 40, ResetAt: "15:00"})
	for _, forbidden := range []string{`"used":`, `"total":`, `"remaining":`, `"unit":`} {
		if strings.Contains(string(pctOnlyJSON), forbidden) {
			t.Fatalf("percentage-only QuotaWindow must omit %s: %s", forbidden, pctOnlyJSON)
		}
	}
	zeroUsed, tot, rem := 0.0, 3000.0, 3000.0
	creditJSON, _ := json.Marshal(QuotaWindow{
		Label: "Team Plan", UsedPct: 0, Used: &zeroUsed, Total: &tot, Remaining: &rem, Unit: "credits",
	})
	for _, want := range []string{`"used":0`, `"total":3000`, `"remaining":3000`, `"unit":"credits"`} {
		if !strings.Contains(string(creditJSON), want) {
			t.Fatalf("credit QuotaWindow missing %s: %s", want, creditJSON)
		}
	}
}

func TestControlGatewayWrappedDisplayModelNames(t *testing.T) {
	fakeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"dfmodel","object":"model"},{"id":"cmodel","object":"model"},{"id":"auto","object":"model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(fakeUpstream.Close)

	provA := provider.Provider{
		Name:     "qoder-a",
		Type:     "openai",
		Endpoint: fakeUpstream.URL + "/v1",
		APIKey:   "key-a",
		Model:    "dfmodel,auto",
		ModelLabels: map[string]string{
			"dfmodel": "DeepSeek-V4-Flash",
			"auto":    "Auto",
		},
	}
	provB := provider.Provider{
		Name:     "qoder-b",
		Type:     "openai",
		Endpoint: fakeUpstream.URL + "/v1",
		APIKey:   "key-b",
		Model:    "cmodel",
		ModelLabels: map[string]string{
			"cmodel": "Sonus",
		},
	}
	cfg := &provider.Config{
		ActiveProvider: "qoder-a",
		Providers: map[string]provider.Provider{
			"qoder-a": provA,
			"qoder-b": provB,
		},
	}

	sessA, err := providersession.Prepare(t.Context(), provA)
	if err != nil {
		t.Fatalf("prepare provA: %v", err)
	}
	sessA.Runtime.Usage().Add("dfmodel", 800, 150, 0, 0)
	sessA.Runtime.Usage().Add("auto", 200, 50, 0, 0)

	gw, err := StartControlGateway(provA, sessA, "dfmodel", ControlOptions{
		LoadConfig:     func() (*provider.Config, error) { return cfg, nil },
		PrepareSession: providersession.Prepare,
		LogFilePath:    func() string { return "/tmp/gbx-display.log" },
	})
	if err != nil {
		t.Fatalf("StartControlGateway: %v", err)
	}
	defer gw.Close()

	if got := gw.DisplayModelName("dfmodel"); got != "DeepSeek-V4-Flash" {
		t.Fatalf("DisplayModelName(dfmodel) = %q, want DeepSeek-V4-Flash", got)
	}
	if got := gw.DisplayModelName("dfmodel[1m]"); got != "DeepSeek-V4-Flash" {
		t.Fatalf("DisplayModelName(dfmodel[1m]) = %q, want DeepSeek-V4-Flash", got)
	}
	if got := gw.DisplayModelName("auto"); got != "Auto" {
		t.Fatalf("DisplayModelName(auto) = %q, want Auto", got)
	}
	if got := gw.DisplayModelName("gpt-5"); got != "gpt-5" {
		t.Fatalf("DisplayModelName(gpt-5) = %q, want gpt-5", got)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	doJSON := func(method, path string, body []byte, dst any) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), method, gw.ControlBaseURL()+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+gw.APIKey())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s status = %d", method, path, resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			t.Fatal(err)
		}
	}

	// 1. /gbx/v1/usage exposes wrapped display name for DefaultModel.
	var usage UsageResponse
	doJSON(http.MethodGet, "/usage", nil, &usage)
	if usage.Provider.DefaultModel != "DeepSeek-V4-Flash" {
		t.Fatalf("usage.Provider.DefaultModel = %q, want DeepSeek-V4-Flash", usage.Provider.DefaultModel)
	}

	// 2. /gbx/v1/provider/switch keeps raw DefaultModel wire ID and populates DefaultModelName.
	var switched SwitchProviderResponse
	doJSON(http.MethodPost, "/provider/switch", []byte(`{"provider":"qoder-b","model":"cmodel","persist":false}`), &switched)
	if switched.DefaultModel != "cmodel" {
		t.Fatalf("SwitchProviderResponse.DefaultModel = %q, want raw wire ID cmodel", switched.DefaultModel)
	}
	if switched.DefaultModelName != "Sonus" {
		t.Fatalf("SwitchProviderResponse.DefaultModelName = %q, want Sonus", switched.DefaultModelName)
	}
	if switched.Provider.DefaultModel != "Sonus" {
		t.Fatalf("SwitchProviderResponse.Provider.DefaultModel = %q, want Sonus", switched.Provider.DefaultModel)
	}

	// 3. /gbx/v1/usage after switching reflects new active default model display name
	// and DisplayModelNameForProvider still resolves previous provider labels.
	var afterUsage UsageResponse
	doJSON(http.MethodGet, "/usage", nil, &afterUsage)
	if afterUsage.Provider.DefaultModel != "Sonus" {
		t.Fatalf("after switch usage.Provider.DefaultModel = %q, want Sonus", afterUsage.Provider.DefaultModel)
	}
	if got := gw.DisplayModelNameForProvider("qoder-a", "dfmodel"); got != "DeepSeek-V4-Flash" {
		t.Fatalf("DisplayModelNameForProvider(qoder-a, dfmodel) = %q, want DeepSeek-V4-Flash", got)
	}
}

func TestControlGatewayBuiltinMCPAndInProcessAPIs(t *testing.T) {
	fakeUpstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"dfmodel","object":"model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(fakeUpstreamA.Close)

	fakeUpstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"cmodel","object":"model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(fakeUpstreamB.Close)

	mcpSrv, err := mcpserver.New(mcpserver.Config{
		LockWorkspaces:       true,
		ComputerUseOnly:      true,
		ComputerUseOnlySet:   true,
		EnableComputerUse:    true,
		EnableComputerUseSet: true,
		Version:              "test-ctrl",
		Quiet:                true,
	})
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}
	defer mcpSrv.Close()

	provA := provider.Provider{
		Name:        "prov-a",
		Type:        "openai",
		Endpoint:    fakeUpstreamA.URL + "/v1",
		APIKey:      "key-a",
		Model:       "dfmodel",
		ModelLabels: map[string]string{"dfmodel": "DeepSeek-V4-Flash"},
	}
	provB := provider.Provider{
		Name:        "prov-b",
		Type:        "openai",
		Endpoint:    fakeUpstreamB.URL + "/v1",
		APIKey:      "key-b",
		Model:       "cmodel",
		ModelLabels: map[string]string{"cmodel": "Sonus"},
	}
	cfg := &provider.Config{
		ActiveProvider: "prov-a",
		Providers: map[string]provider.Provider{
			"prov-a": provA,
			"prov-b": provB,
		},
	}

	sessA, err := providersession.Prepare(t.Context(), provA)
	if err != nil {
		t.Fatalf("prepare provA: %v", err)
	}
	sessA.Runtime.Usage().Add("dfmodel", 500, 100, 0, 0)

	gw, err := StartControlGateway(provA, sessA, "dfmodel", ControlOptions{
		LoadConfig:     func() (*provider.Config, error) { return cfg, nil },
		PrepareSession: providersession.Prepare,
		MCPHandler:     mcpSrv.HTTPHandler(),
		LogFilePath:    func() string { return "/tmp/gbx-mcp-test.log" },
	})
	if err != nil {
		t.Fatalf("StartControlGateway: %v", err)
	}
	defer gw.Close()

	if !strings.HasPrefix(gw.BuiltinMCPURL(), "http://127.0.0.1:") || !strings.HasSuffix(gw.BuiltinMCPURL(), "/gbx/mcp") {
		t.Fatalf("BuiltinMCPURL = %q", gw.BuiltinMCPURL())
	}
	if gw.BuiltinMCPName() != "gbx-computer-use" {
		t.Fatalf("BuiltinMCPName = %q, want gbx-computer-use", gw.BuiltinMCPName())
	}

	client := &http.Client{Timeout: 5 * time.Second}
	// 1. Unauthenticated /gbx/mcp request is rejected with 401.
	unauthReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.BuiltinMCPURL(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	unauthResp, err := client.Do(unauthReq)
	if err != nil {
		t.Fatal(err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth /gbx/mcp status = %d, want 401", unauthResp.StatusCode)
	}

	// 2. Authenticated /gbx/mcp handles Streamable HTTP MCP initialize -> tools/list -> DELETE.
	initReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.BuiltinMCPURL(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	initReq.Header.Set("Authorization", "Bearer "+gw.APIKey())
	initResp, err := client.Do(initReq)
	if err != nil {
		t.Fatal(err)
	}
	sid := initResp.Header.Get("Mcp-Session-Id")
	initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK || sid == "" {
		t.Fatalf("auth /gbx/mcp initialize status=%d sid=%q", initResp.StatusCode, sid)
	}

	listReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.BuiltinMCPURL(), strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`))
	listReq.Header.Set("Authorization", "Bearer "+gw.APIKey())
	listReq.Header.Set("Mcp-Session-Id", sid)
	listResp, err := client.Do(listReq)
	if err != nil {
		t.Fatal(err)
	}
	var listBuf bytes.Buffer
	_, _ = listBuf.ReadFrom(listResp.Body)
	listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK || !strings.Contains(listBuf.String(), "ui_list_windows") {
		t.Fatalf("auth /gbx/mcp tools/list status=%d body=%s", listResp.StatusCode, listBuf.String())
	}

	// 3. In-process Go control APIs: Usage, Providers, SwitchProvider.
	usage := gw.Usage(context.Background(), false)
	if usage.Provider.Name != "prov-a" || usage.Provider.DefaultModel != "DeepSeek-V4-Flash" {
		t.Fatalf("in-process Usage = %+v", usage)
	}
	providers := gw.Providers(context.Background())
	if providers.Active != "prov-a" || len(providers.Providers) != 2 {
		t.Fatalf("in-process Providers = %+v", providers)
	}
	switched, err := gw.SwitchProvider(context.Background(), SwitchProviderRequest{
		Provider: "prov-b",
		Model:    "cmodel",
		Persist:  false,
	})
	if err != nil {
		t.Fatalf("in-process SwitchProvider: %v", err)
	}
	if switched.DefaultModel != "cmodel" || switched.DefaultModelName != "Sonus" || switched.Provider.Name != "prov-b" {
		t.Fatalf("unexpected SwitchProvider response: %+v", switched)
	}
	afterUsage := gw.Usage(context.Background(), false)
	if afterUsage.Provider.Name != "prov-b" || afterUsage.Provider.DefaultModel != "Sonus" {
		t.Fatalf("unexpected Usage after in-process SwitchProvider: %+v", afterUsage)
	}
}

func TestPrepareWithOptionsBuiltinMCPEnvAndScrubbing(t *testing.T) {
	fakeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m1","object":"model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(fakeUpstream.Close)

	prov := provider.Provider{
		Name:     "mcp-env-test",
		Type:     "openai",
		Endpoint: fakeUpstream.URL + "/v1",
		APIKey:   "key-1",
		Model:    "m1",
	}

	mcpSrv, err := mcpserver.New(mcpserver.Config{
		LockWorkspaces:       true,
		ComputerUseOnly:      true,
		ComputerUseOnlySet:   true,
		EnableComputerUse:    true,
		EnableComputerUseSet: true,
		Quiet:                true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mcpSrv.Close()

	// 1. With MCPHandler enabled and ambient stale GBX_BUILTIN_MCP_URL set: injects live URL & name.
	t.Setenv("GBX_BUILTIN_MCP_URL", "http://stale.invalid/mcp")
	t.Setenv("GBX_NO_COMPUTER_USE", "")
	launch, err := PrepareWithOptions(t.Context(), "/usr/bin/true", prov, PrepareOptions{
		EnableControl:  true,
		MCPHandler:     mcpSrv.HTTPHandler(),
		BuiltinMCPName: "gbx-computer-use",
	})
	if err != nil {
		t.Fatalf("PrepareWithOptions(with MCP): %v", err)
	}
	defer launch.Close()
	gotEnv := controlEnvMap(launch.Env)
	if gotEnv["GBX_BUILTIN_MCP_URL"] != launch.Control.BuiltinMCPURL() || gotEnv["GBX_BUILTIN_MCP_URL"] == "" {
		t.Fatalf("GBX_BUILTIN_MCP_URL = %q, want %q", gotEnv["GBX_BUILTIN_MCP_URL"], launch.Control.BuiltinMCPURL())
	}
	if gotEnv["GBX_BUILTIN_MCP_NAME"] != "gbx-computer-use" {
		t.Fatalf("GBX_BUILTIN_MCP_NAME = %q, want gbx-computer-use", gotEnv["GBX_BUILTIN_MCP_NAME"])
	}

	// 2. With GBX_NO_COMPUTER_USE=1: scrubs ambient GBX_BUILTIN_MCP_URL and omits both.
	t.Setenv("GBX_NO_COMPUTER_USE", "1")
	disabledLaunch, err := PrepareWithOptions(t.Context(), "/usr/bin/true", prov, PrepareOptions{
		EnableControl:  true,
		MCPHandler:     mcpSrv.HTTPHandler(),
		BuiltinMCPName: "gbx-computer-use",
	})
	if err != nil {
		t.Fatalf("PrepareWithOptions(no CUA): %v", err)
	}
	defer disabledLaunch.Close()
	disabledEnv := controlEnvMap(disabledLaunch.Env)
	if disabledEnv["GBX_BUILTIN_MCP_URL"] != "" || disabledEnv["GBX_BUILTIN_MCP_NAME"] != "" {
		t.Fatalf("expected builtin MCP env suppressed when GBX_NO_COMPUTER_USE=1, got url=%q name=%q", disabledEnv["GBX_BUILTIN_MCP_URL"], disabledEnv["GBX_BUILTIN_MCP_NAME"])
	}

	// 3. Without MCPHandler: scrubs ambient GBX_BUILTIN_MCP_URL.
	t.Setenv("GBX_NO_COMPUTER_USE", "")
	plainLaunch, err := PrepareWithOptions(t.Context(), "/usr/bin/true", prov, PrepareOptions{
		EnableControl: true,
	})
	if err != nil {
		t.Fatalf("PrepareWithOptions(no MCP): %v", err)
	}
	defer plainLaunch.Close()
	plainEnv := controlEnvMap(plainLaunch.Env)
	if plainEnv["GBX_BUILTIN_MCP_URL"] != "" || plainEnv["GBX_BUILTIN_MCP_NAME"] != "" {
		t.Fatalf("expected ambient GBX_BUILTIN_MCP_URL scrubbed when no MCPHandler, got url=%q name=%q", plainEnv["GBX_BUILTIN_MCP_URL"], plainEnv["GBX_BUILTIN_MCP_NAME"])
	}
}

func controlEnvMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}

func TestControlGatewayHelperModelRoutingAndAPI(t *testing.T) {
	var seenModels []string
	var mu sync.Mutex
	fakeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"main-m","object":"model"},{"id":"cheap-m","object":"model"},{"id":"compact-m","object":"model"},{"id":"sub-m","object":"model"}]}`))
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			model, _ := body["model"].(string)
			mu.Lock()
			seenModels = append(seenModels, model)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":10}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fakeUpstream.Close)

	prov := provider.Provider{
		Name:        "helper-prov",
		Type:        "openai",
		Endpoint:    fakeUpstream.URL + "/v1",
		APIKey:      "key-helper",
		Model:       "main-m,cheap-m,compact-m,sub-m",
		HelperModel: "cheap-m",
		HelperModels: map[string]string{
			"compact": "compact-m",
		},
		ModelLabels: map[string]string{
			"main-m":    "Main Model",
			"cheap-m":   "Cheap Flash",
			"compact-m": "Compact Mini",
			"sub-m":     "Subagent Fast",
		},
	}
	cfg := &provider.Config{
		ActiveProvider: "helper-prov",
		Providers:      map[string]provider.Provider{"helper-prov": prov},
	}
	sess, err := providersession.Prepare(t.Context(), prov)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	gw, err := StartControlGateway(prov, sess, "main-m", ControlOptions{
		LoadConfig: func() (*provider.Config, error) { return cfg, nil },
		UpdateConfig: func(fn func(*provider.Config) error) error {
			return fn(cfg)
		},
		PrepareSession: providersession.Prepare,
	})
	if err != nil {
		t.Fatalf("StartControlGateway: %v", err)
	}
	defer gw.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	postResponses := func(role string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.Endpoint()+"/responses", strings.NewReader(`{"model":"main-m","input":"hi","stream":false}`))
		req.Header.Set("Authorization", "Bearer "+gw.APIKey())
		req.Header.Set("Content-Type", "application/json")
		if role != "" {
			req.Header.Set("x-gbx-role", role)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			var b bytes.Buffer
			_, _ = b.ReadFrom(resp.Body)
			t.Fatalf("role %q status=%d body=%s", role, resp.StatusCode, b.String())
		}
	}

	// 1. Verify role rewriting rules:
	// - main: NEVER rewritten -> main-m
	// - summary: inherits HelperModel -> cheap-m
	// - compact: uses explicit HelperModels["compact"] -> compact-m
	// - classifier: inherits HelperModel -> cheap-m
	// - subagent: NEVER inherits global HelperModel -> main-m
	postResponses("main")
	postResponses("summary")
	postResponses("compact")
	postResponses("classifier")
	postResponses("subagent")

	wantModels := []string{"main-m", "cheap-m", "compact-m", "cheap-m", "main-m"}
	mu.Lock()
	gotModels := append([]string(nil), seenModels...)
	seenModels = nil
	mu.Unlock()
	if len(gotModels) != len(wantModels) {
		t.Fatalf("seenModels = %v, want %v", gotModels, wantModels)
	}
	for i := range wantModels {
		if gotModels[i] != wantModels[i] {
			t.Fatalf("role call %d routed to %q, want %q (all=%v)", i, gotModels[i], wantModels[i], gotModels)
		}
	}

	// 2. GET /gbx/v1/helper-model returns all 4 roles with display names and inherited flags.
	getReq, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, gw.ControlBaseURL()+"/helper-model", nil)
	getReq.Header.Set("Authorization", "Bearer "+gw.APIKey())
	getResp, err := client.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	var helperState HelperModelResponse
	if err := json.NewDecoder(getResp.Body).Decode(&helperState); err != nil {
		getResp.Body.Close()
		t.Fatal(err)
	}
	getResp.Body.Close()
	if helperState.HelperModel != "cheap-m" || helperState.HelperModelName != "Cheap Flash" {
		t.Fatalf("unexpected helper model header: %+v", helperState)
	}
	if s := helperState.Roles["summary"]; s.Model != "cheap-m" || s.ModelName != "Cheap Flash" || !s.Inherited {
		t.Fatalf("unexpected summary role: %+v", s)
	}
	if c := helperState.Roles["compact"]; c.Model != "compact-m" || c.ModelName != "Compact Mini" || c.Inherited {
		t.Fatalf("unexpected compact role: %+v", c)
	}
	if sub := helperState.Roles["subagent"]; sub.Model != "" || sub.Inherited {
		t.Fatalf("expected empty uninherited subagent role, got %+v", sub)
	}

	// 3. POST /gbx/v1/helper-model sets explicit subagent override using display name and persists it.
	setReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.ControlBaseURL()+"/helper-model",
		strings.NewReader(`{"role":"subagent","model":"Subagent Fast","persist":true}`))
	setReq.Header.Set("Authorization", "Bearer "+gw.APIKey())
	setResp, err := client.Do(setReq)
	if err != nil {
		t.Fatal(err)
	}
	var setOut HelperModelResponse
	if err := json.NewDecoder(setResp.Body).Decode(&setOut); err != nil {
		setResp.Body.Close()
		t.Fatal(err)
	}
	setResp.Body.Close()
	if setResp.StatusCode != http.StatusOK || !setOut.Persisted || setOut.Roles["subagent"].Model != "sub-m" || setOut.Roles["subagent"].ModelName != "Subagent Fast" {
		t.Fatalf("unexpected set subagent response: status=%d body=%+v", setResp.StatusCode, setOut)
	}
	if cfg.Providers["helper-prov"].HelperModels["subagent"] != "sub-m" {
		t.Fatalf("persisted config HelperModels = %+v", cfg.Providers["helper-prov"].HelperModels)
	}

	// Now subagent requests rewrite to sub-m!
	postResponses("subagent")
	mu.Lock()
	gotSub := append([]string(nil), seenModels...)
	mu.Unlock()
	if len(gotSub) != 1 || gotSub[0] != "sub-m" {
		t.Fatalf("expected subagent routed to sub-m after explicit binding, got %v", gotSub)
	}

	// Invalid role returns 400.
	badReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.ControlBaseURL()+"/helper-model",
		strings.NewReader(`{"role":"main","model":"cheap-m"}`))
	badReq.Header.Set("Authorization", "Bearer "+gw.APIKey())
	badResp, err := client.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid role status = %d, want 400", badResp.StatusCode)
	}

	// Clear global helper model with persist=true.
	clearReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.ControlBaseURL()+"/helper-model",
		strings.NewReader(`{"clear":true,"persist":true}`))
	clearReq.Header.Set("Authorization", "Bearer "+gw.APIKey())
	clearResp, err := client.Do(clearReq)
	if err != nil {
		t.Fatal(err)
	}
	var cleared HelperModelResponse
	if err := json.NewDecoder(clearResp.Body).Decode(&cleared); err != nil {
		clearResp.Body.Close()
		t.Fatal(err)
	}
	clearResp.Body.Close()
	if cleared.HelperModel != "" || cfg.Providers["helper-prov"].HelperModel != "" || cleared.Roles["summary"].Model != "" {
		t.Fatalf("expected cleared global helper model, got resp=%+v cfg=%q", cleared, cfg.Providers["helper-prov"].HelperModel)
	}
}

func TestControlGatewayStatusRetryHeadersAndLogAPI(t *testing.T) {
	var mode atomic.Int32
	var retryHits atomic.Int32
	fakeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m1","object":"model"}]}`))
		case "/v1/chat/completions":
			switch mode.Load() {
			case 0: // Success with 80% prompt cache hit (200 fresh + 800 cached = 1000 prompt tokens).
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":800}}}`))
			case 1: // Quota exceeded 429.
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}`))
			case 2: // Auth expired 401.
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"invalid_api_key","message":"expired"}}`))
			case 3: // Transient 503 on first attempt, then 200 OK on retry.
				if retryHits.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":{"message":"transient overload"}}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"c-retry","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":10}}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fakeUpstream.Close)

	provA := provider.Provider{Name: "prov-a", Type: "openai", Endpoint: fakeUpstream.URL + "/v1", APIKey: "sk-a", Model: "m1"}
	provB := provider.Provider{Name: "prov-b", Type: "openai", Endpoint: fakeUpstream.URL + "/v1", APIKey: "sk-b", Model: "m1"}
	provC := provider.Provider{Name: "prov-c", Type: "openai", Endpoint: fakeUpstream.URL + "/v1", APIKey: "sk-c", Model: "m1"}
	cfg := &provider.Config{
		ActiveProvider: "prov-a",
		Providers: map[string]provider.Provider{
			"prov-a": provA,
			"prov-b": provB,
			"prov-c": provC,
		},
	}

	sess, err := providersession.Prepare(t.Context(), provA)
	if err != nil {
		t.Fatal(err)
	}

	var logMu sync.Mutex
	curLogLevel := "off"
	curLogPath := ""
	gw, err := StartControlGateway(provA, sess, "m1", ControlOptions{
		LoadConfig:     func() (*provider.Config, error) { return cfg, nil },
		PrepareSession: providersession.Prepare,
		RuntimeLogPath: "/tmp/fake-gbx-runtime-session.log",
		GetLogState: func() (string, string) {
			logMu.Lock()
			defer logMu.Unlock()
			return curLogLevel, curLogPath
		},
		SetLogLevel: func(level string) (string, string, error) {
			logMu.Lock()
			defer logMu.Unlock()
			curLogLevel = level
			if level == "off" {
				curLogPath = ""
			} else {
				curLogPath = "/tmp/fake-gbx-session.log"
			}
			return curLogLevel, curLogPath, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()

	client := &http.Client{Timeout: 5 * time.Second}

	// 1. Successful call emits NO proxy X-GBX-Cache-Hit-Pct header and /gbx/v1/usage omits proxy session tokens.
	req1, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.Endpoint()+"/responses", strings.NewReader(`{"model":"m1","input":"hi","stream":false}`))
	req1.Header.Set("Authorization", "Bearer "+gw.APIKey())
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("call 1 status = %d", resp1.StatusCode)
	}
	if gotHdr := resp1.Header.Get("X-GBX-Cache-Hit-Pct"); gotHdr != "" {
		t.Fatalf("X-GBX-Cache-Hit-Pct = %q, want empty (token/cache accounting moved to runtime)", gotHdr)
	}

	getStatus := func() ProxyStatusResponse {
		t.Helper()
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, gw.ControlBaseURL()+"/status", nil)
		req.Header.Set("Authorization", "Bearer "+gw.APIKey())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out ProxyStatusResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	st := getStatus()
	if st.Provider != "prov-a" || st.Status.State != oauthproxy.ProxyStateIdle || st.Status.LastErrorKind != "" {
		t.Fatalf("unexpected idle status: %+v", st)
	}
	if len(st.SuggestedProviders) != 0 {
		t.Fatalf("expected no suggested_providers when healthy, got %v", st.SuggestedProviders)
	}
	usage := gw.Usage(context.Background(), false)
	if usage.ProxyStatus == nil || usage.ProxyStatus.State != oauthproxy.ProxyStateIdle {
		t.Fatalf("expected UsageResponse.ProxyStatus populated, got %+v", usage.ProxyStatus)
	}
	usageJSON, _ := json.Marshal(usage)
	if strings.Contains(string(usageJSON), `"session"`) || strings.Contains(string(usageJSON), `"last_cache_hit_pct"`) || strings.Contains(string(usageJSON), `"session_cache_hit_pct"`) {
		t.Fatalf("UsageResponse leaked removed proxy token/cache fields: %s", usageJSON)
	}

	// 2. Quota 429 sets quota_exceeded and suggests prov-b, prov-c (excluding active prov-a).
	mode.Store(1)
	req2, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.Endpoint()+"/responses", strings.NewReader(`{"model":"m1","input":"hi","stream":false}`))
	req2.Header.Set("Authorization", "Bearer "+gw.APIKey())
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	stQuota := getStatus()
	if stQuota.Status.State != oauthproxy.ProxyStateQuotaExceeded || stQuota.Status.LastErrorKind != oauthproxy.ProxyErrorQuotaExceeded || stQuota.Status.RetryAfterSec != 30 {
		t.Fatalf("unexpected quota error status: %+v", stQuota)
	}
	if len(stQuota.SuggestedProviders) != 2 || stQuota.SuggestedProviders[0] != "prov-b" || stQuota.SuggestedProviders[1] != "prov-c" {
		t.Fatalf("suggested_providers = %v, want [prov-b prov-c]", stQuota.SuggestedProviders)
	}

	// 3. Auth 401 sets auth_expired.
	mode.Store(2)
	req3, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.Endpoint()+"/responses", strings.NewReader(`{"model":"m1","input":"hi","stream":false}`))
	req3.Header.Set("Authorization", "Bearer "+gw.APIKey())
	resp3, err := client.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	stAuth := getStatus()
	if stAuth.Status.State != oauthproxy.ProxyStateAuthExpired || stAuth.Status.LastErrorKind != oauthproxy.ProxyErrorAuthExpired {
		t.Fatalf("unexpected auth error status: %+v", stAuth)
	}

	// Switching provider clears stale LastErrorKind.
	if _, err := gw.SwitchProvider(context.Background(), SwitchProviderRequest{Provider: "prov-b"}); err != nil {
		t.Fatalf("SwitchProvider: %v", err)
	}
	stSwitched := getStatus()
	if stSwitched.Provider != "prov-b" || stSwitched.Status.LastErrorKind != "" || stSwitched.Status.State != oauthproxy.ProxyStateIdle {
		t.Fatalf("expected clean status after switch, got %+v", stSwitched)
	}

	// 3b. Transient upstream 503 retries once and attaches X-GBX-Retry-Count: 1 header.
	mode.Store(3)
	reqRetry, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.Endpoint()+"/responses", strings.NewReader(`{"model":"m1","input":"retry me","stream":false}`))
	reqRetry.Header.Set("Authorization", "Bearer "+gw.APIKey())
	respRetry, err := client.Do(reqRetry)
	if err != nil {
		t.Fatal(err)
	}
	respRetry.Body.Close()
	if respRetry.StatusCode != http.StatusOK {
		t.Fatalf("retried call status = %d, want 200", respRetry.StatusCode)
	}
	if gotRetry := respRetry.Header.Get("X-GBX-Retry-Count"); gotRetry != "1" {
		t.Fatalf("X-GBX-Retry-Count = %q, want 1 (attempts=%d)", gotRetry, retryHits.Load())
	}

	// 4. Dynamic /gbx/v1/log GET and POST (on -> debug, info, off, invalid -> 400).
	logReq := func(method, body string) (*http.Response, LogStateResponse) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req, _ := http.NewRequestWithContext(context.Background(), method, gw.ControlBaseURL()+"/log", reader)
		req.Header.Set("Authorization", "Bearer "+gw.APIKey())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out LogStateResponse
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return resp, out
	}

	r0, l0 := logReq(http.MethodGet, "")
	if r0.StatusCode != http.StatusOK || l0.Level != "off" || l0.Path != "" || l0.RuntimePath != "/tmp/fake-gbx-runtime-session.log" {
		t.Fatalf("initial /log = %d %+v", r0.StatusCode, l0)
	}
	rOn, lOn := logReq(http.MethodPost, `{"level":"on"}`)
	if rOn.StatusCode != http.StatusOK || lOn.Level != "debug" || lOn.Path != "/tmp/fake-gbx-session.log" || lOn.RuntimePath != "/tmp/fake-gbx-runtime-session.log" {
		t.Fatalf("POST /log on = %d %+v", rOn.StatusCode, lOn)
	}
	rInfo, lInfo := logReq(http.MethodPost, `{"level":"info"}`)
	if rInfo.StatusCode != http.StatusOK || lInfo.Level != "info" || lInfo.Path == "" {
		t.Fatalf("POST /log info = %d %+v", rInfo.StatusCode, lInfo)
	}
	rOff, lOff := logReq(http.MethodPost, `{"level":"off"}`)
	if rOff.StatusCode != http.StatusOK || lOff.Level != "off" || lOff.Path != "" {
		t.Fatalf("POST /log off = %d %+v", rOff.StatusCode, lOff)
	}
	rBad, _ := logReq(http.MethodPost, `{"level":"verbose"}`)
	if rBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /log invalid status = %d, want 400", rBad.StatusCode)
	}

	// Verify LogStateResponse omits runtime_path when RuntimeLogPath is empty.
	rawEmpty, err := json.Marshal(LogStateResponse{Level: "info", Path: "/tmp/fake.log"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawEmpty), "runtime_path") {
		t.Fatalf("expected empty RuntimePath to be omitted from JSON, got %s", rawEmpty)
	}
}

func TestModelOptionCapabilitiesContextWindowAndModalities(t *testing.T) {
	prov := provider.Provider{
		Name:          "caps-prov",
		Type:          "openai",
		Model:         "vision-256k,long-1m[1m],preset-model",
		ContextPreset: provider.ContextPresetNameBalanced500K,
	}
	live := discoveredProviderCatalog{
		models: []string{"vision-256k", "long-1m[1m]", "preset-model"},
		details: map[string]protocol.ModelInfo{
			"vision-256k": {
				ID:              "vision-256k",
				DisplayName:     "Vision 256K",
				ContextWindow:   256000,
				InputModalities: []string{"text", "image"},
			},
		},
	}
	opts := buildProviderModelOptions(prov, "long-1m", live, nil)
	byID := make(map[string]ModelOption, len(opts))
	for _, opt := range opts {
		byID[opt.ID] = opt
	}

	if v := byID["vision-256k"]; v.ContextWindow != 256000 || v.CompactThresholdPct != 0.85 || len(v.InputModalities) != 2 || v.InputModalities[1] != "image" {
		t.Fatalf("unexpected vision-256k capabilities: %+v", v)
	}
	// Even when defaultModel stripped [1m], hasOneM preserves 1_000_000 window!
	if m := byID["long-1m"]; m.ContextWindow != 1_000_000 || m.CompactThresholdPct != 0.85 {
		t.Fatalf("unexpected long-1m capabilities: %+v", m)
	}
	if pOpt := byID["preset-model"]; pOpt.ContextWindow != 500_000 || pOpt.CompactThresholdPct != 0.85 {
		t.Fatalf("unexpected balanced-500k preset capabilities: %+v", pOpt)
	}
}

func TestControlGatewayHotSwitchPreservesProviderDisplayNamesWithoutProxyUsage(t *testing.T) {
	fakeQoder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"dfmodel","name":"DeepSeek-Flash","object":"model"},{"id":"auto","name":"Auto","object":"model"}]}`))
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"q1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1200,"completion_tokens":300}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fakeQoder.Close)

	fakeCC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"deepseek-v4.1-flash","object":"model"},{"id":"auto","object":"model"}]}`))
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2400,"completion_tokens":600}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fakeCC.Close)

	provQoder := provider.Provider{
		Name:        "qoder-demo",
		Type:        "openai",
		Endpoint:    fakeQoder.URL + "/v1",
		APIKey:      "key-qoder",
		Model:       "dfmodel,auto",
		ModelLabels: map[string]string{"dfmodel": "DeepSeek-Flash", "auto": "Auto"},
	}
	provCC := provider.Provider{
		Name:     "cc",
		Type:     "openai",
		Endpoint: fakeCC.URL + "/v1",
		APIKey:   "key-cc",
		Model:    "deepseek-v4.1-flash,auto",
	}
	cfg := &provider.Config{
		ActiveProvider: "qoder-demo",
		Providers: map[string]provider.Provider{
			"qoder-demo": provQoder,
			"cc":         provCC,
		},
	}

	sess, err := providersession.Prepare(t.Context(), provQoder)
	if err != nil {
		t.Fatalf("prepare qoder-demo: %v", err)
	}
	gw, err := StartControlGateway(provQoder, sess, "dfmodel", ControlOptions{
		LoadConfig:     func() (*provider.Config, error) { return cfg, nil },
		PrepareSession: providersession.Prepare,
	})
	if err != nil {
		t.Fatalf("StartControlGateway: %v", err)
	}
	defer gw.Close()

	// Hot-switch to cc.
	if _, err := gw.SwitchProvider(context.Background(), SwitchProviderRequest{Provider: "cc"}); err != nil {
		t.Fatalf("SwitchProvider(cc): %v", err)
	}

	// Per-provider display-name lookup keeps qoder-demo and cc strictly isolated.
	if got := gw.DisplayModelNameForProvider("qoder-demo", "dfmodel"); got != "DeepSeek-Flash" {
		t.Fatalf("DisplayModelNameForProvider(qoder-demo, dfmodel) = %q, want DeepSeek-Flash", got)
	}
	if got := gw.DisplayModelNameForProvider("qoder-demo", "auto"); got != "Auto" {
		t.Fatalf("DisplayModelNameForProvider(qoder-demo, auto) = %q, want Auto", got)
	}
	if got := gw.DisplayModelNameForProvider("cc", "auto"); got != "auto" {
		t.Fatalf("DisplayModelNameForProvider(cc, auto) = %q, want auto (no cross-provider label leak)", got)
	}

	// GET /gbx/v1/usage omits proxy-intercepted session tokens.
	client := &http.Client{Timeout: 5 * time.Second}
	usageReq, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, gw.ControlBaseURL()+"/usage", nil)
	usageReq.Header.Set("Authorization", "Bearer "+gw.APIKey())
	usageResp, err := client.Do(usageReq)
	if err != nil {
		t.Fatal(err)
	}
	defer usageResp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(usageResp.Body)
	if strings.Contains(buf.String(), `"session":`) {
		t.Fatalf("GET /gbx/v1/usage must not contain session field: %s", buf.String())
	}
}
