package oauthproxy

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/protocol"
)

func writeTestQoderCredential(t *testing.T, token, refreshToken string, expiresAt time.Time) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	authDir, err := ensureAuthDir()
	if err != nil {
		t.Fatal(err)
	}
	credPath := filepath.Join(authDir, "qoder-quota-test.json")
	raw, err := json.Marshal(map[string]any{
		"type":          ProviderQoder,
		"access_token":  token,
		"refresh_token": refreshToken,
		"user_id":       "user-quota-1",
		"machine_id":    "machine-quota-1",
		"email":         "alice@example.com",
		"expires_at":    expiresAt.UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Base(credPath)
}

func startTestQoderRuntimeForQuota(t *testing.T, credFile string, apiHandler http.HandlerFunc) *Runtime {
	t.Helper()
	apiServer := httptest.NewServer(apiHandler)
	t.Cleanup(apiServer.Close)

	origAPI, origCenter := qoderAPIBaseURL, qoderCenterBaseURL
	qoderAPIBaseURL = apiServer.URL
	qoderCenterBaseURL = apiServer.URL
	t.Cleanup(func() {
		qoderAPIBaseURL = origAPI
		qoderCenterBaseURL = origCenter
	})

	rt, err := StartOAuth(context.Background(), ProviderQoder, "", credFile)
	if err != nil {
		t.Fatalf("StartOAuth(qoder): %v", err)
	}
	t.Cleanup(rt.Stop)
	return rt
}

func defaultQoderModelListHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/algo/api/v2/model/list" {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"chat": []any{
				map[string]any{
					"key": "qmodel", "enable": true, "display_name": "Qwen Plus",
					"max_input_tokens": 200000, "max_output_tokens": 32768,
					"price_factor": 0.5, "source": "system",
				},
			},
		})
		return
	}
	http.NotFound(w, r)
}

