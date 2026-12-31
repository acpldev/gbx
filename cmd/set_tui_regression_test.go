package cmd

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/acpldev/gbx/internal/locale"
	"github.com/acpldev/gbx/internal/modelsdev"
	"github.com/acpldev/gbx/internal/oauthproxy"
	"github.com/acpldev/gbx/internal/protocol"
	tui "github.com/grindlemire/go-tui"
)

func TestProtocolDetectionRejectsFallbackPages(t *testing.T) {
	for _, body := range []string{"", "<html>app</html>", `{"ok":true}`, `{"data":[]}`, `{"name":"API gateway"}`, `{"id":"site-id"}`} {
		t.Run(body, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Error("protocol detection made a mutating request")
				}
				w.Write([]byte(body))
			}))
			defer s.Close()
			result := detectProtocolAndModelsDetailed(s.URL, "fake-key")
			if result.err == nil {
				t.Fatalf("generic fallback page detected: %+v", result)
			}
		})
	}
}

func TestAutoClawProviderIsNotUserSelectable(t *testing.T) {
	// An AutoClaw provider is created by gbx oauth/import and connects straight
	// to its fixed remote endpoint, so the manual protocol selector must not
	// offer to reinterpret it.
	p := providerFrom("autoclaw", "https://autoglm-api.autoglm.ai/autoclaw-proxy/proxy/autoclaw", "autoclaw")
	p.OAuthProvider = "autoclaw"
	m := NewAdvancedConfigModel(&p)
	if m.canSelectCustomProtocol() {
		t.Fatal("AutoClaw provider unexpectedly has a manual protocol selector")
	}
	if got := m.getProtocol(); got != "openai-chat / autoclaw" {
		t.Fatalf("protocol row = %q", got)
	}
	if got := m.getProtocolFamily(); got != "OpenAI" {
		t.Fatalf("protocol family = %q", got)
	}
}

// `gbx oauth autoclaw` persists the managed catalog into the provider, and a
// subscription has no probe that would fill the pool later, so the page has to
// open on the persisted pool. Skipping it for OAuth left the list empty.
func TestOAuthProviderOpensWithItsPersistedModelPool(t *testing.T) {
	catalog := oauthproxy.AutoClawModelIDs()
	p := providerFrom("autoclaw", "https://example.invalid/autoclaw-proxy/proxy/autoclaw", "autoclaw")
	p.OAuthProvider = "autoclaw"
	p.Model = strings.Join(catalog, ",")

	m := readyOAuthPage(NewAdvancedConfigModel(&p))
	if len(m.live().modelPool) != len(catalog) {
		t.Fatalf("model pool = %v, want the persisted AutoClaw catalog", m.live().modelPool)
	}

	m.width = 160
	view := renderView(t, m)
	for _, want := range []string{catalog[0], catalog[1], "(+2 more)"} {
		if !strings.Contains(view, want) {
			t.Fatalf("models summary missing %q: %q", want, view)
		}
	}
	for _, want := range catalog {
		if label := m.modelDisplayLabel(want); strings.Contains(label, "(zai_auto)") {
			t.Fatalf("model display label renders the display alias: %q", label)
		}
	}
	if strings.Contains(view, "(zai_auto)") {
		t.Fatalf("models view still renders the display alias: %q", view)
	}
}

// Re-probing a provider on open must not invent [1m] markers on unmarked pool
// models, while preserving any [1m] suffixes the user explicitly configured.
func TestReopeningTheProviderPageKeepsTheOneMOptOut(t *testing.T) {
	p := providerFrom("sharedchat", "https://example.invalid/v1", "openai")
	p.Model = "gpt-5.6-sol,gpt-5.6-terra,gpt-5.6-luna"

	m := NewAdvancedConfigModel(&p)
	m.applyModelDetectionResult("openai", p.Model, m.live().probeEndpoint, nil)
	if len(oneMModelsFromProvider(*m.p)) != 0 {
		t.Fatalf("opening the page enabled 1M on unmarked models: %q", m.p.Model)
	}

	// A model explicitly marked [1m] in the pool preserves its marker across re-detection.
	m.p.Model = "gpt-5.6-sol[1m],gpt-5.6-terra,gpt-5.6-luna"
	m.applyModelDetectionResult("openai", "gpt-5.6-sol,gpt-5.6-terra,gpt-5.6-luna", m.live().probeEndpoint, nil)
	marked := oneMModelsFromProvider(*m.p)
	if !slices.Equal(marked, []string{"gpt-5.6-sol"}) {
		t.Fatalf("re-detection did not preserve explicit [1m] markers: %q (marked=%v)", m.p.Model, marked)
	}
}

