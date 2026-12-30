package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

/*
CUA Helper Wire Contract (Go <-> cua_helper_darwin.swift / cua_helper_windows.cs)

Transport:
  Newline-delimited JSON over stdio.
  Request:  {"op": "<op>", "params": { ... }}
  Response: {"ok": true, "result": { ... }} | {"ok": false, "error": "..."}

Policy keys injected on EVERY call by policyCUABackend:
  - allowed_apps:    []string (always present; empty array [] means unrestricted;
                     helpers fail closed if this key is absent on guarded ops)
  - background_only: bool     (true enforces strict no-foreground-activation / no-HID-drag/move /
                     no-clipboard-paste / no-untargeted-input)

Supported ops:
  - "status":
      params: {}
      result: {accessibility, screen_recording, frontmost_app: {app, bundle_id, pid}, displays?}
      caller: mobile_backend.go (captures frontmost app PID before iOS Simulator foreground typing)
  - "list_windows":
      params: {app?, include_offscreen?: false, include_small?: false}
      result: {accessibility, screen_recording, windows: [WindowInfo...]}
  - "inspect":
      params: {scope?: "window"|"dock"|"menubar", window_id?, pid?, app?, query?, roles?: [string],
               interactive_only?: false, include_menus?: false, max_depth?: 14,
               max_nodes?: 200 (500 for web/dialog), max_text_length?: 180, max_visited?,
               root_ref?, subrole_root?, role_root?: "AXWebArea"|"Document"|"dialog"|...,
               web_only?: false, record_snapshot?: true, preserve_latest_refs?: false}
      result: {snapshot, scope?, window?, node_count, truncated, nodes: [UINode...],
               root_ref?, subrole_root_found?, role_root?, role_root_found?, root_bounds?,
               web_url?, web_title?, hint?, menus?}
  - "screenshot":
      params: {window_id?, pid?, app?, full_screen?: false, web_only?: false, annotate?: false,
               interactive_only?: true, query?, max_nodes?, region?: {x,y,width,height},
               max_dim?: 1280, format?: "png"|"jpeg", quality?: 0.85}
      result: {full_screen, web_only?, web_url?, web_title?, capture_engine, bounds,
               image_width, image_height, scale_x, scale_y, mime_type, bytes, image_base64,
               window?, redacted_blocked_windows?, annotated?, annotate_error?, snapshot?,
               annotated_count?, elements?}
  - "act":
      params: {action, ref?, window_id?, pid?, app?, coord_space?, x?, y?, width?, height?,
               from_x?, from_y?, to_x?, to_y?, dx?, dy?, text?, method?, clear?, press_enter?,
               keys?, modifiers?, menu_path?, background?, activate?, restore_focus?,
               restore_cursor?, fallback_click?, hold_ms?, duration_ms?, wait_ms?,
               wait_for_query?, wait_until?, timeout_ms?, inspect_after?, screenshot_after?,
               full_screen?}
      result: {action, method, background, foreground_required?, occluded?, occluded_by?,
               ref_warning?, focus_restored?, inspect?, screenshot?, ...action-specific fields}
  - "ocr_image":
      params: {image_base64? | image_path?, languages?: ["zh-Hans", "en-US"], fast?: false}
      result: {engine, width, height, items: [{text, confidence, box: [x,y,w,h]}]}
      caller: mobile_backend.go (host native OCR on image bytes/path; does not target any app)
  - "selftest":
      params: {}
      result: {ok: true, checks: [...]}
*/

const (
	cuaCompileTimeout  = 90 * time.Second
	cuaStopWaitTimeout = time.Second
	cuaIdleTimeout     = 5 * time.Minute
)

// cuaGenerationProvider is optionally implemented by process-backed CUA backends
// so Server can invalidate snapshot ref bookkeeping when the helper restarts.
type cuaGenerationProvider interface {
	Generation() uint64
}

// cuaPreparer is optionally implemented by compiled-helper CUA backends so
// first-run compilation receives its own independent timeout budget before
// policyCUABackend starts the per-op timeout clock.
type cuaPreparer interface {
	Prepare(ctx context.Context) error
}

type boundedTailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *boundedTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	limit := b.max
	if limit <= 0 {
		limit = 16 << 10
	}
	b.buf = append(b.buf, p...)
	if len(b.buf) > limit {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-limit:]...)
	}
	return len(p), nil
}

func (b *boundedTailBuffer) Reset() {
	b.mu.Lock()
	b.buf = b.buf[:0]
	b.mu.Unlock()
}

