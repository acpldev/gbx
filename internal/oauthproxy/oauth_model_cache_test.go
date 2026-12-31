package oauthproxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestQoderOAuthModelDiskCacheFreshHitStaleRevalidateAndForceRefresh(t *testing.T) {
	home := t.TempDir()
	cfgDir := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_CONFIG_DIR", cfgDir)
	t.Setenv("GBX_OAUTH_MODEL_CACHE", "")
	t.Setenv("GBX_REFRESH_MODELS", "")

	var clockMu sync.Mutex
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	origNow := oauthModelCacheNow
	oauthModelCacheNow = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	t.Cleanup(func() { oauthModelCacheNow = origNow })
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	authDir, err := ensureAuthDir()
	if err != nil {
		t.Fatal(err)
	}
	credFile := "qoder-cache.json"
	rawCred, _ := json.Marshal(map[string]any{
		"type": ProviderQoder, "access_token": "SECRET_ACCESS_TOKEN_XYZ", "refresh_token": "SECRET_REFRESH_TOKEN_XYZ",
		"user_id": "user-cache-1", "machine_id": "machine-cache-1", "email": "private-user@example.test",
		"expires_at": time.Now().Add(2 * time.Hour).Format(time.RFC3339),
	})
	if err := os.WriteFile(filepath.Join(authDir, credFile), rawCred, 0o600); err != nil {
		t.Fatal(err)
	}

	var hits atomic.Int32
	var catalogMu sync.Mutex
	catalogPayload := map[string]any{"chat": []any{
		map[string]any{
			"key": "efficient", "enable": true, "display_name": "Qoder Efficient",
			"max_input_tokens": 180000, "max_output_tokens": 16384, "price_factor": 0.25,
			"is_vl": true, "source": "system",
		},
		map[string]any{
			"key": "kmodel_latest", "enable": true, "display_name": "Kimi Pro",
			"max_input_tokens": 256000, "max_output_tokens": 32768, "price_factor": 1.0,
			"is_reasoning": true, "is_vl": true, "source": "system",
			"thinking_config": map[string]any{"enabled": map[string]any{"efforts": map[string]any{
				"low": map[string]any{}, "high": map[string]any{"is_default": true}, "max": map[string]any{},
			}}},
		},
	}}
	blockRefresh := make(chan struct{})
	refreshStarted := make(chan struct{}, 1)
	var gateRefresh atomic.Bool

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/algo/api/v2/model/list" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		if gateRefresh.Load() {
			select {
			case refreshStarted <- struct{}{}:
			default:
			}
			select {
			case <-blockRefresh:
			case <-r.Context().Done():
				return
			}
		}
		catalogMu.Lock()
		payload := catalogPayload
		catalogMu.Unlock()
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer server.Close()

	origAPI, origCenter := qoderAPIBaseURL, qoderCenterBaseURL
	qoderAPIBaseURL, qoderCenterBaseURL = server.URL, server.URL
	t.Cleanup(func() { qoderAPIBaseURL, qoderCenterBaseURL = origAPI, origCenter })

	// 1. Cold start fetches live catalog and writes cache under GBX_CONFIG_DIR.
	rt1, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatalf("cold StartOAuth: %v", err)
	}
	rt1.Stop()
	if got := hits.Load(); got != 1 {
		t.Fatalf("cold start upstream hits = %d, want 1", got)
	}

	cacheDir := filepath.Join(cfgDir, "cache", oauthModelCacheDirName)
	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 cache file in %s, entries=%v err=%v", cacheDir, entries, err)
	}
	// Ensure real HOME cache dir was not written when GBX_CONFIG_DIR is set.
	if _, statErr := os.Stat(filepath.Join(home, ".gbx", "cache", oauthModelCacheDirName)); !os.IsNotExist(statErr) {
		t.Fatalf("unexpected write to HOME cache when GBX_CONFIG_DIR is set: %v", statErr)
	}
	cacheFilePath := filepath.Join(cacheDir, entries[0].Name())
	info, err := os.Stat(cacheFilePath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("cache file mode = %o, want 0600", mode)
		}
	}
	cacheBytes, err := os.ReadFile(cacheFilePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET_ACCESS_TOKEN_XYZ", "SECRET_REFRESH_TOKEN_XYZ", "private-user@example.test"} {
		if strings.Contains(string(cacheBytes), secret) {
			t.Fatalf("cache file leaked sensitive value %q", secret)
		}
	}

	// 2. Warm start within fresh TTL (5m) returns cached catalog with zero network calls.
	advanceClock(5 * time.Minute)
	rt2, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatalf("warm StartOAuth: %v", err)
	}
	if got := hits.Load(); got != 1 {
		rt2.Stop()
		t.Fatalf("warm start unexpectedly hit upstream: hits=%d, want 1", got)
	}
	if !slices.Equal(rt2.Models(), []string{"efficient", "kmodel_latest"}) {
		rt2.Stop()
		t.Fatalf("warm cached models = %v, want [efficient kmodel_latest]", rt2.Models())
	}
	details := rt2.ModelDetails()
	if !details["efficient"].ReasoningKnown || len(details["efficient"].ReasoningLevels) != 0 {
		rt2.Stop()
		t.Fatalf("cached efficient details lost reasoning metadata: %+v", details["efficient"])
	}
	if details["kmodel_latest"].DefaultReasoningLevel != "high" || len(details["kmodel_latest"].ReasoningLevels) != 3 {
		rt2.Stop()
		t.Fatalf("cached kmodel_latest details lost effort rungs: %+v", details["kmodel_latest"])
	}
	if details["efficient"].RateMultiplier == nil || *details["efficient"].RateMultiplier != 0.25 {
		rt2.Stop()
		t.Fatalf("cached efficient rate multiplier lost: %+v", details["efficient"])
	}
	rt2.Stop()

	// 3. Stale-while-revalidate (20m > 15m freshTTL, < 2h maxStaleTTL): startup returns
	// immediately even while upstream refresh is blocked, then background refresh updates live runtime & disk.
	advanceClock(15 * time.Minute)
	catalogMu.Lock()
	catalogPayload = map[string]any{"chat": []any{
		map[string]any{"key": "qmodel_v2", "enable": true, "display_name": "QModel V2", "max_input_tokens": 200000, "source": "system"},
	}}
	catalogMu.Unlock()
	gateRefresh.Store(true)

	startTime := time.Now()
	rt3, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatalf("stale StartOAuth: %v", err)
	}
	if elapsed := time.Since(startTime); elapsed > 2*time.Second {
		rt3.Stop()
		t.Fatalf("stale start blocked on background refresh (%s)", elapsed)
	}
	if !slices.Equal(rt3.Models(), []string{"efficient", "kmodel_latest"}) {
		rt3.Stop()
		t.Fatalf("stale start models = %v, want cached [efficient kmodel_latest]", rt3.Models())
	}
	select {
	case <-refreshStarted:
	case <-time.After(3 * time.Second):
		rt3.Stop()
		t.Fatal("background refresh did not start for stale cache")
	}
	close(blockRefresh)
	gateRefresh.Store(false)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if slices.Equal(rt3.Models(), []string{"qmodel_v2"}) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !slices.Equal(rt3.Models(), []string{"qmodel_v2"}) {
		rt3.Stop()
		t.Fatalf("background refresh did not update live runtime models: got %v", rt3.Models())
	}
	rt3.Stop()
	if hits.Load() != 2 {
		t.Fatalf("hits after stale background refresh = %d, want 2", hits.Load())
	}

	// 4. Explicit force refresh via StartOptions.ForceModelRefresh bypasses fresh cache.
	rt4, err := StartProvider(context.Background(), StartOptions{
		OAuthProvider:          ProviderQoder,
		OAuthAccountCredential: credFile,
		ForceModelRefresh:      true,
	})
	if err != nil {
		t.Fatalf("forced StartProvider: %v", err)
	}
	rt4.Stop()
	if hits.Load() != 3 {
		t.Fatalf("ForceModelRefresh hits = %d, want 3", hits.Load())
	}

	// 5. Env opt-out GBX_OAUTH_MODEL_CACHE=0 bypasses cache.
	t.Setenv("GBX_OAUTH_MODEL_CACHE", "0")
	rt5, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatalf("disabled-cache StartOAuth: %v", err)
	}
	rt5.Stop()
	if hits.Load() != 4 {
		t.Fatalf("GBX_OAUTH_MODEL_CACHE=0 hits = %d, want 4", hits.Load())
	}
}