// The panel opens before the subscription's runtime is up, so the Local Proxy
// row has to carry the wait: a spinner while the runtime starts, then the ready
// line. Starting it synchronously is what used to leave the terminal blank.
func TestOAuthLocalProxyRowTracksTheBackgroundRuntimeStart(t *testing.T) {
	p := providerFrom("qoder", "oauth://qoder", "anthropic")
	p.OAuthProvider = "qoder"
	p.Model = "dmodel"
	m := NewAdvancedConfigModel(&p)

	m.runtimeLoading = true
	view := renderView(t, m)
	label := locale.T("本地代理", "Local Proxy")
	starting := locale.T("启动中…", "Starting...")
	if !strings.Contains(view, label) || !strings.Contains(view, starting) {
		t.Fatalf("loading Local Proxy row = %q", view)
	}
	if fixture := view; !strings.Contains(fixture, spinnerAt(m.runtimeFrame)) {
		t.Fatalf("loading row has no spinner frame: %q", fixture)
	}
	// The page must not be editable, nor saveable, while the catalog is pending.
	if m.connectionReady() || m.canSave() {
		t.Fatalf("page editable before the runtime answered: ready=%t save=%t", m.connectionReady(), m.canSave())
	}

	m.handleOAuthRuntimeDone(oauthRuntimeDoneMsg{
		endpoint: "http://127.0.0.1:1234/v1",
		apiKey:   "session-key",
		models:   []string{"dmodel"},
		names:    map[string]string{"dmodel": "Runtime name"},
	})
	if m.runtimeLoading || !m.runtimeReady || m.runtimeErr != nil {
		t.Fatalf("runtime result not applied: loading=%t ready=%t err=%v", m.runtimeLoading, m.runtimeReady, m.runtimeErr)
	}
	if !m.connectionReady() || !m.canSave() {
		t.Fatalf("page still locked after the runtime came up: ready=%t save=%t", m.connectionReady(), m.canSave())
	}
	if !strings.Contains(m.modelDisplayLabel("dmodel"), "Runtime name") {
		t.Fatalf("runtime catalog names were dropped: %q", m.modelDisplayLabel("dmodel"))
	}
	if view := renderView(t, m); !strings.Contains(view, locale.T("已就绪（仅本次会话）", "Ready (this session only)")) {
		t.Fatalf("Local Proxy row did not switch to ready: %q", view)
	}

	// A failed start is reported and keeps the page unsaveable rather than
	// silently persisting a half-configured subscription.
	failed := readyOAuthPage(NewAdvancedConfigModel(&p))
	failed.runtimeLoading = true
	failed.handleOAuthRuntimeDone(oauthRuntimeDoneMsg{err: errors.New("no qoder credentials found")})
	if failed.runtimeReady || failed.canSave() {
		t.Fatalf("failed start left the page saveable: ready=%t save=%t", failed.runtimeReady, failed.canSave())
	}
	if view := renderView(t, failed); !strings.Contains(view, locale.T("启动失败（仅本次会话）", "Start failed (this session only)")) {
		t.Fatalf("failure not surfaced on the Local Proxy row: %q", view)
	}
}