func (b *boundedTailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

type cuaHelperLine struct {
	line []byte
	err  error
}

// policyCUABackend wraps a CUABackend so every Call (including calls from the
// mobile-to-desktop bridge) consistently injects allowed_apps, enforces
// background_only, and bounds execution with a per-op deadline.
type policyCUABackend struct {
	inner          CUABackend
	allowedApps    []string
	backgroundOnly bool
	timeoutFn      func(op string, params map[string]any) time.Duration
}

func newPolicyCUABackend(inner CUABackend, allowedApps []string, backgroundOnly bool) CUABackend {
	if inner == nil {
		return nil
	}
	return &policyCUABackend{
		inner:          inner,
		allowedApps:    append([]string(nil), allowedApps...),
		backgroundOnly: backgroundOnly,
		timeoutFn:      cuaOpTimeout,
	}
}

func cuaOpTimeout(op string, params map[string]any) time.Duration {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "status", "selftest":
		return 15 * time.Second
	case "ocr_image":
		return 20 * time.Second
	case "list_windows":
		return 25 * time.Second
	case "inspect", "screenshot":
		return 30 * time.Second
	case "act":
		d := 35 * time.Second
		if params != nil {
			extraMS := 0
			if v, ok := paramInt(params["timeout_ms"]); ok && v > extraMS {
				extraMS = v
			}
			if v, ok := paramInt(params["wait_ms"]); ok && v > extraMS {
				extraMS = v
			}
			if extraMS > 0 {
				need := time.Duration(extraMS)*time.Millisecond + 20*time.Second
				if need > d {
					d = need
				}
			}
		}
		return d
	default:
		return 30 * time.Second
	}
}

func paramInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	default:
		return 0, false
	}
}

func (p *policyCUABackend) Call(ctx context.Context, op string, params map[string]any) (json.RawMessage, error) {
	if prep, ok := p.inner.(cuaPreparer); ok {
		if err := prep.Prepare(ctx); err != nil {
			return nil, err
		}
	}

	merged := make(map[string]any, len(params)+2)
	for k, v := range params {
		merged[k] = v
	}
	// Always enforce server policy; never allow a sub-caller to omit or widen allowed_apps.
	// ocr_image operates purely on caller-supplied image bytes/path rather than any desktop app,
	// so it is always permitted without requiring a target app in allowed_apps.
	if strings.EqualFold(strings.TrimSpace(op), "ocr_image") {
		merged["allowed_apps"] = []string{}
	} else {
		merged["allowed_apps"] = nonNilStrings(p.allowedApps)
	}
	if p.backgroundOnly {
		merged["background_only"] = true
	} else if _, exists := merged["background_only"]; !exists {
		merged["background_only"] = false
	}

	timeoutFn := p.timeoutFn
	if timeoutFn == nil {
		timeoutFn = cuaOpTimeout
	}
	timeout := timeoutFn(op, merged)
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return p.inner.Call(ctx, op, merged)
}

func (p *policyCUABackend) Close() error {
	return p.inner.Close()
}

func (p *policyCUABackend) Generation() uint64 {
	if gp, ok := p.inner.(cuaGenerationProvider); ok {
		return gp.Generation()
	}
	return 0
}

// cuaRefGuard tracks blocked refs from filtered dock/menubar/window snapshots,
// keyed by helper generation and bounded to the last 5 snapshots (mirroring
// the helper's 5-snapshot retention window).
type cuaRefGuard struct {
	mu           sync.Mutex
	generation   uint64
	latestSnapID int
	latestBare   map[string]bool
	snapshots    map[int]map[string]bool // snapID -> set of blocked bare refs ("e1")
}

func (g *cuaRefGuard) resetLocked(gen uint64) {
	g.generation = gen
	g.latestSnapID = 0
	g.latestBare = make(map[string]bool)
	g.snapshots = make(map[int]map[string]bool)
}

func extractBareRef(ref string) string {
	trimmed := strings.TrimSpace(ref)
	if idx := strings.IndexByte(trimmed, ':'); idx >= 0 {
		return strings.TrimSpace(trimmed[idx+1:])
	}
	return trimmed
}

func parseQualifiedRef(ref string) (snapID int, bare string, qualified bool) {
	trimmed := strings.TrimSpace(ref)
	if strings.HasPrefix(trimmed, "s") {
		if idx := strings.IndexByte(trimmed, ':'); idx > 1 {
			var id int
			if _, err := fmt.Sscanf(trimmed[1:idx], "%d", &id); err == nil && id > 0 {
				return id, strings.TrimSpace(trimmed[idx+1:]), true
			}
		}
	}
	return 0, trimmed, false
}

func qualifySnapshotRef(snapID int, ref string) string {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" || snapID <= 0 || strings.Contains(trimmed, ":") {
		return trimmed
	}
	return fmt.Sprintf("s%d:%s", snapID, trimmed)
}

func (g *cuaRefGuard) Record(gen uint64, snapID int, blocked map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.snapshots == nil || g.generation != gen {
		g.resetLocked(gen)
	}
	g.latestSnapID = snapID
	g.latestBare = make(map[string]bool, len(blocked))
	snapSet := make(map[string]bool, len(blocked))
	for ref := range blocked {
		bare := extractBareRef(ref)
		if bare == "" {
			continue
		}
		g.latestBare[bare] = true
		snapSet[bare] = true
	}
	if snapID > 0 {
		g.snapshots[snapID] = snapSet
		for oldID := range g.snapshots {
			if oldID < snapID-4 {
				delete(g.snapshots, oldID)
			}
		}
	}
}