func TestQoderRuntimeQuotaSnapshotUserAddOnAndOrg(t *testing.T) {
	credFile := writeTestQoderCredential(t, "secret-qoder-token-123", "secret-refresh-123", time.Now().Add(time.Hour))

	var gotAuth, gotAccept string
	var userinfoHits atomic.Int32
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/quota/usage":
			gotAuth = r.Header.Get("Authorization")
			gotAccept = r.Header.Get("Accept")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"planName": "Team Plan",
				"isQuotaExceeded": false,
				"userQuota": {
					"total": 3000,
					"used": 3,
					"remaining": 2997,
					"percentage": 0.1,
					"unit": "credits",
					"resetAt": "2026-05-01T00:00:00Z"
				},
				"addOnQuota": {
					"total": 1000,
					"used": 200,
					"remaining": 800,
					"percentage": 20,
					"unit": "credit",
					"expireAt": 1780272000
				},
				"orgResourcePackage": {
					"name": "Team Pool",
					"total": 5000,
					"used": 1000,
					"remaining": 4000,
					"unit": "credits"
				}
			}`)
		case "/api/v1/userinfo":
			userinfoHits.Add(1)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer quotaServer.Close()

	origPrimary, origFallback := qoderOpenAPIBaseURL, qoderOpenAPIFallbackBaseURL
	qoderOpenAPIBaseURL = quotaServer.URL
	qoderOpenAPIFallbackBaseURL = ""
	t.Cleanup(func() {
		qoderOpenAPIBaseURL = origPrimary
		qoderOpenAPIFallbackBaseURL = origFallback
	})

	rt := startTestQoderRuntimeForQuota(t, credFile, defaultQoderModelListHandler)
	snap, err := rt.QuotaSnapshot(context.Background())
	if err != nil {
		t.Fatalf("QuotaSnapshot error: %v", err)
	}
	if gotAuth != "Bearer secret-qoder-token-123" || gotAccept != "application/json" {
		t.Fatalf("unexpected headers: auth=%q accept=%q", gotAuth, gotAccept)
	}
	if userinfoHits.Load() != 0 {
		t.Fatalf("expected no userinfo call when planName already returned, got %d", userinfoHits.Load())
	}
	if snap.Plan != "Team Plan" || snap.Exceeded {
		t.Fatalf("unexpected snapshot header: %+v", snap)
	}
	if len(snap.Quotas) != 3 {
		t.Fatalf("quotas len = %d, want 3: %+v", len(snap.Quotas), snap.Quotas)
	}

	planQ := snap.Quotas[0]
	if planQ.Label != "Team Plan" || planQ.Unit != "credits" || planQ.ResetAt == "" {
		t.Fatalf("unexpected plan quota metadata: %+v", planQ)
	}
	if planQ.Used == nil || *planQ.Used != 3 || planQ.Total == nil || *planQ.Total != 3000 || planQ.Remaining == nil || *planQ.Remaining != 2997 {
		t.Fatalf("unexpected plan quota counts: %+v", planQ)
	}
	if math.Abs(planQ.UsedPct-0.1) > 1e-6 {
		t.Fatalf("plan used_pct = %v, want 0.1", planQ.UsedPct)
	}

	addOn := snap.Quotas[1]
	if addOn.Label != "Add-on Credits" || addOn.Unit != "credits" || addOn.ResetAt == "" {
		t.Fatalf("unexpected add-on quota metadata: %+v", addOn)
	}
	if addOn.Used == nil || *addOn.Used != 200 || addOn.Total == nil || *addOn.Total != 1000 || addOn.Remaining == nil || *addOn.Remaining != 800 || addOn.UsedPct != 20 {
		t.Fatalf("unexpected add-on quota counts: %+v", addOn)
	}

	orgQ := snap.Quotas[2]
	if orgQ.Label != "Team Pool" || orgQ.Total == nil || *orgQ.Total != 5000 || orgQ.Remaining == nil || *orgQ.Remaining != 4000 || orgQ.UsedPct != 20 {
		t.Fatalf("unexpected org quota: %+v", orgQ)
	}
}

func TestQoderRuntimeQuotaSnapshotDataWrappedFallbackAndUserInfo(t *testing.T) {
	credFile := writeTestQoderCredential(t, "secret-qoder-token-fallback", "secret-refresh", time.Now().Add(time.Hour))

	var primaryHits, fallbackHits, userinfoHits atomic.Int32
	primaryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer primaryServer.Close()

	fallbackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/quota/usage":
			fallbackHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"code": 0,
				"success": true,
				"data": {
					"user_quota": {
						"total": 2000,
						"used": 500,
						"nextResetAt": 1777593600
					},
					"add_on_quota": {
						"total": 0,
						"used": 0,
						"remaining": 0
					}
				}
			}`)
		case "/api/v1/userinfo":
			userinfoHits.Add(1)
			if r.Header.Get("Authorization") != "Bearer secret-qoder-token-fallback" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"email":"alice@example.com","planName":"Pro"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer fallbackServer.Close()

	origPrimary, origFallback := qoderOpenAPIBaseURL, qoderOpenAPIFallbackBaseURL
	qoderOpenAPIBaseURL = primaryServer.URL
	qoderOpenAPIFallbackBaseURL = fallbackServer.URL
	t.Cleanup(func() {
		qoderOpenAPIBaseURL = origPrimary
		qoderOpenAPIFallbackBaseURL = origFallback
	})

	rt := startTestQoderRuntimeForQuota(t, credFile, defaultQoderModelListHandler)
	snap, err := rt.QuotaSnapshot(context.Background())
	if err != nil {
		t.Fatalf("QuotaSnapshot fallback error: %v", err)
	}
	if primaryHits.Load() != 1 || fallbackHits.Load() != 1 || userinfoHits.Load() != 1 {
		t.Fatalf("hits primary=%d fallback=%d userinfo=%d", primaryHits.Load(), fallbackHits.Load(), userinfoHits.Load())
	}
	if snap.Plan != "Pro" {
		t.Fatalf("plan = %q, want Pro", snap.Plan)
	}
	if len(snap.Quotas) != 1 {
		t.Fatalf("expected empty add_on_quota skipped, got %+v", snap.Quotas)
	}
	q := snap.Quotas[0]
	if q.Label != "Pro" || q.Unit != "credits" || q.ResetAt == "" {
		t.Fatalf("unexpected quota window: %+v", q)
	}
	if q.Used == nil || *q.Used != 500 || q.Total == nil || *q.Total != 2000 || q.Remaining == nil || *q.Remaining != 1500 || q.UsedPct != 25 {
		t.Fatalf("unexpected derived quota values: %+v", q)
	}
}