// The whole point of the change: the start runs on its own goroutine, reports
// back through the channel, and teardown does not hang on it. A credential-less
// qoder fails fast, which is what makes this hermetic.
func TestBeginOAuthRuntimeReportsBackAndTearsDown(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p := providerFrom("qoder", "oauth://qoder", "anthropic")
	p.OAuthProvider = "qoder"
	m := NewAdvancedConfigModel(&p)
	m.beginOAuthRuntime(p)
	if !m.runtimeLoading {
		t.Fatal("the start did not register as in flight")
	}

	var msg oauthRuntimeDoneMsg
	select {
	case msg = <-m.oauthDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the runtime start never reported back")
	}
	m.handleOAuthRuntimeDone(msg)
	if m.runtimeLoading {
		t.Fatal("the result did not clear the loading state")
	}
	if m.runtimeReady || m.runtimeErr == nil {
		t.Fatalf("a credential-less start reported ready: ready=%t err=%v", m.runtimeReady, m.runtimeErr)
	}

	// stopOAuthRuntime is deferred in RunProviderSet; it must return even when
	// the start already finished.
	done := make(chan struct{})
	go func() { m.stopOAuthRuntime(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("stopOAuthRuntime did not return")
	}
	if m.oauthCancel == nil {
		t.Fatal("beginOAuthRuntime did not install a cancel func")
	}
}

// Qoder against a credential it cannot refresh: discovery fails and the backend
// substitutes a five-model compatibility list. Adopting that as the account's
// catalog is what replaced a saved 17-model pool with 5, and saving the page made
// it permanent. A fallback must not overwrite what is already there.
func TestFallbackCatalogDoesNotReplaceTheSavedModelPool(t *testing.T) {
	saved := []string{
		"auto", "ultimate", "performance", "efficient", "lite", "cmodel",
		"qmodel_38max", "qfmodel", "qmodel_latest", "qmodel", "kmodel_latest",
		"kmodel", "gmodel", "gfmodel", "dmodel", "dfmodel", "mmodel",
	}
	p := providerFrom("qoder", "oauth://qoder", "anthropic")
	p.OAuthProvider, p.Model = "qoder", strings.Join(saved, ",")
	m := NewAdvancedConfigModel(&p)
	before := append([]string(nil), m.live().modelPool...)
	if len(before) != len(saved) {
		t.Fatalf("page did not open on the saved pool: %v", before)
	}

	m.runtimeLoading = true
	m.handleOAuthRuntimeDone(oauthRuntimeDoneMsg{
		endpoint:        "http://127.0.0.1:1/v1",
		apiKey:          "session-key",
		models:          []string{"auto", "ultimate", "performance", "efficient", "lite"},
		catalogFallback: true,
	})

	if !m.runtimeReady || m.runtimeErr != nil {
		t.Fatalf("fallback runtime did not come up: ready=%t err=%v", m.runtimeReady, m.runtimeErr)
	}
	if !m.runtimeCatalogFallback {
		t.Fatal("fallback catalog was not recorded")
	}
	if !slices.Equal(m.live().modelPool, before) {
		t.Fatalf("fallback replaced the saved pool: %v", m.live().modelPool)
	}
	if p.Model != strings.Join(saved, ",") {
		t.Fatalf("provider catalog shrank to %q", p.Model)
	}
	// The page is still usable — the runtime is up, only its catalog is a guess.
	if !m.canSave() {
		t.Fatal("page unsaveable after the runtime came up")
	}
	view := renderView(t, m)
	if !strings.Contains(view, locale.T("已就绪 · 模型列表获取失败，沿用已保存的", "Ready · model list unavailable; saved models")) {
		t.Fatalf("fallback catalog was not surfaced: %q", view)
	}

	// A real catalog still lands: the fallback is a state, not a latch.
	m.handleOAuthRuntimeDone(oauthRuntimeDoneMsg{
		endpoint: "http://127.0.0.1:1/v1",
		apiKey:   "session-key",
		models:   []string{"auto", "ultimate", "mmodel"},
	})
	if m.runtimeCatalogFallback {
		t.Fatal("fallback state survived a successful catalog fetch")
	}
	// The page keeps its pool sorted, so compare against a sorted copy.
	if want := []string{"auto", "ultimate", "mmodel"}; !slices.Equal(m.live().modelPool, slices.Sorted(slices.Values(want))) {
		t.Fatalf("real catalog not adopted: %v", m.live().modelPool)
	}
}

func TestOAuthConfigShowsQoderRuntimeNameAndModelID(t *testing.T) {
	p := providerFrom("qoder", "https://example.invalid", "anthropic")
	p.OAuthProvider = "qoder"
	p.Model = "dmodel"
	m := NewAdvancedConfigModel(&p)
	m.setRuntimeModelNames(map[string]string{"dmodel": "Catalog display name"})
	if label := m.modelDisplayLabel("dmodel"); label != "Catalog display name (dmodel)" {
		t.Fatalf("row label = %q, want the catalog name and model ID", label)
	}
	if m.p.Model != "dmodel" {
		t.Fatal("display label replaced upstream ID")
	}
}

func TestOAuthRuntimeNamesSurviveCatalogRefresh(t *testing.T) {
	p := providerFrom("qoder", "oauth://qoder", "anthropic")
	p.OAuthProvider, p.Model = "qoder", "dmodel"
	m := NewAdvancedConfigModel(&p)
	m.configureOAuthRuntime("http://127.0.0.1:12345", "fake-local-key", nil, false)
	m.setRuntimeModelNames(map[string]string{"dmodel": "Runtime name"})
	for _, name := range []string{"", "Fresh catalog name"} {
		m.live().detecting = true
		m.handleFetchDone(modelFetchDoneMsg{endpoint: m.live().probeEndpoint, apiKey: m.live().probeAPIKey, discoveredModelsRaw: "dmodel", modelInfos: []protocol.ModelInfo{{ID: "dmodel", DisplayName: name, ContextWindow: 128000}}})
		want := name
		if want == "" {
			want = "Runtime name"
		}
		if got := m.modelDisplayLabel("dmodel"); got != want+" (dmodel)" {
			t.Fatalf("row label = %q, want the refreshed catalog name and model ID", got)
		}
		if p.Model != "dmodel" || p.Endpoint != "oauth://qoder" {
			t.Fatal("display refresh mutated stored pool or endpoint")
		}
		if m.live().modelContextWindows["dmodel"] != 128000 {
			t.Fatal("context metadata lost")
		}
	}
}

func TestProviderSelectorLabelUsesEditableColor(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	for _, selected := range []bool{false, true} {
		got := tui.Sprint(stepperRow("Provider", "‹ Select provider ›", selected), tui.WithPrintWidth(80))
		label := strings.Index(got, "Provider")
		color := "38;2;183;156;255m"
		if selected {
			color = "38;2;101;183;255m"
		}
		if label < 0 || !strings.Contains(got[:label], color) {
			t.Fatalf("editable color missing before label: %q", got)
		}
	}
}

// TestCustomGatewayWithoutModelsEndpointCanConfigureAndReopen covers gateways
// such as China Unicom Yuanjing MaaS (/openapi/compatible-mode/v1/chat/completions)
// that serve Chat Completions without exposing GET /models (returning 404).
func TestCustomGatewayWithoutModelsEndpointCanConfigureAndReopen(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/openapi/compatible-mode/v1/models", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("/openapi/compatible-mode/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-valid" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":16,"msg":"auth failed"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-ok","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"OK"}}]}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	fullChatURL := server.URL + "/openapi/compatible-mode/v1/chat/completions"
	wantBaseURL := server.URL + "/openapi/compatible-mode/v1"

	p := providerFrom("yjmaas", "", "")
	p.Model = ""
	p.APIKey = ""
	m := NewAdvancedConfigModel(&p)
	m.urlText.Set(fullChatURL)
	m.keyText.Set("sk-valid")

	// 1. Running Auto Configure before entering models sees HTTP 404 on /models,
	// focuses rowModelPool automatically, and renders the manual-model hint.
	m.activateRow(rowTest)
	select {
	case msg := <-m.fetchDone:
		m.handleFetchDone(msg)
	case <-time.After(3 * time.Second):
		t.Fatal("Auto Configure without models timed out")
	}
	if m.canSave() {
		t.Fatal("gateway with 404 /models and empty pool must not be saveable")
	}
	if m.currentRow() != rowModelPool {
		t.Fatalf("cursor after 404 /models = %v, want rowModelPool (%v)", m.currentRow(), rowModelPool)
	}
	view := renderView(t, m)
	if !strings.Contains(view, "/models") {
		t.Fatalf("missing /models guidance in view:\n%s", view)
	}

	// 2. Typing manual model IDs (including [1m] and letters like q/k/j/h/l) and
	// pressing Enter verifies against POST /chat/completions and unlocks Save.
	for _, r := range "minimax-m2.5, qwen3-32b[1m]" {
		m.handleKey(keyPress(r))
	}
	if m.quitRequested {
		t.Fatal("typing 'q' inside Model Pool quit the TUI")
	}
	m.handleKey(tui.KeyEvent{Key: tui.KeyEnter})
	select {
	case msg := <-m.fetchDone:
		m.handleFetchDone(msg)
	case <-time.After(3 * time.Second):
		t.Fatal("manual model verification timed out")
	}
	if m.live().detectionError != nil || !m.canSave() {
		t.Fatalf("manual model verification failed: canSave=%t err=%v", m.canSave(), m.live().detectionError)
	}
	if m.p.Endpoint != wantBaseURL {
		t.Fatalf("normalized endpoint = %q, want %q", m.p.Endpoint, wantBaseURL)
	}
	if m.p.Type != "openai" {
		t.Fatalf("detected type = %q, want openai", m.p.Type)
	}
	if m.p.Model != "minimax-m2.5,qwen3-32b[1m]" {
		t.Fatalf("persisted Model = %q, want minimax-m2.5,qwen3-32b[1m]", m.p.Model)
	}

	// 3. Editing the model list on a /models-less gateway marks connection dirty
	// until re-verified.
	m.cursor = m.mainRowIndex(rowModelPool)
	m.handleKey(keyPress('x'))
	if !m.live().connectionDirty || m.canSave() {
		t.Fatalf("editing unverified model IDs must mark dirty: dirty=%t canSave=%t", m.live().connectionDirty, m.canSave())
	}
	m.handleKey(tui.KeyEvent{Key: tui.KeyBackspace})
	if m.live().connectionDirty || !m.canSave() {
		t.Fatalf("reverting model edit must restore saveable state: dirty=%t canSave=%t", m.live().connectionDirty, m.canSave())
	}

	// 4. An invalid API key is rejected even when manual models are supplied,
	// without wiping the typed model IDs.
	m.keyText.Set("sk-wrong")
	m.refreshConnectionDirty()
	m.activateRow(rowTest)
	select {
	case msg := <-m.fetchDone:
		m.handleFetchDone(msg)
	case <-time.After(3 * time.Second):
		t.Fatal("invalid key probe timed out")
	}
	if m.canSave() || m.live().detectionError == nil {
		t.Fatalf("invalid key unexpectedly passed: canSave=%t err=%v", m.canSave(), m.live().detectionError)
	}
	if m.modelsText.Get() != "minimax-m2.5,qwen3-32b[1m]" {
		t.Fatalf("failed probe wiped user-typed models: %q", m.modelsText.Get())
	}

	// 5. Reopening a saved Custom provider whose gateway has no /models verifies
	// the saved pool automatically instead of wiping it.
	savedProvider := *m.p
	savedProvider.Endpoint = wantBaseURL
	savedProvider.APIKey = "sk-valid"
	savedProvider.Model = "minimax-m2.5,qwen3-32b[1m]"
	reopened := NewAdvancedConfigModel(&savedProvider)
	reopened.startAutoDetect()
	select {
	case msg := <-reopened.fetchDone:
		reopened.handleFetchDone(msg)
	case <-time.After(3 * time.Second):
		t.Fatal("reopen auto-detect timed out")
	}
	if !reopened.canSave() || reopened.p.Model != "minimax-m2.5,qwen3-32b[1m]" {
		t.Fatalf("reopened provider lost models or save state: canSave=%t model=%q err=%v",
			reopened.canSave(), reopened.p.Model, reopened.live().detectionError)
	}
}

