package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func extractQuotedStrings(block string) map[string]bool {
	re := regexp.MustCompile(`"([^"]+)"`)
	out := make(map[string]bool)
	for _, m := range re.FindAllStringSubmatch(block, -1) {
		out[strings.ToLower(strings.TrimSpace(m[1]))] = true
	}
	return out
}

func extractDelimitedBlock(src, marker, openDelim, closeDelim string) (string, bool) {
	idx := strings.Index(src, marker)
	if idx < 0 {
		return "", false
	}
	rest := src[idx+len(marker):]
	start := strings.Index(rest, openDelim)
	if start < 0 {
		return "", false
	}
	rest = rest[start+len(openDelim):]
	end := strings.Index(rest, closeDelim)
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

func TestCUABlocklistParityAcrossGoSwiftAndCSharp(t *testing.T) {
	// Ensure the real CoreServicesUIAgent bundle ID is present and the bogus ID is gone.
	if !blockedCUABundleIDs["com.apple.coreservices.uiagent"] {
		t.Fatal("Go blockedCUABundleIDs missing real bundle ID com.apple.coreservices.uiagent")
	}
	if blockedCUABundleIDs["com.apple.coreservices.coreservicesuiagent"] {
		t.Fatal("Go blockedCUABundleIDs still contains non-existent com.apple.coreservices.coreservicesuiagent")
	}
	if !blockedCUAAppNames["coreservicesuiagent"] {
		t.Fatal("Go blockedCUAAppNames missing coreservicesuiagent")
	}

	swiftBytes, err := os.ReadFile("cua_helper_darwin.swift")
	if err != nil {
		t.Fatalf("read cua_helper_darwin.swift: %v", err)
	}
	swiftSrc := string(swiftBytes)

	swiftBundleBlock, ok := extractDelimitedBlock(swiftSrc, "private let blockedBundleIDs: Set<String> =", "[", "]")
	if !ok {
		t.Fatal("could not locate blockedBundleIDs in cua_helper_darwin.swift")
	}
	swiftBundles := extractQuotedStrings(swiftBundleBlock)
	for bid := range blockedCUABundleIDs {
		if strings.HasPrefix(bid, "com.apple.") && !swiftBundles[bid] {
			t.Errorf("Swift blockedBundleIDs missing macOS bundle ID %q", bid)
		}
	}
	for bid := range swiftBundles {
		if !blockedCUABundleIDs[bid] {
			t.Errorf("Swift blockedBundleIDs has extra entry %q not in Go blockedCUABundleIDs", bid)
		}
	}

	swiftNameBlock, ok := extractDelimitedBlock(swiftSrc, "private let blockedAppNames: Set<String> =", "[", "]")
	if !ok {
		t.Fatal("could not locate blockedAppNames in cua_helper_darwin.swift")
	}
	swiftNames := extractQuotedStrings(swiftNameBlock)
	for name := range swiftNames {
		if !blockedCUAAppNames[name] {
			t.Errorf("Swift blockedAppNames has extra entry %q not in Go blockedCUAAppNames", name)
		}
	}
	for _, mustHave := range []string{"securityagent", "keychain access", "coreautha", "coreservicesuiagent", "loginwindow", "authorizationhost"} {
		if !swiftNames[mustHave] {
			t.Errorf("Swift blockedAppNames missing %q", mustHave)
		}
	}

	csBytes, err := os.ReadFile("cua_helper_windows.cs")
	if err != nil {
		t.Fatalf("read cua_helper_windows.cs: %v", err)
	}
	csBlock, ok := extractDelimitedBlock(string(csBytes), "BlockedApps = new HashSet<string>", "{", "}")
	if !ok {
		t.Fatal("could not locate BlockedApps in cua_helper_windows.cs")
	}
	csBlocked := extractQuotedStrings(csBlock)
	for bid := range blockedCUABundleIDs {
		if !csBlocked[bid] {
			t.Errorf("C# BlockedApps missing blocked bundle/exe %q", bid)
		}
	}
	for name := range blockedCUAAppNames {
		if !csBlocked[name] {
			t.Errorf("C# BlockedApps missing blocked app name %q", name)
		}
	}
}

type recordingCUABackend struct {
	mu          sync.Mutex
	gen         atomic.Uint64
	ops         []string
	params      []map[string]any
	hasDeadline []bool
	deadlines   []time.Time
}

func (r *recordingCUABackend) Generation() uint64 { return r.gen.Load() }

func (r *recordingCUABackend) Call(ctx context.Context, op string, params map[string]any) (json.RawMessage, error) {
	dl, ok := ctx.Deadline()
	r.mu.Lock()
	r.ops = append(r.ops, op)
	r.params = append(r.params, params)
	r.hasDeadline = append(r.hasDeadline, ok)
	r.deadlines = append(r.deadlines, dl)
	r.mu.Unlock()
	if op == "list_windows" {
		return json.RawMessage(`{"accessibility":true,"screen_recording":true,"windows":[{"window_id":101,"pid":11,"app":"Calculator","bundle_id":"com.apple.calculator","title":"Calculator","frontmost":true,"is_on_screen":true}]}`), nil
	}
	return json.RawMessage(`{"action":"drag","method":"cg_hid_drag"}`), nil
}

func (r *recordingCUABackend) Close() error { return nil }

func TestCUAPolicyDecoratorEnforcesAllowedAppsDeadlinesAndMobileBridge(t *testing.T) {
	rec := &recordingCUABackend{}
	rec.gen.Store(3)

	wrapped := newPolicyCUABackend(rec, []string{"Calculator"}, true)
	gp, ok := wrapped.(cuaGenerationProvider)
	if !ok || gp.Generation() != 3 {
		t.Fatalf("expected Generation() == 3 through policy decorator, ok=%v", ok)
	}

	// Caller trying to clear allowed_apps or disable background_only must be overridden.
	if _, err := wrapped.Call(context.Background(), "act", map[string]any{
		"action":          "wait",
		"allowed_apps":    []string{},
		"background_only": false,
		"timeout_ms":      25000,
	}); err != nil {
		t.Fatalf("wrapped.Call failed: %v", err)
	}

	if len(rec.params) != 1 || !rec.hasDeadline[0] {
		t.Fatalf("expected deadline on CUA Call, got hasDeadline=%v", rec.hasDeadline)
	}
	gotAllowed, _ := rec.params[0]["allowed_apps"].([]string)
	if len(gotAllowed) != 1 || gotAllowed[0] != "Calculator" {
		t.Fatalf("policy decorator failed to enforce allowed_apps, got %#v", rec.params[0]["allowed_apps"])
	}
	if bg, _ := rec.params[0]["background_only"].(bool); !bg {
		t.Fatalf("policy decorator failed to enforce background_only=true, got %#v", rec.params[0]["background_only"])
	}
	if rem := time.Until(rec.deadlines[0]); rem < 38*time.Second {
		t.Fatalf("expected act deadline scaled for timeout_ms=25000 (~45s), got remaining %v", rem)
	}

	// Verify NewServer wraps CUA before giving it to the mobile-to-desktop bridge.
	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		AllowedApps:     []string{"Simulator"},
		BackgroundOnly:  true,
		CUABackend:      rec,
	})
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}

	mob, ok := srv.mobile.(*defaultMobileBackend)
	if !ok {
		t.Fatalf("expected defaultMobileBackend, got %T", srv.mobile)
	}
	// Call through mobile's cua reference directly without passing allowed_apps.
	if _, err := mob.cua.Call(context.Background(), "list_windows", map[string]any{}); err != nil {
		t.Fatalf("mob.cua.Call failed: %v", err)
	}
	last := rec.params[len(rec.params)-1]
	mobAllowed, _ := last["allowed_apps"].([]string)
	if len(mobAllowed) != 1 || mobAllowed[0] != "Simulator" {
		t.Fatalf("mobile-to-desktop bridge did not receive server allowed_apps, got %#v", last["allowed_apps"])
	}
	if bg, _ := last["background_only"].(bool); !bg {
		t.Fatalf("mobile-to-desktop bridge did not receive background_only=true, got %#v", last["background_only"])
	}
	if !rec.hasDeadline[len(rec.hasDeadline)-1] {
		t.Fatal("mobile-to-desktop bridge call missing deadline")
	}
}