func TestOAuthModelDiskCacheExpiredFallbackAndCorruptRecovery(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_CONFIG_DIR", "")
	t.Setenv("GBX_OAUTH_MODEL_CACHE", "")
	t.Setenv("GBX_REFRESH_MODELS", "")

	var clockMu sync.Mutex
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	origNow := oauthModelCacheNow
	oauthModelCacheNow = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	t.Cleanup(func() { oauthModelCacheNow = origNow })

	authDir, err := ensureAuthDir()
	if err != nil {
		t.Fatal(err)
	}
	credFile := "qoder-expired.json"
	rawCred, _ := json.Marshal(map[string]any{
		"type": ProviderQoder, "access_token": "tok", "refresh_token": "ref",
		"user_id": "user-exp", "machine_id": "m-exp",
		"expires_at": time.Now().Add(2 * time.Hour).Format(time.RFC3339),
	})
	if err := os.WriteFile(filepath.Join(authDir, credFile), rawCred, 0o600); err != nil {
		t.Fatal(err)
	}

	var failUpstream atomic.Bool
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/algo/api/v2/model/list" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		if failUpstream.Load() {
			http.Error(w, "upstream unavailable", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"chat": []any{
			map[string]any{"key": "acct_model_1", "enable": true, "display_name": "Account Model 1", "max_input_tokens": 180000, "source": "system"},
		}})
	}))
	defer server.Close()

	origAPI, origCenter := qoderAPIBaseURL, qoderCenterBaseURL
	qoderAPIBaseURL, qoderCenterBaseURL = server.URL, server.URL
	t.Cleanup(func() { qoderAPIBaseURL, qoderCenterBaseURL = origAPI, origCenter })

	// Cold start populates ~/.gbx/cache/oauth-models/ under isolated HOME.
	rt1, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatal(err)
	}
	rt1.Stop()
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}

	// Expire beyond maxStaleTTL (3h) while upstream fails: should attempt sync fetch,
	// fail, and serve expired cached account catalog with ModelCatalogIsStale() == true.
	clockMu.Lock()
	now = now.Add(3 * time.Hour)
	clockMu.Unlock()
	failUpstream.Store(true)

	rt2, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		rt2.Stop()
		t.Fatalf("expected sync retry after maxStaleTTL: hits=%d, want 2", hits.Load())
	}
	if !rt2.ModelCatalogIsStale() || rt2.ModelCatalogIsFallback() {
		rt2.Stop()
		t.Fatalf("stale=%t fallback=%t, want stale=true fallback=false", rt2.ModelCatalogIsStale(), rt2.ModelCatalogIsFallback())
	}
	if !slices.Equal(rt2.Models(), []string{"acct_model_1"}) {
		rt2.Stop()
		t.Fatalf("expired fallback models = %v, want [acct_model_1]", rt2.Models())
	}
	rt2.Stop()

	// Corrupt cache file is treated as miss and healed on next successful fetch.
	cacheDir, err := oauthModelCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 cache file, entries=%v err=%v", entries, err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, entries[0].Name()), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	failUpstream.Store(false)
	rt3, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatal(err)
	}
	rt3.Stop()
	if hits.Load() != 3 {
		t.Fatalf("corrupt cache should force sync fetch: hits=%d, want 3", hits.Load())
	}

	// Next warm start hits the healed cache without hitting upstream.
	rt4, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatal(err)
	}
	rt4.Stop()
	if hits.Load() != 3 {
		t.Fatalf("healed cache should serve warm hit: hits=%d, want 3", hits.Load())
	}

	// ClearOAuthModelCache invalidates the backend's disk cache.
	if err := ClearOAuthModelCache(ProviderQoder); err != nil {
		t.Fatal(err)
	}
	rt5, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatal(err)
	}
	rt5.Stop()
	if hits.Load() != 4 {
		t.Fatalf("after ClearOAuthModelCache hits = %d, want 4", hits.Load())
	}
}

