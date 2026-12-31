package oauthproxy

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ProxyStateIdle             = "idle"
	ProxyStateStreaming        = "streaming"
	ProxyStateRetrying         = "retrying"
	ProxyStateSwitchingAccount = "switching_account"
	ProxyStateRateLimited      = "rate_limited"
	ProxyStateQuotaExceeded    = "quota_exceeded"
	ProxyStateAuthExpired      = "auth_expired"
	ProxyStateUpstreamError    = "upstream_error"

	ProxyErrorNone          = ""
	ProxyErrorRateLimit     = "rate_limit"
	ProxyErrorQuotaExceeded = "quota_exceeded"
	ProxyErrorAuthExpired   = "auth_expired"
	ProxyErrorUpstream      = "upstream_error"
)

// ProxyStatusSnapshot captures live, sanitized proxy transport status (retries,
// credential failover, error classification, and prompt cache hit percentages).
// It never carries raw tokens, credentials, or unbounded upstream bodies.
type ProxyStatusSnapshot struct {
	State              string   `json:"state"`
	Attempt            int      `json:"attempt,omitempty"`
	MaxAttempts        int      `json:"max_attempts,omitempty"`
	RetryAfterSec      int      `json:"retry_after_sec,omitempty"`
	StatusCode         int      `json:"status_code,omitempty"`
	Message            string   `json:"message,omitempty"`
	LastCacheHitPct    *float64 `json:"last_cache_hit_pct,omitempty"`
	SessionCacheHitPct *float64 `json:"session_cache_hit_pct,omitempty"`
	LastErrorKind      string   `json:"last_error_kind,omitempty"`
	UpdatedAt          string   `json:"updated_at,omitempty"`
}

// Clone returns a deep copy of s so callers cannot share mutable float pointers.
func (s ProxyStatusSnapshot) Clone() ProxyStatusSnapshot {
	out := s
	if out.State == "" {
		out.State = ProxyStateIdle
	}
	if s.LastCacheHitPct != nil {
		v := *s.LastCacheHitPct
		out.LastCacheHitPct = &v
	}
	if s.SessionCacheHitPct != nil {
		v := *s.SessionCacheHitPct
		out.SessionCacheHitPct = &v
	}
	return out
}

// ProxyStatusTracker maintains thread-safe live transport status for a Runtime.
type ProxyStatusTracker struct {
	mu         sync.RWMutex
	snapshot   ProxyStatusSnapshot
	retryCount atomic.Int64
}

// NewProxyStatusTracker constructs a tracker initialized to idle.
func NewProxyStatusTracker() *ProxyStatusTracker {
	return &ProxyStatusTracker{
		snapshot: ProxyStatusSnapshot{State: ProxyStateIdle},
	}
}

// Snapshot returns the current status snapshot. Safe on a nil receiver.
func (t *ProxyStatusTracker) Snapshot() ProxyStatusSnapshot {
	if t == nil {
		return ProxyStatusSnapshot{State: ProxyStateIdle}
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.snapshot.Clone()
}

// Set replaces the current status snapshot, preserving existing cache hit
// metrics when snap omits them and stamping UpdatedAt when empty.
func (t *ProxyStatusTracker) Set(snap ProxyStatusSnapshot) {
	if t == nil {
		return
	}
	if snap.State == "" {
		snap.State = ProxyStateIdle
	}
	snap.Message = sanitizeProxyStatusMessage(snap.Message)
	if strings.TrimSpace(snap.UpdatedAt) == "" {
		snap.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	t.mu.Lock()
	if snap.LastCacheHitPct == nil && t.snapshot.LastCacheHitPct != nil {
		v := *t.snapshot.LastCacheHitPct
		snap.LastCacheHitPct = &v
	}
	if snap.SessionCacheHitPct == nil && t.snapshot.SessionCacheHitPct != nil {
		v := *t.snapshot.SessionCacheHitPct
		snap.SessionCacheHitPct = &v
	}
	t.snapshot = snap.Clone()
	t.mu.Unlock()
}

// RecordRetry marks the runtime as actively retrying and increments the
// monotonic retry counter used for per-request X-GBX-Retry-Count deltas.
func (t *ProxyStatusTracker) RecordRetry(attempt, maxAttempts, statusCode, retryAfterSec int, message string) {
	if t == nil {
		return
	}
	t.retryCount.Add(1)
	t.Set(ProxyStatusSnapshot{
		State:         ProxyStateRetrying,
		Attempt:       attempt,
		MaxAttempts:   maxAttempts,
		RetryAfterSec: max(0, retryAfterSec),
		StatusCode:    statusCode,
		Message:       message,
	})
}

// RecordAccountSwitch marks the runtime as rotating to another bound credential.
func (t *ProxyStatusTracker) RecordAccountSwitch(attempt, maxAttempts int, message string) {
	if t == nil {
		return
	}
	t.Set(ProxyStatusSnapshot{
		State:       ProxyStateSwitchingAccount,
		Attempt:     attempt,
		MaxAttempts: maxAttempts,
		Message:     message,
	})
}

// RecordError records a terminal or surfaced upstream failure category.
func (t *ProxyStatusTracker) RecordError(state, errorKind string, statusCode, retryAfterSec int, message string) {
	if t == nil {
		return
	}
	t.Set(ProxyStatusSnapshot{
		State:         state,
		StatusCode:    statusCode,
		RetryAfterSec: max(0, retryAfterSec),
		Message:       message,
		LastErrorKind: errorKind,
	})
}

// RetryCount returns the monotonic count of upstream retries recorded so far.
func (t *ProxyStatusTracker) RetryCount() int64 {
	if t == nil {
		return 0
	}
	return t.retryCount.Load()
}

func sanitizeProxyStatusMessage(msg string) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(msg)), " ")
	const maxLen = 160
	if len(cleaned) > maxLen {
		cleaned = cleaned[:maxLen]
	}
	return cleaned
}

type proxyStatusCtxKey struct{}

func withProxyStatusTracker(ctx context.Context, tracker *ProxyStatusTracker) context.Context {
	if tracker == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, proxyStatusCtxKey{}, tracker)
}

func proxyStatusTrackerFromContext(ctx context.Context) *ProxyStatusTracker {
	if ctx == nil {
		return nil
	}
	tracker, _ := ctx.Value(proxyStatusCtxKey{}).(*ProxyStatusTracker)
	return tracker
}

func recordContextRetry(ctx context.Context, attempt, maxAttempts, statusCode int, wait time.Duration, message string) {
	tracker := proxyStatusTrackerFromContext(ctx)
	if tracker == nil {
		return
	}
	sec := int((wait + time.Second - 1) / time.Second)
	if wait <= 0 {
		sec = 0
	}
	tracker.RecordRetry(attempt, maxAttempts, statusCode, sec, message)
}

func recordContextAccountSwitch(ctx context.Context, attempt, maxAttempts int, message string) {
	tracker := proxyStatusTrackerFromContext(ctx)
	if tracker == nil {
		return
	}
	tracker.RecordAccountSwitch(attempt, maxAttempts, message)
}

func recordContextError(ctx context.Context, state, errorKind string, statusCode int, retryAfter time.Duration, message string) {
	tracker := proxyStatusTrackerFromContext(ctx)
	if tracker == nil {
		return
	}
	sec := int((retryAfter + time.Second - 1) / time.Second)
	if retryAfter <= 0 {
		sec = 0
	}
	tracker.RecordError(state, errorKind, statusCode, sec, message)
}