func TestQoderRuntimeQuotaSnapshotRefreshesOn401(t *testing.T) {
	credFile := writeTestQoderCredential(t, "stale-token", "refresh-token-1", time.Now().Add(time.Hour))

	var refreshHits atomic.Int32
	var quotaHits atomic.Int32
	quotaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/quota/usage" {
			http.NotFound(w, r)
			return
		}
		quotaHits.Add(1)
		if r.Header.Get("Authorization") != "Bearer fresh-token-after-401" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"plan":"Pro","userQuota":{"total":1000,"used":100,"remaining":900}}`)
	}))
	defer quotaServer.Close()

	origPrimary, origFallback := qoderOpenAPIBaseURL, qoderOpenAPIFallbackBaseURL
	qoderOpenAPIBaseURL = quotaServer.URL
	qoderOpenAPIFallbackBaseURL = ""
	t.Cleanup(func() {
		qoderOpenAPIBaseURL = origPrimary
		qoderOpenAPIFallbackBaseURL = origFallback
	})

	rt := startTestQoderRuntimeForQuota(t, credFile, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/algo/api/v3/user/refresh_token" {
			refreshHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":         "fresh-token-after-401",
				"refresh_token": "refresh-token-2",
				"expires_in":    3600,
			})
			return
		}
		defaultQoderModelListHandler(w, r)
	})

	snap, err := rt.QuotaSnapshot(context.Background())
	if err != nil {
		t.Fatalf("QuotaSnapshot after 401 refresh: %v", err)
	}
	if refreshHits.Load() != 1 || quotaHits.Load() != 2 {
		t.Fatalf("refreshHits=%d quotaHits=%d, want 1 and 2", refreshHits.Load(), quotaHits.Load())
	}
	if snap.Plan != "Pro" || len(snap.Quotas) != 1 || *snap.Quotas[0].Remaining != 900 {
		t.Fatalf("unexpected snapshot after refresh: %+v", snap)
	}
}

func TestQoderRuntimeQuotaSnapshotErrorDoesNotLeakToken(t *testing.T) {
	const secretToken = "super-secret-qoder-bearer-xyz"
	credFile := writeTestQoderCredential(t, secretToken, "super-secret-refresh-xyz", time.Now().Add(time.Hour))

	primaryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"forbidden for `+secretToken+`"}`)
	}))
	defer primaryServer.Close()

	fallbackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `<html>not found `+secretToken+`</html>`)
	}))
	defer fallbackServer.Close()

	origPrimary, origFallback := qoderOpenAPIBaseURL, qoderOpenAPIFallbackBaseURL
	qoderOpenAPIBaseURL = primaryServer.URL
	qoderOpenAPIFallbackBaseURL = fallbackServer.URL
	t.Cleanup(func() {
		qoderOpenAPIBaseURL = origPrimary
		qoderOpenAPIFallbackBaseURL = origFallback
	})

	rt := startTestQoderRuntimeForQuota(t, credFile, defaultQoderModelListHandler)
	snap, err := rt.QuotaSnapshot(context.Background())
	if err == nil || snap != nil {
		t.Fatalf("expected error and nil snapshot, got snap=%+v err=%v", snap, err)
	}
	if strings.Contains(err.Error(), secretToken) || strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("error leaked secret token: %q", err.Error())
	}
	if err.Error() != "Qoder quota HTTP 404" {
		t.Fatalf("unexpected error string: %q", err.Error())
	}
}