func TestCUAStrictTypedDecodingAndDragAliasAndValidActions(t *testing.T) {
	rec := &recordingCUABackend{}
	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      rec,
	})
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}

	// Bad types and unknown fields must fail fast rather than silently coercing window_id to 0.
	badInspectPayloads := []string{
		`{"window_id":"101"}`,
		`{"window_id":true}`,
		`{"window_id":-1}`,
		`{"pid":"123"}`,
		`{"unknown_field":1}`,
		`{"scope":"invalid"}`,
	}
	for _, raw := range badInspectPayloads {
		if _, err := srv.toolUIInspect(context.Background(), json.RawMessage(raw)); err == nil {
			t.Errorf("toolUIInspect(%s) should have rejected invalid args", raw)
		}
	}

	if _, err := srv.toolUIScreenshot(context.Background(), json.RawMessage(`{"window_id":"101"}`)); err == nil {
		t.Error("toolUIScreenshot should reject string window_id")
	}
	if _, err := srv.toolUIListWindows(context.Background(), json.RawMessage(`{"bogus":true}`)); err == nil {
		t.Error("toolUIListWindows should reject unknown field")
	}

	// Unsupported action "key" lists valid actions and hints "hotkey".
	if _, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"key","keys":["enter"]}`)); err == nil || !strings.Contains(err.Error(), "hotkey") || !strings.Contains(err.Error(), "valid actions:") {
		t.Fatalf("expected actionable hotkey hint on action='key', got %v", err)
	}

	// drag accepts x/y/dx/dy and normalizes to from_x/from_y/to_x/to_y.
	if _, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"drag","window_id":101,"x":50,"y":60,"dx":120,"dy":-20}`)); err != nil {
		t.Fatalf("drag with x/y/dx/dy should succeed, got %v", err)
	}
	lastAct := rec.params[len(rec.params)-1]
	if lastAct["from_x"] != 50.0 || lastAct["from_y"] != 60.0 || lastAct["to_x"] != 170.0 || lastAct["to_y"] != 40.0 {
		t.Fatalf("unexpected normalized drag params: %#v", lastAct)
	}
	if _, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"drag","window_id":101,"x":50}`)); err == nil || !strings.Contains(err.Error(), "from_x") || !strings.Contains(err.Error(), "dx") {
		t.Fatalf("expected drag error mentioning both shapes, got %v", err)
	}
}

func TestCUASchemaMatchesStrictDecodersAndHelperActions(t *testing.T) {
	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      &recordingCUABackend{},
	})
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}

	// Ensure every documented schema property decodes cleanly through the strict Go decoder.
	byName := make(map[string]ToolDef)
	for _, td := range srv.tools {
		byName[td.Name] = td
	}
	checks := []struct {
		name string
		newT func() any
	}{
		{"ui_list_windows", func() any { return new(uiListWindowsArgs) }},
		{"ui_inspect", func() any { return new(uiInspectArgs) }},
		{"ui_screenshot", func() any { return new(uiScreenshotArgs) }},
		{"ui_act", func() any { return new(uiActArgs) }},
		{"browser_read_page", func() any { return new(browserReadPageArgs) }},
	}
	for _, tc := range checks {
		td, ok := byName[tc.name]
		if !ok {
			t.Fatalf("missing tool %s", tc.name)
		}
		sample := map[string]any{}
		for prop, schema := range td.InputSchema.Properties {
			switch schema.Type {
			case "string":
				sample[prop] = "x"
			case "integer":
				sample[prop] = 1
			case "number":
				sample[prop] = 1.5
			case "boolean":
				sample[prop] = true
			case "array":
				sample[prop] = []string{"a"}
			case "object":
				sample[prop] = map[string]any{"x": 1, "y": 2, "width": 10, "height": 10}
			}
		}
		raw, err := json.Marshal(sample)
		if err != nil {
			t.Fatal(err)
		}
		if err := decodeStrictCUAArgs(raw, tc.newT()); err != nil {
			t.Errorf("schema-vs-decoder mismatch on %s: %v", tc.name, err)
		}
	}

	// Ensure Swift and C# validActions match Go's validUIActActions.
	swiftBytes, err := os.ReadFile("cua_helper_darwin.swift")
	if err != nil {
		t.Fatal(err)
	}
	swiftBlock, ok := extractDelimitedBlock(string(swiftBytes), "private static let validActions: [String] =", "[", "]")
	if !ok {
		t.Fatal("missing validActions in cua_helper_darwin.swift")
	}
	swiftActions := extractQuotedStrings(swiftBlock)

	csBytes, err := os.ReadFile("cua_helper_windows.cs")
	if err != nil {
		t.Fatal(err)
	}
	csBlock, ok := extractDelimitedBlock(string(csBytes), "ValidActions = new string[]", "{", "}")
	if !ok {
		t.Fatal("missing ValidActions in cua_helper_windows.cs")
	}
	csActions := extractQuotedStrings(csBlock)

	for _, act := range validUIActActions {
		if !swiftActions[act] {
			t.Errorf("Swift validActions missing %q", act)
		}
		if !csActions[act] {
			t.Errorf("C# ValidActions missing %q", act)
		}
	}
}

func TestCUARefGuardBoundedAndGenerationReset(t *testing.T) {
	var g cuaRefGuard
	for snap := 1; snap <= 8; snap++ {
		g.Record(1, snap, map[string]string{"s" + string(rune('0'+snap)) + ":e2": "SecurityAgent"})
	}
	if len(g.snapshots) != 5 {
		t.Fatalf("expected cuaRefGuard to retain at most 5 snapshots, got %d", len(g.snapshots))
	}
	// Snapshots 1..3 should be evicted; 4..8 retained.
	if g.IsBlocked(1, "s3:e2") {
		t.Fatal("expected evicted snapshot s3:e2 not to remain in ref guard")
	}
	if !g.IsBlocked(1, "s4:e2") || !g.IsBlocked(1, "s8:e2") || !g.IsBlocked(1, "e2") {
		t.Fatal("expected retained snapshots s4..s8 and latest bare e2 to be blocked")
	}
	// Helper restart increments generation -> old generation refs are invalidated.
	if g.IsBlocked(2, "s8:e2") || g.IsBlocked(2, "e2") {
		t.Fatal("expected generation bump to invalidate previous helper generation refs")
	}
}

func TestCUACompileLockSingleFlightAndStaleRecovery(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "cua-helper-test")

	// 1. Stale lock older than 90s is recovered automatically.
	lockPath := binPath + ".lock"
	if err := os.WriteFile(lockPath, []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(lockPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	release, ready, err := acquireCompileLock(context.Background(), binPath)
	if err != nil || ready || release == nil {
		t.Fatalf("expected stale lock acquisition, got ready=%v release=%v err=%v", ready, release != nil, err)
	}

	// 2. Second caller waits until first creates binPath and releases lock.
	var secondReady bool
	var secondErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rel2, rdy2, err2 := acquireCompileLock(context.Background(), binPath)
		if rel2 != nil {
			rel2()
		}
		secondReady = rdy2
		secondErr = err2
	}()

	time.Sleep(150 * time.Millisecond)
	if err := os.WriteFile(binPath, []byte("compiled-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	release()
	wg.Wait()

	if secondErr != nil || !secondReady {
		t.Fatalf("expected second waiter to observe ready binary, got ready=%v err=%v", secondReady, secondErr)
	}
}

func TestCUARetestFindingsPerCallBackgroundOnlyResizeOriginAndWindowIDPrecedence(t *testing.T) {
	// 1. Server with BackgroundOnly=false still enforces per-call background_only=true.
	rec := &recordingCUABackend{}
	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		BackgroundOnly:  false,
		CUABackend:      rec,
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	blockedPayloads := []struct {
		name string
		body string
	}{
		{"activate", `{"action":"activate","window_id":101,"background_only":true}`},
		{"raise", `{"action":"raise","window_id":101,"background_only":true}`},
		{"drag", `{"action":"drag","window_id":101,"x":10,"y":10,"dx":20,"dy":0,"background_only":true}`},
		{"move", `{"action":"move","window_id":101,"x":10,"y":10,"background_only":true}`},
		{"explicit_bg_false", `{"action":"click","window_id":101,"x":10,"y":10,"background":false,"background_only":true}`},
		{"explicit_activate", `{"action":"click","window_id":101,"x":10,"y":10,"activate":true,"background_only":true}`},
		{"paste", `{"action":"type","window_id":101,"text":"hi","method":"paste","background_only":true}`},
		{"untargeted_type", `{"action":"type","text":"hi","background_only":true}`},
		{"untargeted_hotkey", `{"action":"hotkey","keys":["cmd","c"],"background_only":true}`},
	}
	for _, tc := range blockedPayloads {
		if _, err := srv.toolUIAct(context.Background(), json.RawMessage(tc.body)); err == nil {
			t.Errorf("per-call background_only=true should block %s", tc.name)
		}
	}

	// Targeted click with per-call background_only=true succeeds and forwards strict flags.
	if _, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"click","window_id":101,"x":10,"y":10,"background_only":true}`)); err != nil {
		t.Fatalf("targeted per-call background_only click failed: %v", err)
	}
	last := rec.params[len(rec.params)-1]
	if last["background"] != true || last["activate"] != false || last["background_only"] != true {
		t.Fatalf("expected strict background params forwarded, got %#v", last)
	}

	// ui_screenshot with per-call background_only=true forwards background_only=true.
	if _, err := srv.toolUIScreenshot(context.Background(), json.RawMessage(`{"window_id":101,"background_only":true}`)); err != nil {
		t.Fatalf("per-call background_only screenshot failed: %v", err)
	}
	lastShot := rec.params[len(rec.params)-1]
	if lastShot["background_only"] != true {
		t.Fatalf("expected screenshot background_only=true forwarded, got %#v", lastShot)
	}

	// 2. Server with BackgroundOnly=true cannot be weakened by per-call background_only=false.
	recStrict := &recordingCUABackend{}
	strictSrv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		BackgroundOnly:  true,
		CUABackend:      recStrict,
	})
	if err != nil {
		t.Fatalf("New strict failed: %v", err)
	}
	if _, err := strictSrv.toolUIAct(context.Background(), json.RawMessage(`{"action":"click","window_id":101,"x":10,"y":10,"background_only":false}`)); err == nil || !strings.Contains(err.Error(), "cannot override") {
		t.Fatalf("expected server --background-only to reject background_only=false on ui_act, got %v", err)
	}
	if _, err := strictSrv.toolUIScreenshot(context.Background(), json.RawMessage(`{"window_id":101,"background_only":false}`)); err == nil || !strings.Contains(err.Error(), "cannot override") {
		t.Fatalf("expected server --background-only to reject background_only=false on ui_screenshot, got %v", err)
	}

	// 3. resize_window validates partial origin and forwards full x/y/width/height.
	if _, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"resize_window","window_id":101,"width":500,"height":400,"x":20}`)); err == nil {
		t.Fatal("expected resize_window with only x (missing y) to fail")
	}
	if _, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"resize_window","window_id":101,"width":500,"height":400,"y":30}`)); err == nil {
		t.Fatal("expected resize_window with only y (missing x) to fail")
	}
	if _, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"resize_window","window_id":101,"width":500,"height":400,"x":20,"y":30}`)); err != nil {
		t.Fatalf("resize_window with full x/y/width/height failed: %v", err)
	}
	lastResize := rec.params[len(rec.params)-1]
	if lastResize["x"] != float64(20) || lastResize["y"] != float64(30) || lastResize["width"] != float64(500) || lastResize["height"] != float64(400) {
		t.Fatalf("expected resize_window to forward x/y/width/height, got %#v", lastResize)
	}

	// 4. scroll with both window_id and child renderer pid + coord_space='screen' preserves both cleanly.
	if _, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"scroll","window_id":101,"pid":999,"x":200,"y":300,"coord_space":"screen","dy":-3,"screenshot_after":true}`)); err != nil {
		t.Fatalf("scroll with window_id + pid + coord_space=screen failed: %v", err)
	}
	lastScroll := rec.params[len(rec.params)-1]
	if lastScroll["window_id"] != 101 || lastScroll["pid"] != 999 || lastScroll["coord_space"] != "screen" {
		t.Fatalf("expected scroll to preserve window_id=101, pid=999, coord_space=screen, got %#v", lastScroll)
	}
}