func TestSetTUICursorMidStringEditingAcrossInputs(t *testing.T) {
	ctrl := func(r rune) tui.KeyEvent { return tui.KeyEvent{Key: tui.KeyRune, Rune: r, Mod: tui.ModCtrl} }
	typeStr := func(m *AdvancedConfigModel, s string) {
		for _, r := range s {
			m.handleKey(tui.KeyEvent{Key: tui.KeyRune, Rune: r})
		}
	}

	// 1. Endpoint URL: left 3 -> insert "/api" -> middle Backspace/Delete -> Home/End/Ctrl+A/E/B/F/U/K/W/V.
	p := providerFrom("demo", "https://algohub.yalla.live/v1", "openai")
	p.APIKey = "sk-secret-1234"
	m := NewAdvancedConfigModel(&p)
	enterDetectedReview(m, "m1", "m3")
	m.cursor = m.mainRowIndex(rowEndpoint)

	// Move left 3 runes (before "/v1") and verify rendered cursor placement.
	for i := 0; i < 3; i++ {
		m.handleKey(tui.KeyEvent{Key: tui.KeyLeft})
	}
	view := stripANSI(renderView(t, m))
	if !strings.Contains(view, "https://algohub.yalla.live▏/v1") {
		t.Fatalf("expected mid-string cursor in rendered URL, got:\n%s", view)
	}
	// Cursor movement alone must not mark connection dirty.
	if m.live().connectionDirty {
		t.Fatal("moving cursor left/right without editing must not mark connection dirty")
	}

	typeStr(m, "/api")
	if got := m.urlText.Get(); got != "https://algohub.yalla.live/api/v1" {
		t.Fatalf("mid-string URL insert = %q, want https://algohub.yalla.live/api/v1", got)
	}
	if !m.live().connectionDirty {
		t.Fatal("mid-string URL insert should mark connection dirty")
	}

	// Backspace removes 'i' before cursor; Delete removes '/' at cursor.
	m.handleKey(tui.KeyEvent{Key: tui.KeyBackspace})
	if got := m.urlText.Get(); got != "https://algohub.yalla.live/ap/v1" {
		t.Fatalf("mid-string Backspace = %q", got)
	}
	m.handleKey(tui.KeyEvent{Key: tui.KeyDelete})
	if got := m.urlText.Get(); got != "https://algohub.yalla.live/apv1" {
		t.Fatalf("mid-string Delete = %q", got)
	}

	// Ctrl+A (Home) + Ctrl+F (Right 1) + Ctrl+D (Delete) + Ctrl+E (End) + Ctrl+B (Left 1).
	m.handleKey(ctrl('a'))
	m.handleKey(ctrl('f'))
	m.handleKey(ctrl('d')) // removes 't' from "https"
	if got := m.urlText.Get(); got != "htps://algohub.yalla.live/apv1" {
		t.Fatalf("Ctrl+A/F/D = %q", got)
	}
	m.handleKey(ctrl('e'))
	m.handleKey(ctrl('b'))
	m.handleKey(tui.KeyEvent{Key: tui.KeyRune, Rune: 'X', Mod: tui.ModShift})
	if got := m.urlText.Get(); got != "htps://algohub.yalla.live/apvX1" {
		t.Fatalf("Ctrl+E/B/Shift+rune = %q", got)
	}

	// Ctrl+K deletes to end; Ctrl+U deletes to start; Ctrl+W deletes previous word.
	m.urlText.Set("alpha beta gamma")
	m.handleKey(tui.KeyEvent{Key: tui.KeyEnd})
	m.handleKey(ctrl('w'))
	if got := m.urlText.Get(); got != "alpha beta " {
		t.Fatalf("Ctrl+W at end = %q, want %q", got, "alpha beta ")
	}
	m.handleKey(ctrl('w'))
	if got := m.urlText.Get(); got != "alpha " {
		t.Fatalf("second Ctrl+W = %q, want %q", got, "alpha ")
	}
	m.urlText.Set("hello world end")
	m.handleKey(tui.KeyEvent{Key: tui.KeyHome})
	for i := 0; i < 6; i++ {
		m.handleKey(tui.KeyEvent{Key: tui.KeyRight})
	}
	m.handleKey(ctrl('k'))
	if got := m.urlText.Get(); got != "hello " {
		t.Fatalf("Ctrl+K = %q, want %q", got, "hello ")
	}
	m.urlText.Set("prefix-suffix")
	m.handleKey(tui.KeyEvent{Key: tui.KeyHome})
	for i := 0; i < 7; i++ {
		m.handleKey(tui.KeyEvent{Key: tui.KeyRight})
	}
	m.handleKey(ctrl('u'))
	if got := m.urlText.Get(); got != "suffix" {
		t.Fatalf("Ctrl+U = %q, want %q", got, "suffix")
	}

	// Ctrl+V pastes at cursor (stripping newlines for single-line URL field).
	prevRead := clipboardReadAll
	clipboardReadAll = func() (string, error) { return "NEW-\nLINE-", nil }
	t.Cleanup(func() { clipboardReadAll = prevRead })
	m.handleKey(tui.KeyEvent{Key: tui.KeyRight})
	m.handleKey(ctrl('v'))
	if got := m.urlText.Get(); got != "sNEW-LINE-uffix" {
		t.Fatalf("Ctrl+V mid-string paste = %q, want %q", got, "sNEW-LINE-uffix")
	}

	// 2. API Key: moving cursor in verified models.dev key does not invalidate verification,
	// while editing the key does.
	mdProv := providerFrom("md", "https://unused.invalid/v1", "openai")
	mdModel := NewAdvancedConfigModel(&mdProv)
	mdModel.applyModelsDevProvider(testModelsDevProvider())
	mdModel.keyText.Set("sk-live-key")
	mdModel.live().keyVerified = true
	mdModel.cursor = mdModel.mainRowIndex(rowAPIKey)
	mdModel.handleKey(tui.KeyEvent{Key: tui.KeyLeft})
	mdModel.handleKey(tui.KeyEvent{Key: tui.KeyLeft})
	mdModel.handleKey(ctrl('b'))
	if !mdModel.live().keyVerified {
		t.Fatal("moving cursor in verified models.dev API key must not clear keyVerified")
	}
	typeStr(mdModel, "X")
	if got := mdModel.keyText.Get(); got != "sk-live-Xkey" {
		t.Fatalf("API key mid-string insert = %q, want sk-live-Xkey", got)
	}
	if mdModel.live().keyVerified {
		t.Fatal("editing verified models.dev API key must clear keyVerified")
	}

	// 3. Model Pool (Custom): mid-string insert updates live modelPool.
	mp := providerFrom("custom-mp", "https://example.test/v1", "openai")
	mp.Model = "m1,m3"
	mpModel := NewAdvancedConfigModel(&mp)
	mpModel.cursor = mpModel.mainRowIndex(rowModelPool)
	for i := 0; i < 3; i++ {
		mpModel.handleKey(tui.KeyEvent{Key: tui.KeyLeft})
	}
	typeStr(mpModel, ",m2")
	if got := mpModel.modelsText.Get(); got != "m1,m2,m3" {
		t.Fatalf("Model Pool mid-string insert = %q, want m1,m2,m3", got)
	}
	if !slices.Equal(mpModel.live().modelPool, []string{"m1", "m2", "m3"}) {
		t.Fatalf("live modelPool = %v, want [m1 m2 m3]", mpModel.live().modelPool)
	}

	// 4. Picker search inputs (models.dev & default model) support cursor movement & mid-string edit.
	mpModel.openModelsDevPicker()
	mpModel.modelsDevLoading = false
	mpModel.modelsDevItems = []modelsdev.Provider{
		{ID: "openrouter", Name: "OpenRouter"},
		{ID: "openai", Name: "OpenAI"},
	}
	mpModel.updateModelsDevFilter()
	typeStr(mpModel, "oprouter")
	for i := 0; i < 6; i++ {
		mpModel.handleKey(tui.KeyEvent{Key: tui.KeyLeft})
	}
	typeStr(mpModel, "en")
	if got := mpModel.modelsDevText.Get(); got != "openrouter" {
		t.Fatalf("models.dev filter mid-string edit = %q, want openrouter", got)
	}
	if len(mpModel.modelsDevFiltered) != 1 || mpModel.modelsDevFiltered[0].ID != "openrouter" {
		t.Fatalf("models.dev filtered = %+v, want [openrouter]", mpModel.modelsDevFiltered)
	}
	mpModel.closeModelsDevPicker()

	enterDetectedReview(mpModel, "alpha-1", "beta-2")
	mpModel.openDefaultModelPicker()
	typeStr(mpModel, "bta")
	mpModel.handleKey(tui.KeyEvent{Key: tui.KeyLeft})
	mpModel.handleKey(tui.KeyEvent{Key: tui.KeyLeft})
	typeStr(mpModel, "e")
	if got := mpModel.defaultModelText.Get(); got != "beta" {
		t.Fatalf("default model filter mid-string edit = %q, want beta", got)
	}
	if len(mpModel.defaultModelFiltered) != 1 || mpModel.defaultModelFiltered[0] != "beta-2" {
		t.Fatalf("defaultModelFiltered = %v, want [beta-2]", mpModel.defaultModelFiltered)
	}
	mpModel.closeDefaultModelPicker()

	// 5. Stepper rows still respond to Left/Right unchanged.
	stepProv := providerFrom("stepper", "https://example.test/v1", "openai")
	sm := NewAdvancedConfigModel(&stepProv)
	enterDetectedReview(sm, "m1", "m2")

	sm.cursor = sm.mainRowIndex(rowProtocol)
	sm.handleKey(tui.KeyEvent{Key: tui.KeyRight})
	if sm.p.Type != "openai_responses" {
		t.Fatalf("rowProtocol Right -> %q, want openai_responses", sm.p.Type)
	}
	sm.cursor = sm.mainRowIndex(rowContext)
	sm.handleKey(tui.KeyEvent{Key: tui.KeyRight})
	if sm.live().compactPreset != compactPresetBalanced500K {
		t.Fatalf("rowContext Right -> %v, want Balanced500K", sm.live().compactPreset)
	}
	sm.cursor = sm.mainRowIndex(rowFast)
	sm.handleKey(tui.KeyEvent{Key: tui.KeyRight})
	if !sm.p.FastMode {
		t.Fatal("rowFast Right did not toggle FastMode")
	}
	sm.cursor = sm.mainRowIndex(rowDefaultModel)
	sm.handleKey(tui.KeyEvent{Key: tui.KeyRight})
	if sm.p.DefaultModel != "m1" {
		t.Fatalf("rowDefaultModel Right -> %q, want m1", sm.p.DefaultModel)
	}
	sm.cursor = sm.mainRowIndex(rowActive)
	sm.handleKey(tui.KeyEvent{Key: tui.KeyRight})
	if sm.IsActiveChosen {
		t.Fatal("rowActive Right should set IsActiveChosen=false")
	}
	sm.handleKey(tui.KeyEvent{Key: tui.KeyLeft})
	if !sm.IsActiveChosen {
		t.Fatal("rowActive Left should set IsActiveChosen=true")
	}
	sm.cursor = sm.mainRowIndex(rowSource)
	sm.handleKey(tui.KeyEvent{Key: tui.KeyRight})
	if sm.source != sourceModelsDev {
		t.Fatalf("rowSource Right -> %v, want sourceModelsDev", sm.source)
	}
}

