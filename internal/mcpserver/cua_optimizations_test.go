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

	// Unsupported action "press_key" lists valid actions and hints "key" or "hotkey",
	// while action="key" with key="enter" succeeds ([D-P1-5]).
	if _, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"press_key","keys":["enter"]}`)); err == nil || !strings.Contains(err.Error(), "hotkey") || !strings.Contains(err.Error(), "valid actions:") {
		t.Fatalf("expected actionable key/hotkey hint on action='press_key', got %v", err)
	}
	if _, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"key","window_id":101,"key":"enter"}`)); err != nil {
		t.Fatalf("action='key' with key='enter' should succeed, got %v", err)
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
		{"browser_eval", func() any { return new(browserEvalArgs) }},
		{"browser_tab", func() any { return new(browserTabArgs) }},
		{"browser_cdp", func() any { return new(browserCDPArgs) }},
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
		`{"window_id":101,"root_ref":"s1:e4","web_only":true}`,
		`{"window_id":101,"root_ref":"s1:e4","role_root":"dialog"}`,
		`{"window_id":101,"root_ref":"s1:e4","subrole_root":"iOSContentGroup"}`,
	}
	for _, raw := range badPayloads {
		if _, err := srv.toolUIInspect(context.Background(), json.RawMessage(raw)); err == nil {
			t.Errorf("toolUIInspect(%s) should have failed validation", raw)
		}
	}

	// Valid browser-focused ui_inspect forwards web_only, role_root, roles, max_text_length, and expanded max_nodes.
	if _, err := srv.toolUIInspect(context.Background(), json.RawMessage(`{"window_id":101,"web_only":true,"role_root":"dialog","roles":["textarea","button"],"max_text_length":1200,"max_nodes":800,"max_depth":20}`)); err != nil {
		t.Fatalf("toolUIInspect with browser/dialog options failed: %v", err)
	}
	last := rec.params[len(rec.params)-1]
	if last["web_only"] != true || last["role_root"] != "dialog" || last["max_text_length"] != 1200 || last["max_nodes"] != 800 || last["max_depth"] != 20 {
		t.Fatalf("unexpected forwarded inspect params: %#v", last)
	}
	rolesVal, ok := last["roles"].([]string)
	if !ok || len(rolesVal) != 2 || rolesVal[0] != "textarea" || rolesVal[1] != "button" {
		t.Fatalf("unexpected forwarded roles: %#v", last["roles"])
	}

	// root_ref without explicit window_id forwards root_ref directly without picking frontmost window_id.
	prevLen := len(rec.ops)
	if _, err := srv.toolUIInspect(context.Background(), json.RawMessage(`{"root_ref":"s1:e42","roles":["input"]}`)); err != nil {
		t.Fatalf("toolUIInspect with root_ref failed: %v", err)
	}
	if len(rec.ops) != prevLen+1 || rec.ops[len(rec.ops)-1] != "inspect" {
		t.Fatalf("expected direct inspect op for root_ref without list_windows, got ops=%v", rec.ops[prevLen:])
	}
	rootLast := rec.params[len(rec.params)-1]
	if rootLast["root_ref"] != "s1:e42" || rootLast["window_id"] != nil {
		t.Fatalf("unexpected root_ref inspect params: %#v", rootLast)
	}

	// ui_screenshot rejects web_only + full_screen and forwards web_only cleanly.
	if _, err := srv.toolUIScreenshot(context.Background(), json.RawMessage(`{"full_screen":true,"web_only":true}`)); err == nil || !strings.Contains(err.Error(), "web_only") {
		t.Fatalf("expected web_only+full_screen rejection, got %v", err)
	}
	if _, err := srv.toolUIScreenshot(context.Background(), json.RawMessage(`{"window_id":101,"web_only":true}`)); err != nil {
		t.Fatalf("toolUIScreenshot with web_only failed: %v", err)
	}
	shotLast := rec.params[len(rec.params)-1]
	if shotLast["web_only"] != true || shotLast["window_id"] != 101 {
		t.Fatalf("unexpected forwarded screenshot params: %#v", shotLast)
	}
}

