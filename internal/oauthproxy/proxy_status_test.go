package oauthproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/protocol"
)

func TestRetryUpstreamUpdatesProxyStatusAndCounts(t *testing.T) {
	origBackoff := upstreamFastRetryBackoff
	upstreamFastRetryBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { upstreamFastRetryBackoff = origBackoff })

	tracker := NewProxyStatusTracker()
	ctx := withProxyStatusTracker(context.Background(), tracker)

	var attempts atomic.Int32
	resp, err := retryUpstream(ctx, "test", func() (*http.Response, error) {
		n := attempts.Add(1)
		if n < 3 {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     make(http.Header),
				Body:       http.NoBody,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       http.NoBody,
		}, nil
	})
	if err != nil || resp == nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("retryUpstream = (%v, %v), want 200", resp, err)
	}
	if tracker.RetryCount() != 2 {
		t.Fatalf("RetryCount = %d, want 2", tracker.RetryCount())
	}
	snap := tracker.Snapshot()
	if snap.State != ProxyStateRetrying || snap.Attempt != 3 || snap.MaxAttempts != 3 || snap.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("unexpected retry status snapshot: %+v", snap)
	}

	// Non-retryable quota 429 records quota_exceeded.
	quotaTracker := NewProxyStatusTracker()
	quotaCtx := withProxyStatusTracker(context.Background(), quotaTracker)
	_, _ = retryUpstream(quotaCtx, "test", func() (*http.Response, error) {
		return nil, &chatCompletionsUpstreamError{
			status: http.StatusTooManyRequests,
			body:   `{"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}`,
		}
	})
	qSnap := quotaTracker.Snapshot()
	if qSnap.State != ProxyStateQuotaExceeded || qSnap.LastErrorKind != ProxyErrorQuotaExceeded {
		t.Fatalf("unexpected quota snapshot: %+v", qSnap)
	}

	// 401 records auth_expired.
	authTracker := NewProxyStatusTracker()
	authCtx := withProxyStatusTracker(context.Background(), authTracker)
	_, _ = retryUpstream(authCtx, "test", func() (*http.Response, error) {
		return nil, &chatCompletionsUpstreamError{status: http.StatusUnauthorized, body: "unauthorized"}
	})
	aSnap := authTracker.Snapshot()
	if aSnap.State != ProxyStateAuthExpired || aSnap.LastErrorKind != ProxyErrorAuthExpired {
		t.Fatalf("unexpected auth snapshot: %+v", aSnap)
	}
}

func TestProxyStatusTrackerConcurrentSafetyAndDeepCopy(t *testing.T) {
	tracker := NewProxyStatusTracker()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				pct := float64(id*10 + j)
				tracker.Set(ProxyStatusSnapshot{
					State:           ProxyStateStreaming,
					LastCacheHitPct: &pct,
					Message:         "streaming",
				})
				tracker.RecordRetry(2, 3, 429, 1, "Retrying 2/3")
				tracker.RecordAccountSwitch(2, 2, "Switching account (2/2)")
				snap := tracker.Snapshot()
				if snap.LastCacheHitPct != nil {
					*snap.LastCacheHitPct = -1
				}
			}
		}(i)
	}
	wg.Wait()
	if tracker.RetryCount() != 160 {
		t.Fatalf("RetryCount = %d, want 160", tracker.RetryCount())
	}
}

func TestServeModelListEmitsContextWindowCompactThresholdAndModalities(t *testing.T) {
	details := map[string]protocol.ModelInfo{
		"vision-pro": {
			ID:              "vision-pro",
			DisplayName:     "Vision Pro",
			ContextWindow:   256000,
			InputModalities: []string{"text", "image"},
		},
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer local-key")
	rec := httptest.NewRecorder()
	serveModelListWithProvider(rec, req, "local-key", []string{"vision-pro", "big-model[1m]"}, details, nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var payload struct {
		Data []struct {
			ID                  string   `json:"id"`
			ContextWindow       int      `json:"context_window"`
			CompactThresholdPct float64  `json:"compact_threshold_pct"`
			InputModalities     []string `json:"input_modalities"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode /v1/models: %v", err)
	}
	if len(payload.Data) != 2 {
		t.Fatalf("data len = %d, want 2: %+v", len(payload.Data), payload.Data)
	}
	if payload.Data[0].ContextWindow != 256000 || payload.Data[0].CompactThresholdPct != 0.85 || len(payload.Data[0].InputModalities) != 2 {
		t.Fatalf("unexpected vision-pro model entry: %+v", payload.Data[0])
	}
	if payload.Data[1].ContextWindow != 1_000_000 || payload.Data[1].CompactThresholdPct != 0.85 {
		t.Fatalf("expected [1m] model context_window=1000000 compact_threshold_pct=0.85, got: %+v", payload.Data[1])
	}
}