func TestParseQoderQuotaPayloadVariants(t *testing.T) {
	t.Run("fractional percentage and derived used", func(t *testing.T) {
		snap, err := parseQoderQuotaPayload([]byte(`{
			"userQuota": {
				"total": 3000,
				"remaining": 1500,
				"percentage": 0.5
			}
		}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(snap.Quotas) != 1 {
			t.Fatalf("quotas = %+v", snap.Quotas)
		}
		q := snap.Quotas[0]
		if q.Label != "Plan Credits" || *q.Used != 1500 || *q.Total != 3000 || *q.Remaining != 1500 || q.UsedPct != 50 {
			t.Fatalf("unexpected bucket: %+v", q)
		}
	})

	t.Run("zero used fresh allowance preserved", func(t *testing.T) {
		snap, err := parseQoderQuotaPayload([]byte(`{
			"planName": "Team Plan",
			"userQuota": {
				"total": 3000,
				"used": 0,
				"remaining": 3000
			}
		}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(snap.Quotas) != 1 || snap.Quotas[0].Used == nil || *snap.Quotas[0].Used != 0 || *snap.Quotas[0].Remaining != 3000 {
			t.Fatalf("unexpected zero-used bucket: %+v", snap.Quotas)
		}
	})

	t.Run("exceeded without numeric buckets emits 100 pct window", func(t *testing.T) {
		snap, err := parseQoderQuotaPayload([]byte(`{"planName":"Pro","isQuotaExceeded":true}`))
		if err != nil {
			t.Fatal(err)
		}
		if !snap.Exceeded || len(snap.Quotas) != 1 || snap.Quotas[0].UsedPct != 100 || snap.Quotas[0].Label != "Pro" {
			t.Fatalf("unexpected exceeded snapshot: %+v", snap)
		}
	})

	t.Run("org resource package array and negative sentinel sanitized", func(t *testing.T) {
		snap, err := parseQoderQuotaPayload([]byte(`{
			"data": {
				"userQuota": {"total": -1, "used": 0},
				"org_resource_package": [
					{"packageName": "Enterprise Pool", "total": 10000, "used": 2500}
				]
			}
		}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(snap.Quotas) != 1 {
			t.Fatalf("expected only Enterprise Pool, got %+v", snap.Quotas)
		}
		q := snap.Quotas[0]
		if q.Label != "Enterprise Pool" || *q.Total != 10000 || *q.Used != 2500 || *q.Remaining != 7500 || q.UsedPct != 25 {
			t.Fatalf("unexpected org bucket: %+v", q)
		}
	})

	t.Run("rejected envelope fails cleanly", func(t *testing.T) {
		if _, err := parseQoderQuotaPayload([]byte(`{"success":false,"code":403,"message":"denied"}`)); err == nil {
			t.Fatalf("expected error for success=false envelope")
		}
	})
}

func TestKiroCachedModelDetailsSurfacesRateMultiplier(t *testing.T) {
	rate := 2.2
	catalog := newKiroModelCatalog(nil)
	catalog.store("/tmp/kiro-fake.json", []kiroAvailableModel{
		{
			ModelID:        "claude-sonnet-4.6",
			ModelName:      "Claude Sonnet 4.6",
			RateMultiplier: &rate,
			RateUnit:       "Credits",
			TokenLimits:    &kiroTokenLimits{MaxInputTokens: 200000, MaxOutputTokens: 64000},
		},
		{
			ModelID:   "claude-haiku-4.5",
			ModelName: "Claude Haiku 4.5",
		},
	}, time.Now())

	svc := &kiroService{
		models:       []string{"claude-sonnet-4-6", "claude-sonnet-4-6[1m]", "claude-haiku-4-5"},
		modelCatalog: catalog,
	}
	initial := kiroInitialModelDetails("claude-sonnet-4-6,claude-haiku-4-5", svc.models)
	rt := &Runtime{
		modelDetails: initial,
		liveModelDetails: func() map[string]protocol.ModelInfo {
			return svc.cachedModelDetails(initial)
		},
	}

	details := rt.ModelDetails()
	sonnet, ok := details["claude-sonnet-4-6"]
	if !ok || sonnet.RateMultiplier == nil || *sonnet.RateMultiplier != 2.2 || sonnet.RateUnit != "Credits" {
		t.Fatalf("unexpected sonnet detail: %+v (ok=%v)", sonnet, ok)
	}
	sonnet1m, ok := details["claude-sonnet-4-6[1m]"]
	if !ok || sonnet1m.RateMultiplier == nil || *sonnet1m.RateMultiplier != 2.2 || sonnet1m.RateUnit != "Credits" {
		t.Fatalf("unexpected sonnet [1m] detail: %+v (ok=%v)", sonnet1m, ok)
	}
	haiku, ok := details["claude-haiku-4-5"]
	if !ok || haiku.RateMultiplier != nil || haiku.RateUnit != "" {
		t.Fatalf("expected haiku without multiplier to stay empty, got %+v", haiku)
	}

	// Mutating returned pointer must not corrupt runtime cache.
	*sonnet.RateMultiplier = 99
	if got := *rt.ModelDetails()["claude-sonnet-4-6"].RateMultiplier; got != 2.2 {
		t.Fatalf("ModelDetails did not deep-copy RateMultiplier: got %v, want 2.2", got)
	}
}