func TestUIInspectBrowserOptionsForwardingAndValidation(t *testing.T) {
	rec := &recordingCUABackend{}
	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      rec,
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	// Reject invalid browser/text/node bounds and conflicting root selectors.
	badPayloads := []string{
		`{"window_id":101,"max_depth":0}`,
		`{"window_id":101,"max_nodes":0}`,
		`{"window_id":101,"max_text_length":0}`,
		`{"window_id":101,"max_text_length":-5}`,
		`{"window_id":101,"subrole_root":"iOSContentGroup","web_only":true}`,
		`{"window_id":101,"subrole_root":"iOSContentGroup","role_root":"AXWebArea"}`,
	}
	for _, raw := range badPayloads {
		if _, err := srv.toolUIInspect(context.Background(), json.RawMessage(raw)); err == nil {
			t.Errorf("toolUIInspect(%s) should have failed validation", raw)
		}
	}

	// Valid browser-focused ui_inspect forwards web_only, role_root, max_text_length, and expanded max_nodes.
	if _, err := srv.toolUIInspect(context.Background(), json.RawMessage(`{"window_id":101,"web_only":true,"role_root":"AXWebArea","max_text_length":1200,"max_nodes":800,"max_depth":20}`)); err != nil {
		t.Fatalf("toolUIInspect with browser options failed: %v", err)
	}
	last := rec.params[len(rec.params)-1]
	if last["web_only"] != true || last["role_root"] != "AXWebArea" || last["max_text_length"] != 1200 || last["max_nodes"] != 800 || last["max_depth"] != 20 {
		t.Fatalf("unexpected forwarded inspect params: %#v", last)
	}
}