type preparingCUABackend struct {
	prepareDuration    time.Duration
	prepareHadDeadline bool
	callRemaining      time.Duration
}

func (p *preparingCUABackend) Prepare(ctx context.Context) error {
	_, p.prepareHadDeadline = ctx.Deadline()
	time.Sleep(p.prepareDuration)
	return nil
}

func (p *preparingCUABackend) Call(ctx context.Context, _ string, _ map[string]any) (json.RawMessage, error) {
	if dl, ok := ctx.Deadline(); ok {
		p.callRemaining = time.Until(dl)
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func (p *preparingCUABackend) Close() error { return nil }

func TestPolicyCUABackendRunsPreparerBeforeOpTimeout(t *testing.T) {
	inner := &preparingCUABackend{prepareDuration: 120 * time.Millisecond}
	policy := &policyCUABackend{
		inner: inner,
		timeoutFn: func(string, map[string]any) time.Duration {
			return 200 * time.Millisecond
		},
	}

	if _, err := policy.Call(context.Background(), "status", nil); err != nil {
		t.Fatalf("policy.Call failed: %v", err)
	}
	if inner.prepareHadDeadline {
		t.Fatal("expected Prepare() to receive parent context without per-op timeout")
	}
	if inner.callRemaining < 120*time.Millisecond {
		t.Fatalf("expected Call() to receive fresh ~200ms op budget after Prepare(), got %v", inner.callRemaining)
	}
}

func TestCUAPolicyAllowsOCRImageWithoutTargetAppAndDeadline(t *testing.T) {
	rec := &recordingCUABackend{}
	wrapped := newPolicyCUABackend(rec, []string{"Calculator"}, true)

	if _, err := wrapped.Call(context.Background(), "ocr_image", map[string]any{
		"image_base64": "aGVsbG8=",
		"languages":    []string{"zh-Hans", "en-US"},
	}); err != nil {
		t.Fatalf("ocr_image Call failed: %v", err)
	}
	if len(rec.params) != 1 || !rec.hasDeadline[0] {
		t.Fatalf("expected deadline on ocr_image Call, got hasDeadline=%v", rec.hasDeadline)
	}
	gotAllowed, ok := rec.params[0]["allowed_apps"].([]string)
	if !ok || len(gotAllowed) != 0 {
		t.Fatalf("ocr_image should not require a target app in allowed_apps, got %#v", rec.params[0]["allowed_apps"])
	}
	rem := time.Until(rec.deadlines[0])
	if rem < 15*time.Second || rem > 22*time.Second {
		t.Fatalf("expected ~20s deadline for ocr_image, got remaining %v", rem)
	}

	// Regular desktop ops still strictly enforce allowed_apps.
	if _, err := wrapped.Call(context.Background(), "list_windows", map[string]any{}); err != nil {
		t.Fatalf("list_windows Call failed: %v", err)
	}
	listAllowed, _ := rec.params[1]["allowed_apps"].([]string)
	if len(listAllowed) != 1 || listAllowed[0] != "Calculator" {
		t.Fatalf("expected list_windows to keep allowed_apps=[Calculator], got %#v", rec.params[1]["allowed_apps"])
	}
}

type batchScreenshotCUABackend struct {
	mu       sync.Mutex
	actCalls []map[string]any
	shotSeq  int
}

func (b *batchScreenshotCUABackend) Call(_ context.Context, op string, params map[string]any) (json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch op {
	case "list_windows":
		return json.RawMessage(`{"accessibility":true,"screen_recording":true,"windows":[{"window_id":101,"pid":11,"app":"Calculator","bundle_id":"com.apple.calculator","title":"Calculator","frontmost":true,"is_on_screen":true}]}`), nil
	case "screenshot":
		b.shotSeq++
		return json.RawMessage(`{"full_screen":false,"capture_engine":"screencapturekit","image_width":10,"image_height":10,"scale_x":1,"scale_y":1,"mime_type":"image/png","bytes":4,"image_base64":"AAAA"}`), nil
	case "act":
		cp := make(map[string]any, len(params))
		for k, v := range params {
			cp[k] = v
		}
		b.actCalls = append(b.actCalls, cp)
		return json.RawMessage(`{"action":"click","method":"cg_hid","background":false}`), nil
	default:
		return json.RawMessage(`{"ok":true}`), nil
	}
}

func (b *batchScreenshotCUABackend) Close() error { return nil }

func TestRunBatchDefaultsStepDelayHoldFocusArgumentsAndImageTruncation(t *testing.T) {
	cua := &batchScreenshotCUABackend{}
	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      cua,
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	// 1. defaults merges applicable keys per tool (coord_space applies to ui_act, skipped on ui_screenshot),
	//    arguments object shorthand overrides defaults, hold_focus suppresses intermediate restore_focus
	//    and restores once on the final ui_act step, and step_delay_ms sleeps between steps.
	batchArgs := map[string]any{
		"defaults": map[string]any{
			"window_id":   101,
			"coord_space": "window",
		},
		"step_delay_ms": 35,
		"hold_focus":    true,
		"steps": []map[string]any{
			{
				"tool": "ui_act",
				"arguments": map[string]any{
					"action":     "click",
					"x":          10,
					"y":          20,
					"background": false,
				},
			},
			{
				"tool":      "ui_screenshot",
				"arguments": map[string]any{"format": "png"},
			},
			{
				"tool": "ui_act",
				"arguments": map[string]any{
					"action":      "type",
					"text":        "hello",
					"coord_space": "screen", // overrides defaults
					"background":  false,
				},
			},
			{
				"tool": "ui_act",
				"arguments": map[string]any{
					"action":     "hotkey",
					"keys":       []string{"enter"},
					"background": false,
				},
			},
		},
	}
	raw, err := json.Marshal(batchArgs)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out, err := srv.toolRunBatch(context.Background(), raw)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("toolRunBatch failed: %v", err)
	}
	// 4 steps -> 3 inter-step delays of 35ms each (~105ms).
	if elapsed < 80*time.Millisecond {
		t.Fatalf("expected step_delay_ms=35 across 4 steps to sleep >= 80ms, took %v", elapsed)
	}
	var parsed struct {
		CompletedSteps  int  `json:"completed_steps"`
		StoppedEarly    bool `json:"stopped_early"`
		ImagesTruncated bool `json:"images_truncated"`
		OmittedImages   int  `json:"omitted_images"`
		Steps           []struct {
			OK bool `json:"ok"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(out.Text), &parsed); err != nil {
		t.Fatalf("unmarshal batch output: %v (%s)", err, out.Text)
	}
	if parsed.CompletedSteps != 4 || parsed.StoppedEarly || parsed.ImagesTruncated || parsed.OmittedImages != 0 {
		t.Fatalf("unexpected batch outcome: %+v (%s)", parsed, out.Text)
	}
	for i, st := range parsed.Steps {
		if !st.OK {
			t.Fatalf("step %d failed unexpectedly: %s", i, out.Text)
		}
	}
	if len(cua.actCalls) != 3 {
		t.Fatalf("expected 3 ui_act calls, got %d", len(cua.actCalls))
	}
	// Step 0 (intermediate): defaults merged, restore_focus=false injected.
	if cua.actCalls[0]["window_id"] != 101 || cua.actCalls[0]["coord_space"] != "window" || cua.actCalls[0]["restore_focus"] != false {
		t.Fatalf("unexpected step 0 act params: %#v", cua.actCalls[0])
	}
	// Step 2 (intermediate): step coord_space overrides defaults, restore_focus=false injected.
	if cua.actCalls[1]["window_id"] != 101 || cua.actCalls[1]["coord_space"] != "screen" || cua.actCalls[1]["restore_focus"] != false {
		t.Fatalf("unexpected step 2 act params: %#v", cua.actCalls[1])
	}
	// Step 3 (final ui_act): restore_focus=true injected.
	if cua.actCalls[2]["window_id"] != 101 || cua.actCalls[2]["restore_focus"] != true {
		t.Fatalf("unexpected final ui_act params: %#v", cua.actCalls[2])
	}

	// 2. Explicit negative step_delay_ms fails validation.
	if _, err := srv.toolRunBatch(context.Background(), json.RawMessage(`{"step_delay_ms":-5,"steps":[{"tool":"ui_list_windows"}]}`)); err == nil {
		t.Fatal("expected negative step_delay_ms to fail")
	}

	// 3. Explicit step restore_focus=false on the final ui_act is respected under hold_focus=true.
	cua.actCalls = nil
	explicitRaw := json.RawMessage(`{"hold_focus":true,"defaults":{"window_id":101},"steps":[{"tool":"ui_act","arguments":{"action":"click","x":1,"y":2,"background":false,"restore_focus":false}}]}`)
	if _, err := srv.toolRunBatch(context.Background(), explicitRaw); err != nil {
		t.Fatalf("explicit restore_focus batch failed: %v", err)
	}
	if len(cua.actCalls) != 1 || cua.actCalls[0]["restore_focus"] != false {
		t.Fatalf("expected explicit restore_focus=false to be preserved, got %#v", cua.actCalls)
	}

	// 4. More than maxBatchImages (4) reports images_truncated=true and omitted_images count.
	sixShots := make([]map[string]any, 6)
	for i := range sixShots {
		sixShots[i] = map[string]any{"tool": "ui_screenshot", "arguments": map[string]any{"format": "png"}}
	}
	truncRaw, _ := json.Marshal(map[string]any{
		"defaults": map[string]any{"window_id": 101},
		"steps":    sixShots,
	})
	truncOut, err := srv.toolReadBatch(context.Background(), truncRaw)
	if err != nil {
		t.Fatalf("toolReadBatch with 6 screenshots failed: %v", err)
	}
	if len(truncOut.Images) != maxBatchImages {
		t.Fatalf("expected %d returned images, got %d", maxBatchImages, len(truncOut.Images))
	}
	var truncParsed struct {
		ImagesTruncated bool `json:"images_truncated"`
		OmittedImages   int  `json:"omitted_images"`
	}
	if err := json.Unmarshal([]byte(truncOut.Text), &truncParsed); err != nil {
		t.Fatalf("unmarshal truncated batch output: %v", err)
	}
	if !truncParsed.ImagesTruncated || truncParsed.OmittedImages != 2 {
		t.Fatalf("expected images_truncated=true and omitted_images=2, got %+v (%s)", truncParsed, truncOut.Text)
	}
}

func TestOutputSchemaParityUIListWindowsMobileActAndBatch(t *testing.T) {
	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      &recordingCUABackend{},
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	byName := make(map[string]ToolDef, len(srv.tools))
	for _, td := range srv.tools {
		byName[td.Name] = td
	}

	// 1. run_batch & read_batch schemas expose arguments, defaults, step_delay_ms, hold_focus and updated docs.
	runBatch, ok := byName["run_batch"]
	if !ok {
		t.Fatal("missing run_batch")
	}
	for _, prop := range []string{"steps", "defaults", "step_delay_ms", "hold_focus"} {
		if _, exists := runBatch.InputSchema.Properties[prop]; !exists {
			t.Errorf("run_batch inputSchema missing property %q", prop)
		}
	}
	if _, exists := runBatch.InputSchema.Properties["steps"].Items.Properties["arguments"]; !exists {
		t.Error("run_batch step schema missing 'arguments' object shorthand")
	}
	for _, wantDoc := range []string{"from_x", "from_y", "to_x", "to_y", "wait_ms", "ocr_text", "wait_for_ocr", `"ocr":false`, "on_occluded", "raise", "move", `"steps":4`, `"unit":"line|pixel"`, `"engine":"auto|screencapturekit|screencapture"`, `"save_temp":false`, `"ref":"s1:e1`} {
		if !strings.Contains(runBatch.Description, wantDoc) {
			t.Errorf("run_batch description missing %q", wantDoc)
		}
	}
	if strings.Contains(runBatch.Description, `"ref":"e1`) {
		t.Error("run_batch description still contains legacy unqualified ref example \"e1\"")
	}
	if runBatch.OutputSchema == nil || runBatch.OutputSchema.Properties["images_truncated"].Type != "boolean" || runBatch.OutputSchema.Properties["omitted_images"].Type != "integer" {
		t.Fatalf("run_batch outputSchema missing images_truncated/omitted_images: %+v", runBatch.OutputSchema)
	}

	readBatch, ok := byName["read_batch"]
	if !ok {
		t.Fatal("missing read_batch")
	}
	for _, prop := range []string{"steps", "defaults", "step_delay_ms"} {
		if _, exists := readBatch.InputSchema.Properties[prop]; !exists {
			t.Errorf("read_batch inputSchema missing property %q", prop)
		}
	}
	if _, exists := readBatch.InputSchema.Properties["steps"].Items.Properties["arguments"]; !exists {
		t.Error("read_batch step schema missing 'arguments' object shorthand")
	}

	// 2. ui_list_windows outputSchema includes screen_locked, frontmost_app, helper_pid, helper_generation, bounds, layer, bundle_name, z_order, occluded_by.
	uiList, ok := byName["ui_list_windows"]
	if !ok || uiList.OutputSchema == nil {
		t.Fatal("missing ui_list_windows outputSchema")
	}
	for _, topProp := range []string{"screen_locked", "frontmost_app", "helper_pid", "helper_generation", "windows"} {
		if _, exists := uiList.OutputSchema.Properties[topProp]; !exists {
			t.Errorf("ui_list_windows outputSchema missing top-level property %q", topProp)
		}
	}
	winProps := uiList.OutputSchema.Properties["windows"].Items.Properties
	for _, winProp := range []string{"bounds", "layer", "bundle_name", "z_order", "occluded_by"} {
		if _, exists := winProps[winProp]; !exists {
			t.Errorf("ui_list_windows windows[] outputSchema missing property %q", winProp)
		}
	}

	// 3. mobile_act outputSchema exists and covers core action/detail/wait/capture fields + platform support annotation.
	mobAct, ok := byName["mobile_act"]
	if !ok || mobAct.OutputSchema == nil {
		t.Fatal("missing mobile_act outputSchema")
	}
	if mobAct.OutputSchema.Type != "object" {
		t.Fatalf("mobile_act outputSchema must be object, got %q", mobAct.OutputSchema.Type)
	}
	for _, prop := range []string{"action", "device_id", "platform", "backend", "method", "detail", "waited_ms", "changed", "settled", "inspect", "screenshot"} {
		if _, exists := mobAct.OutputSchema.Properties[prop]; !exists {
			t.Errorf("mobile_act outputSchema missing property %q", prop)
		}
	}
	actionDesc := mobAct.OutputSchema.Properties["action"].Description
	if !strings.Contains(actionDesc, "touch_path") || !strings.Contains(actionDesc, "pinch") {
		t.Errorf("mobile_act outputSchema action description should annotate platform support for stateful/pinch gestures, got %q", actionDesc)
	}
	detailProps := mobAct.OutputSchema.Properties["detail"].Properties
	for _, prop := range []string{"screen_on", "keyguard_locked", "stay_awake", "stay_on_mode", "current_app", "orientation", "width", "height", "elapsed_ms", "diff", "changed_ratio", "phase"} {
		if _, exists := detailProps[prop]; !exists {
			t.Errorf("mobile_act outputSchema detail missing status property %q", prop)
		}
	}

	// 4. Batch 3 additions: helper_pid/helper_generation on ui_list_windows, ui_act outputSchema,
	// and mobile_screenshot saved_*/sampled_points metadata.
	for _, prop := range []string{"helper_pid", "helper_generation"} {
		if _, exists := uiList.OutputSchema.Properties[prop]; !exists {
			t.Errorf("ui_list_windows outputSchema missing %q", prop)
		}
	}
	uiAct, ok := byName["ui_act"]
	if !ok || uiAct.OutputSchema == nil {
		t.Fatal("missing ui_act outputSchema")
	}
	for _, prop := range []string{"action", "method", "occluded", "occluded_by", "rebound_window_id", "settled_ms", "clipboard_used", "scrolled", "change_mad", "change_ratio", "waited_ms", "stable_ms"} {
		if _, exists := uiAct.OutputSchema.Properties[prop]; !exists {
			t.Errorf("ui_act outputSchema missing %q", prop)
		}
	}
	mobShot, ok := byName["mobile_screenshot"]
	if !ok || mobShot.OutputSchema == nil {
		t.Fatal("missing mobile_screenshot outputSchema")
	}
	for _, prop := range []string{"saved_path", "saved_mime_type", "saved_width", "saved_height", "save_error", "sampled_points", "ocr_engine", "ocr_error", "ocr_elements"} {
		if _, exists := mobShot.OutputSchema.Properties[prop]; !exists {
			t.Errorf("mobile_screenshot outputSchema missing %q", prop)
		}
	}
	for _, toolName := range []string{"ui_inspect", "ui_screenshot", "ui_act"} {
		td, ok := byName[toolName]
		if !ok || td.OutputSchema == nil {
			t.Fatalf("missing %s outputSchema", toolName)
		}
		for _, prop := range []string{"rebound_window_id", "previous_window_id"} {
			if _, exists := td.OutputSchema.Properties[prop]; !exists {
				t.Errorf("%s outputSchema missing %q", toolName, prop)
			}
		}
	}

	// 5. Batch step docs mention Batch 3 capabilities.
	for _, wantDoc := range []string{
		`"key":"enter|escape|tab`, `percent|fraction`, `"wait_for":"stable|change|settle"`, `"title_contains"`,
		`"include_image":true`, `"output_path"`, `"save_format":"png|jpeg"`, `"sample_points"`,
		`"method":"auto|paste|keystrokes|ime"`, `status|keep_awake`, `"enable":true`, `wakeup`,
	} {
		if !strings.Contains(runBatch.Description, wantDoc) {
			t.Errorf("run_batch description missing Batch 3 doc %q", wantDoc)
		}
	}
	for _, wantDoc := range []string{`"title_contains"`, `"include_image":true`, `"sample_points"`, `"save_format":"png|jpeg"`} {
		if !strings.Contains(readBatch.Description, wantDoc) {
			t.Errorf("read_batch description missing Batch 3 doc %q", wantDoc)
		}
	}
}

type rebindMockCUABackend struct {
	mu          sync.Mutex
	gen         atomic.Uint64
	listCalls   int
	activeWID   int
	activeTitle string
	lastOp      string
	lastParams  map[string]any
}

func (m *rebindMockCUABackend) Generation() uint64 { return m.gen.Load() }

func (m *rebindMockCUABackend) Call(_ context.Context, op string, params map[string]any) (json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastOp = op
	cp := make(map[string]any, len(params))
	for k, v := range params {
		cp[k] = v
	}
	m.lastParams = cp
	switch op {
	case "list_windows":
		m.listCalls++
		payload := map[string]any{
			"accessibility":    true,
			"screen_recording": true,
			"helper_pid":       4242,
			"windows": []map[string]any{
				{
					"window_id":    m.activeWID,
					"pid":          88,
					"app":          "WeChat",
					"bundle_id":    "com.tencent.xinWeChat",
					"title":        m.activeTitle,
					"frontmost":    true,
					"is_on_screen": true,
				},
			},
		}
		b, _ := json.Marshal(payload)
		return b, nil
	case "act", "inspect", "screenshot":
		wid, _ := paramInt(params["window_id"])
		if wid > 0 && wid != m.activeWID {
			return nil, errWindowNotFoundTest(wid)
		}
		if op == "inspect" {
			return json.RawMessage(`{"snapshot":1,"node_count":0,"truncated":false,"nodes":[]}`), nil
		}
		if op == "screenshot" {
			return json.RawMessage(`{"full_screen":false,"capture_engine":"screencapturekit","image_width":100,"image_height":80,"scale_x":1,"scale_y":1,"mime_type":"image/png","bytes":4,"image_base64":"AAAA"}`), nil
		}
		return json.RawMessage(`{"action":"click","method":"ax_hit_press","background":true}`), nil
	default:
		return json.RawMessage(`{"ok":true}`), nil
	}
}

func (m *rebindMockCUABackend) Close() error { return nil }

type windowNotFoundErr int

func (e windowNotFoundErr) Error() string {
	return "window_id " + strconvItoaTest(int(e)) + " not found"
}

func errWindowNotFoundTest(wid int) error { return windowNotFoundErr(wid) }

func strconvItoaTest(v int) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestBatch3DesktopWindowCachePercentKeyAndRebind(t *testing.T) {
	mock := &rebindMockCUABackend{activeWID: 301, activeTitle: "MiniProgram - HouseMap"}
	mock.gen.Store(7)

	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		AllowedApps:     []string{"WeChat"},
		CUABackend:      mock,
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	// 1. [D-P2-4] ui_list_windows exposes helper_pid and helper_generation and seeds cuaWindowCache.
	listJSON, err := srv.toolUIListWindows(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("toolUIListWindows failed: %v", err)
	}
	var listResp map[string]any
	if err := json.Unmarshal([]byte(listJSON), &listResp); err != nil {
		t.Fatalf("unmarshal list_windows: %v", err)
	}
	if respInt(listResp["helper_pid"]) != 4242 || respInt(listResp["helper_generation"]) != 7 {
		t.Fatalf("expected helper_pid=4242 and helper_generation=7, got %+v", listResp)
	}
	if mock.listCalls != 1 {
		t.Fatalf("expected 1 list_windows call, got %d", mock.listCalls)
	}

	// 2. [D-P1-4 / D-P1-5 / D-P2-1] Subsequent ui_act / ui_inspect / ui_screenshot with cached window_id=301
	//    perform ZERO redundant list_windows IPC calls, forward unified percent_divisor, and report settled_ms.
	actOut, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"click","window_id":301,"coord_space":"percent","x":50,"y":0.5,"wait_ms":25}`))
	if err != nil {
		t.Fatalf("cached window_id percent click failed: %v", err)
	}
	if mock.listCalls != 1 {
		t.Fatalf("expected cuaWindowCache hit to skip list_windows IPC (still 1), got %d", mock.listCalls)
	}
	if mock.lastParams["percent_divisor"] != 100.0 || mock.lastParams["wait_ms"] != 0 {
		t.Fatalf("expected percent_divisor=100 and Go-side non-blocking wait_ms=0 to helper, got %#v", mock.lastParams)
	}
	var actMap map[string]any
	_ = json.Unmarshal([]byte(actOut.Text), &actMap)
	if respInt(actMap["settled_ms"]) != 25 {
		t.Fatalf("expected settled_ms=25 on post-action wait, got %+v", actMap)
	}

	if _, err := srv.toolUIInspect(context.Background(), json.RawMessage(`{"window_id":301}`)); err != nil {
		t.Fatalf("cached window_id inspect failed: %v", err)
	}
	if _, err := srv.toolUIScreenshot(context.Background(), json.RawMessage(`{"window_id":301}`)); err != nil {
		t.Fatalf("cached window_id screenshot failed: %v", err)
	}
	if mock.listCalls != 1 {
		t.Fatalf("expected inspect+screenshot with cached window_id to make 0 extra list_windows calls, got %d", mock.listCalls)
	}

	// 3. [D-P1-5] Window rebuild changes window_id 301 -> 309; passing title_contains automatically
	//    evicts stale cache entry, rebinds to 309, retries, and reports rebound_window_id + previous_window_id.
	mock.mu.Lock()
	mock.activeWID = 309
	mock.mu.Unlock()
	rebindOut, err := srv.toolUIAct(context.Background(), json.RawMessage(`{"action":"key","window_id":301,"title_contains":"HouseMap","key":"escape"}`))
	if err != nil {
		t.Fatalf("expected automatic title_contains rebind from stale window_id 301 -> 309, got %v", err)
	}
	var rebindMap map[string]any
	_ = json.Unmarshal([]byte(rebindOut.Text), &rebindMap)
	if respInt(rebindMap["rebound_window_id"]) != 309 || respInt(rebindMap["previous_window_id"]) != 301 {
		t.Fatalf("expected rebound_window_id=309 and previous_window_id=301, got %+v", rebindMap)
	}
}

func TestDecodeStrictCUAArgsUnknownFieldHints(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		newDst    func() any
		wantSubs  []string
		avoidSubs []string
	}{
		{
			name:   "browser_cdp profile_dir alias",
			raw:    `{"action":"launch","profile_dir":"/tmp/p","url":"http://localhost:5180/"}`,
			newDst: func() any { return new(browserCDPArgs) },
			wantSubs: []string{
				`unknown field "profile_dir"`,
				`did you mean "user_data_dir"?`,
				`valid fields:`,
				`user_data_dir`,
			},
		},
		{
			name:   "browser_cdp camelCase userDataDir",
			raw:    `{"action":"launch","userDataDir":"/tmp/p"}`,
			newDst: func() any { return new(browserCDPArgs) },
			wantSubs: []string{
				`unknown field "userDataDir"`,
				`did you mean "user_data_dir"?`,
			},
		},
		{
			name:   "browser_cdp typo usr_data_dir",
			raw:    `{"action":"launch","usr_data_dir":"/tmp/p"}`,
			newDst: func() any { return new(browserCDPArgs) },
			wantSubs: []string{
				`unknown field "usr_data_dir"`,
				`did you mean "user_data_dir"?`,
			},
		},
		{
			name:   "browser_cdp method alias maps to cdp_method",
			raw:    `{"action":"send","method":"Page.reload"}`,
			newDst: func() any { return new(browserCDPArgs) },
			wantSubs: []string{
				`unknown field "method"`,
				`did you mean "cdp_method"?`,
			},
		},
		{
			name:   "browser_eval js alias maps to script",
			raw:    `{"js":"document.title"}`,
			newDst: func() any { return new(browserEvalArgs) },
			wantSubs: []string{
				`unknown field "js"`,
				`did you mean "script"?`,
				`valid fields:`,
			},
		},
		{
			name:   "ui_act end_x alias maps to to_x",
			raw:    `{"action":"drag","end_x":200}`,
			newDst: func() any { return new(uiActArgs) },
			wantSubs: []string{
				`unknown field "end_x"`,
				`did you mean "to_x"?`,
			},
		},
		{
			name:   "ui_screenshot nested region unknown field uses nested struct fields",
			raw:    `{"region":{"x":1,"y":2,"w":10,"height":20}}`,
			newDst: func() any { return new(uiScreenshotArgs) },
			wantSubs: []string{
				`unknown field "w"`,
				`did you mean "width"?`,
				`valid fields: height, width, x, y`,
			},
			avoidSubs: []string{"output_path"},
		},
		{
			name:   "ui_list_windows completely unrelated field omits bogus suggestion",
			raw:    `{"zzzzzz":true}`,
			newDst: func() any { return new(uiListWindowsArgs) },
			wantSubs: []string{
				`unknown field "zzzzzz"`,
				`valid fields: app, include_floating, include_offscreen, include_small`,
			},
			avoidSubs: []string{"did you mean"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := decodeStrictCUAArgs(json.RawMessage(tc.raw), tc.newDst())
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.raw)
			}
			msg := err.Error()
			for _, sub := range tc.wantSubs {
				if !strings.Contains(msg, sub) {
					t.Errorf("error %q missing expected substring %q", msg, sub)
				}
			}
			for _, avoid := range tc.avoidSubs {
				if strings.Contains(msg, avoid) {
					t.Errorf("error %q unexpectedly contained %q", msg, avoid)
				}
			}
		})
	}

	var listArgs uiListWindowsArgs
	if err := decodeStrictCUAArgs(json.RawMessage(`{"app":"Chrome"} {"extra":1}`), &listArgs); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("expected trailing JSON error, got %v", err)
	}
}