func TestEditViewportAtSlidesAroundCursor(t *testing.T) {
	// Short string: cursor glyph at start, middle, end with no ellipsis.
	if got := editViewportAt("hello", 0, 20); got != "▏hello" {
		t.Fatalf("cursor 0 = %q, want %q", got, "▏hello")
	}
	if got := editViewportAt("hello", 2, 20); got != "he▏llo" {
		t.Fatalf("cursor 2 = %q, want %q", got, "he▏llo")
	}
	if got := editViewportAt("hello", 5, 20); got != "hello▏" {
		t.Fatalf("cursor 5 = %q, want %q", got, "hello▏")
	}

	// Long ASCII string: verify cursor is always visible and width never overflows
	// across start, middle, end, and every intermediate position.
	longASCII := "https://algohub.yalla.live/api/v1/chat/completions/extra"
	for _, width := range []int{1, 2, 3, 8, 16, 24} {
		n := utf8.RuneCountInString(longASCII)
		for pos := 0; pos <= n; pos++ {
			got := editViewportAt(longASCII, pos, width)
			if !strings.Contains(got, "▏") {
				t.Fatalf("width=%d pos=%d missing cursor glyph: %q", width, pos, got)
			}
			if w := tui.StringWidth(got); w > width {
				t.Fatalf("width=%d pos=%d overflowed (%d > %d): %q", width, pos, w, width, got)
			}
		}
		startView := editViewportAt(longASCII, 0, 16)
		if !strings.HasPrefix(startView, "▏https://") || !strings.HasSuffix(startView, "…") {
			t.Fatalf("startView = %q, want leading cursor and trailing ellipsis", startView)
		}
		midView := editViewportAt(longASCII, 25, 16)
		if !strings.HasPrefix(midView, "…") || !strings.HasSuffix(midView, "…") || !strings.Contains(midView, "▏") {
			t.Fatalf("midView = %q, want both ellipses around cursor", midView)
		}
		endView := editViewportAt(longASCII, n, 16)
		if !strings.HasPrefix(endView, "…") || !strings.HasSuffix(endView, "▏") {
			t.Fatalf("endView = %q, want leading ellipsis and trailing cursor", endView)
		}
	}

	// Long CJK string: display width (2 cells per rune) never overflows and cursor stays visible.
	longCJK := "端点测试路径中文编辑光标定位验证示例文本"
	nCJK := utf8.RuneCountInString(longCJK)
	for _, width := range []int{1, 2, 3, 6, 12, 20} {
		for pos := 0; pos <= nCJK; pos++ {
			got := editViewportAt(longCJK, pos, width)
			if !strings.Contains(got, "▏") {
				t.Fatalf("CJK width=%d pos=%d missing cursor: %q", width, pos, got)
			}
			if w := tui.StringWidth(got); w > width {
				t.Fatalf("CJK width=%d pos=%d overflowed (%d > %d): %q", width, pos, w, width, got)
			}
		}
	}

	// Multi-line text (>3 lines): cursor on line 0 keeps line 0 inside the 3-line viewport.
	multi := "line0\nline1\nline2\nline3\nline4"
	gotTop := editViewportAt(multi, 2, 20)
	if !strings.Contains(gotTop, "li▏ne0") || len(strings.Split(gotTop, "\n")) != 3 {
		t.Fatalf("multi-line top cursor = %q, want li▏ne0 within 3 lines", gotTop)
	}
}