func TestCodexXaiCursorAndKiroOAuthModelDiskCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_CONFIG_DIR", filepath.Join(home, "gbx-cfg"))
	t.Setenv("GBX_OAUTH_MODEL_CACHE", "")
	t.Setenv("GBX_REFRESH_MODELS", "")

	authDir, err := ensureAuthDir()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("codex_legacy", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/models") {
				hits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"models": []any{map[string]any{"slug": "gpt-6-cached", "visibility": "list", "display_name": "GPT 6 Cached"}},
				})
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()
		origBase := codexOAuthBaseURL
		codexOAuthBaseURL = srv.URL
		t.Cleanup(func() { codexOAuthBaseURL = origBase })

		credFile := "codex-cache.json"
		raw, _ := json.Marshal(map[string]any{
			"type": "codex", "access_token": "tok", "refresh_token": "ref",
			"account_id": "acct-1", "expired": time.Now().Add(time.Hour).Format(time.RFC3339),
		})
		if err := os.WriteFile(filepath.Join(authDir, credFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		rt1, err := StartOAuth(context.Background(), ProviderCodex, "", credFile)
		if err != nil {
			t.Fatal(err)
		}
		rt1.Stop()
		rt2, err := StartOAuth(context.Background(), ProviderCodex, "", credFile)
		if err != nil {
			t.Fatal(err)
		}
		defer rt2.Stop()
		if hits.Load() != 1 || !slices.Equal(rt2.Models(), []string{"gpt-6-cached"}) {
			t.Fatalf("codex cache: hits=%d models=%v", hits.Load(), rt2.Models())
		}
	})

	t.Run("xai_grok", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/models") {
				hits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []any{map[string]any{
						"id": "grok-4.6-cached", "name": "Grok 4.6 Cached", "api_backend": "responses",
						"supports_reasoning_effort": false,
					}},
				})
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()
		origBase := xaiOAuthBaseURL
		xaiOAuthBaseURL = srv.URL
		t.Cleanup(func() { xaiOAuthBaseURL = origBase })

		credFile := "xai-cache.json"
		raw, _ := json.Marshal(map[string]any{
			"type": "xai", "access_token": "tok", "refresh_token": "ref",
			"sub": "xai-u1", "expired": time.Now().Add(time.Hour).Format(time.RFC3339),
		})
		if err := os.WriteFile(filepath.Join(authDir, credFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		rt1, err := StartOAuth(context.Background(), ProviderGrok, "", credFile)
		if err != nil {
			t.Fatal(err)
		}
		rt1.Stop()
		rt2, err := StartOAuth(context.Background(), ProviderGrok, "", credFile)
		if err != nil {
			t.Fatal(err)
		}
		defer rt2.Stop()
		if hits.Load() != 1 || !slices.Equal(rt2.Models(), []string{"grok-4.6-cached"}) {
			t.Fatalf("xai cache: hits=%d models=%v", hits.Load(), rt2.Models())
		}
		det := rt2.ModelDetails()["grok-4.6-cached"]
		if !det.ReasoningKnown || len(det.ReasoningLevels) != 0 {
			t.Fatalf("xai cached reasoning metadata lost: %+v", det)
		}
	})

	t.Run("cursor", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == cursorConnectModelsPath {
				hits.Add(1)
				// Protobuf GetUsableModelsResponse: field 1 (ModelDetails) -> field 1 (model_id string)
				modelID := "cursor-cached-model"
				inner := append([]byte{0x0a, byte(len(modelID))}, modelID...)
				outer := append([]byte{0x0a, byte(len(inner))}, inner...)
				_, _ = w.Write(outer)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()
		origBase := cursorConnectBaseURL
		cursorConnectBaseURL = srv.URL
		t.Cleanup(func() { cursorConnectBaseURL = origBase })

		credFile := "cursor-cache.json"
		raw, _ := json.Marshal(map[string]any{
			"type": "cursor", "access_token": "tok", "refresh_token": "ref",
			"email": "cur@example.test", "expired": time.Now().Add(time.Hour).Format(time.RFC3339),
		})
		if err := os.WriteFile(filepath.Join(authDir, credFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		rt1, err := StartOAuth(context.Background(), ProviderCursor, "", credFile)
		if err != nil {
			t.Fatal(err)
		}
		rt1.Stop()
		rt2, err := StartOAuth(context.Background(), ProviderCursor, "", credFile)
		if err != nil {
			t.Fatal(err)
		}
		defer rt2.Stop()
		if hits.Load() != 1 || !slices.Equal(rt2.Models(), []string{"cursor-cached-model"}) {
			t.Fatalf("cursor cache: hits=%d models=%v", hits.Load(), rt2.Models())
		}
	})

	t.Run("kiro", func(t *testing.T) {
		var clockMu sync.Mutex
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		origNow := oauthModelCacheNow
		oauthModelCacheNow = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		t.Cleanup(func() { oauthModelCacheNow = origNow })

		var hits atomic.Int32
		var failUpstream atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ListAvailableModels" {
				hits.Add(1)
				if failUpstream.Load() {
					http.Error(w, "temporary outage", http.StatusInternalServerError)
					return
				}
				_, _ = io.WriteString(w, `{"models":[{"modelId":"claude-sonnet-4-6","modelName":"Claude Sonnet 4.6"}]}`)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()
		origEp := kiroAvailableModelsEndpoint
		kiroAvailableModelsEndpoint = func(string) string { return srv.URL + "/ListAvailableModels?origin=AI_EDITOR" }
		t.Cleanup(func() { kiroAvailableModelsEndpoint = origEp })

		credFile := "kiro-cache.json"
		raw, _ := json.Marshal(map[string]any{
			"type": "kiro", "access_token": "tok", "refresh_token": "ref",
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		})
		if err := os.WriteFile(filepath.Join(authDir, credFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		fetchModelsOnRuntime := func(rt *Runtime) []string {
			t.Helper()
			req, _ := http.NewRequest(http.MethodGet, rt.Endpoint()+"/models", nil)
			req.Header.Set("Authorization", "Bearer "+rt.APIKey())
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("kiro /models status = %d", resp.StatusCode)
			}
			var body struct {
				Data []struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			ids := make([]string, 0, len(body.Data))
			for _, row := range body.Data {
				ids = append(ids, row.ID)
			}
			return ids
		}
		fetchModels := func() []string {
			t.Helper()
			rt, err := StartOAuth(context.Background(), ProviderKiro, "", credFile)
			if err != nil {
				t.Fatal(err)
			}
			defer rt.Stop()
			return fetchModelsOnRuntime(rt)
		}
		ids1 := fetchModels()
		ids2 := fetchModels()
		if hits.Load() != 1 || !slices.Contains(ids1, "claude-sonnet-4-6") || !slices.Contains(ids2, "claude-sonnet-4-6") {
			t.Fatalf("kiro disk cache: hits=%d ids1=%v ids2=%v", hits.Load(), ids1, ids2)
		}

		// Expired disk cache + failing upstream: falls back to expired disk cache AND
		// records kiroModelsStaleFailureBackoff so an immediate retry does not re-hit upstream.
		clockMu.Lock()
		now = now.Add(3 * time.Hour)
		clockMu.Unlock()
		failUpstream.Store(true)

		rtExpired, err := StartOAuth(context.Background(), ProviderKiro, "", credFile)
		if err != nil {
			t.Fatal(err)
		}
		defer rtExpired.Stop()
		ids3 := fetchModelsOnRuntime(rtExpired)
		hitsAfterFirstFail := hits.Load()
		if hitsAfterFirstFail <= 1 || !slices.Contains(ids3, "claude-sonnet-4-6") {
			t.Fatalf("kiro expired fallback: hits=%d ids3=%v", hitsAfterFirstFail, ids3)
		}
		ids4 := fetchModelsOnRuntime(rtExpired)
		if hits.Load() != hitsAfterFirstFail || !slices.Contains(ids4, "claude-sonnet-4-6") {
			t.Fatalf("kiro expired fallback did not honor backoff: hits went %d -> %d, ids4=%v", hitsAfterFirstFail, hits.Load(), ids4)
		}
	})
}