func (g *cuaRefGuard) IsBlocked(gen uint64, ref string) bool {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.snapshots == nil || g.generation != gen {
		return false
	}
	if snapID, bare, qualified := parseQualifiedRef(trimmed); qualified {
		if snapSet, ok := g.snapshots[snapID]; ok {
			return snapSet[bare]
		}
		return false
	}
	return g.latestBare[trimmed]
}

// cuaWindowCache caches window metadata (window_id -> cuaWindowInfo) scoped to
// the active helper generation so repeated ui_act / ui_screenshot / ui_inspect
// calls with an explicit window_id enforce --allow-app and sensitive-app blocks
// in O(1) memory without issuing a redundant full list_windows IPC before every op.
type cuaWindowCache struct {
	mu         sync.Mutex
	generation uint64
	byID       map[int]cuaWindowInfo
}

func (c *cuaWindowCache) resetIfNeededLocked(gen uint64) {
	if c.byID == nil || c.generation != gen {
		c.generation = gen
		c.byID = make(map[int]cuaWindowInfo, 32)
	}
}

func (c *cuaWindowCache) RecordAll(gen uint64, wins []cuaWindowInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetIfNeededLocked(gen)
	if len(c.byID)+len(wins) > 512 {
		c.byID = make(map[int]cuaWindowInfo, len(wins)+16)
	}
	for _, w := range wins {
		if w.WindowID > 0 {
			c.byID[w.WindowID] = w
		}
	}
}

func (c *cuaWindowCache) RecordOne(gen uint64, w cuaWindowInfo) {
	if w.WindowID <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetIfNeededLocked(gen)
	if len(c.byID) >= 512 {
		c.byID = make(map[int]cuaWindowInfo, 32)
	}
	c.byID[w.WindowID] = w
}

func (c *cuaWindowCache) Lookup(gen uint64, windowID int) (cuaWindowInfo, bool) {
	if windowID <= 0 {
		return cuaWindowInfo{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID == nil || c.generation != gen {
		return cuaWindowInfo{}, false
	}
	w, ok := c.byID[windowID]
	return w, ok
}

func (c *cuaWindowCache) Evict(gen uint64, windowID int) {
	if windowID <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID != nil && c.generation == gen {
		delete(c.byID, windowID)
	}
}

func (c *cuaWindowCache) EvictApp(gen uint64, app string) {
	want := strings.ToLower(strings.TrimSpace(app))
	if want == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID == nil || c.generation != gen {
		return
	}
	for id, w := range c.byID {
		if strings.ToLower(strings.TrimSpace(w.App)) == want ||
			strings.ToLower(strings.TrimSpace(w.BundleName)) == want ||
			strings.ToLower(strings.TrimSpace(w.BundleID)) == want {
			delete(c.byID, id)
		}
	}
}

func (c *cuaWindowCache) SnapshotByBundleIDs(gen uint64, bundleIDs map[string]bool) []cuaWindowInfo {
	if len(bundleIDs) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID == nil || c.generation != gen {
		return nil
	}
	var out []cuaWindowInfo
	for _, w := range c.byID {
		if bundleIDs[strings.ToLower(strings.TrimSpace(w.BundleID))] {
			out = append(out, w)
		}
	}
	return out
}

// acquireCompileLock coordinates cross-process compilation of a cached helper binary
// using an O_CREATE|O_EXCL lock file. It returns release != nil if the caller owns
// the lock and should compile binPath, or release == nil if another process already
// populated binPath while waiting.
func acquireCompileLock(ctx context.Context, binPath string) (release func(), ready bool, err error) {
	lockPath := binPath + ".lock"
	const staleAge = 90 * time.Second

	for {
		if info, statErr := os.Stat(binPath); statErr == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return nil, true, nil
		}
		f, openErr := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if openErr == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			// Re-check after acquiring lock in case the previous holder just finished.
			if info, statErr := os.Stat(binPath); statErr == nil && info.Mode().IsRegular() && info.Size() > 0 {
				_ = os.Remove(lockPath)
				return nil, true, nil
			}
			return func() { _ = os.Remove(lockPath) }, false, nil
		}
		if !os.IsExist(openErr) {
			// Ensure parent dir exists or surface real filesystem errors cleanly.
			if _, dirErr := os.Stat(filepath.Dir(lockPath)); dirErr != nil {
				return nil, false, openErr
			}
			return nil, false, openErr
		}
		// Break stale locks left behind by a crashed compile.
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > staleAge {
			_ = os.Remove(lockPath)
			continue
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, false, ctx.Err()
		case <-timer.C:
		}
	}
}