func TestDoubleClickCopyShowsBadgeImmediatelyWhileFocused(t *testing.T) {
	savedLang := locale.Current()
	t.Cleanup(func() { locale.SetLanguage(savedLang) })

	var copied string
	prevWrite := clipboardWriteAll
	clipboardWriteAll = func(s string) error {
		copied = s
		return nil
	}
	t.Cleanup(func() { clipboardWriteAll = prevWrite })

	for _, tc := range []struct {
		lang      string
		wantBadge string
	}{
		{"en", "✓ copied"},
		{"zh-CN", "✓ 已复制"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			locale.SetLanguage(tc.lang)
			p := providerFrom("copy-demo", "https://algohub.yalla.live/v1", "openai")
			p.APIKey = "sk-copy-secret-123456"
			m := NewAdvancedConfigModel(&p)
			m.width, m.height = 80, 24

			// Double-click Endpoint URL value row: badge must render immediately while rowEndpoint stays focused.
			m.handleFocusRow(rowCopyURL)
			m.handleFocusRow(rowCopyURL)
			if m.currentRow() != rowEndpoint || !m.urlFocused {
				t.Fatalf("after double-clicking URL: row=%v urlFocused=%t", m.currentRow(), m.urlFocused)
			}
			if copied != p.Endpoint {
				t.Fatalf("copied URL = %q, want %q", copied, p.Endpoint)
			}
			urlFrame := stripANSI(renderView(t, m))
			if !strings.Contains(urlFrame, tc.wantBadge) {
				t.Fatalf("expected %q immediately while Endpoint URL is focused:\n%s", tc.wantBadge, urlFrame)
			}
			if !strings.Contains(urlFrame, "https://algohub.yalla.live/v1▏") {
				t.Fatalf("expected live edit cursor still rendered while focused:\n%s", urlFrame)
			}

			// 2s tick clears URL copied badge.
			m.lastUrlCopyAt = time.Now().Add(-3 * time.Second)
			m.handleFetchTick()
			if m.urlCopied {
				t.Fatal("expected urlCopied cleared after 2s")
			}
			if strings.Contains(stripANSI(renderView(t, m)), tc.wantBadge) {
				t.Fatal("URL copied badge still visible after 2s clear")
			}

			// Double-click API Key value row: badge must render immediately while rowAPIKey stays focused.
			m.handleFocusRow(rowCopyKey)
			m.handleFocusRow(rowCopyKey)
			if m.currentRow() != rowAPIKey || !m.keyFocused {
				t.Fatalf("after double-clicking API Key: row=%v keyFocused=%t", m.currentRow(), m.keyFocused)
			}
			if copied != p.APIKey {
				t.Fatalf("copied API Key = %q, want %q", copied, p.APIKey)
			}
			keyFrame := stripANSI(renderView(t, m))
			if !strings.Contains(keyFrame, tc.wantBadge) {
				t.Fatalf("expected %q immediately while API Key is focused:\n%s", tc.wantBadge, keyFrame)
			}

			// 2s tick clears API Key copied badge.
			m.lastKeyCopyAt = time.Now().Add(-3 * time.Second)
			m.handleFetchTick()
			if m.keyCopied {
				t.Fatal("expected keyCopied cleared after 2s")
			}
			if strings.Contains(stripANSI(renderView(t, m)), tc.wantBadge) {
				t.Fatal("API Key copied badge still visible after 2s clear")
			}
		})
	}
}
