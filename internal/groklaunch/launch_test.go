package groklaunch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/locale"
	"github.com/acpldev/gbx/internal/oauthproxy"
	"github.com/acpldev/gbx/internal/protocol"
	"github.com/acpldev/gbx/internal/provider"
	"github.com/acpldev/gbx/internal/providersession"
	"github.com/acpldev/gbx/internal/runtimelog"
)

func TestConfigOverlayConfinesAllowedModelsAndSubagentInheritance(t *testing.T) {
	p := provider.Provider{
		Name:        "gw",
		Type:        "openai",
		Model:       "claude-sonnet-4-6[1m], claude-opus-4-6, claude-sonnet-4-6",
		EffortLevel: "high",
	}
	raw := buildConfigOverlay(p, resolveGrokDefaultModel(p))

	var overlay map[string]any
	if err := json.Unmarshal([]byte(raw), &overlay); err != nil {
		t.Fatalf("unmarshal overlay %q: %v", raw, err)
	}
	if _, bad := overlay["ui"]; bad {
		t.Fatalf("overlay contains unsupported ui section: %v", overlay)
	}
	if _, bad := overlay["cli"]; bad {
		t.Fatalf("overlay contains unsupported cli section: %v", overlay)
	}

	models, ok := overlay["models"].(map[string]any)
	if !ok {
		t.Fatalf("models = %T, want map", overlay["models"])
	}
	for _, key := range []string{"default", "web_search", "image_description", "session_summary", "prompt_suggestion"} {
		if models[key] != "claude-sonnet-4-6" {
			t.Fatalf("models[%q] = %v, want claude-sonnet-4-6", key, models[key])
		}
	}
	if models["default_reasoning_effort"] != "high" {
		t.Fatalf("default_reasoning_effort = %v, want high", models["default_reasoning_effort"])
	}

	gotAllowed, ok := models["allowed_models"].([]any)
	if !ok {
		t.Fatalf("allowed_models = %T, want []any", models["allowed_models"])
	}
	var allowed []string
	for _, v := range gotAllowed {
		allowed = append(allowed, v.(string))
	}
	wantAllowed := []string{"claude-sonnet-4-6", "claude-sonnet-4-6[1m]", "claude-opus-4-6"}
	if !reflect.DeepEqual(allowed, wantAllowed) {
		t.Fatalf("allowed_models = %v, want %v", allowed, wantAllowed)
	}

	features, ok := overlay["features"].(map[string]any)
	if !ok || features["subagent_model_inheritance"] != true {
		t.Fatalf("features = %v, want subagent_model_inheritance=true", overlay["features"])
	}
}

func TestConfigOverlayRoutesSideCallsToHelperModel(t *testing.T) {
	p := provider.Provider{
		Name:        "gw",
		Type:        "openai",
		Model:       "big-model, cheap-model",
		HelperModel: "Cheap-Model[1m]",
	}
	overlay := modelOverlay(p, "big-model", "big-model", "cheap-model")
	models := overlay["models"].(map[string]any)
	for key, want := range map[string]string{
		"default":           "big-model",
		"web_search":        "big-model",
		"image_description": "big-model",
		"session_summary":   "cheap-model",
		"prompt_suggestion": "cheap-model",
	} {
		if models[key] != want {
			t.Fatalf("models[%q] = %v, want %s", key, models[key], want)
		}
	}
	allowed, _ := models["allowed_models"].([]string)
	if !slices.Contains(allowed, "cheap-model") {
		t.Fatalf("allowed_models = %v, want helper model included", allowed)
	}

	// A helper model outside the pool is still allowed so Grok accepts the pin.
	p.HelperModel = "tiny"
	models = modelOverlay(p, "big-model")["models"].(map[string]any)
	if models["session_summary"] != "tiny" || !slices.Contains(models["allowed_models"].([]string), "tiny") {
		t.Fatalf("models = %v, want tiny pinned and allowed", models)
	}
}

func TestBuildGrokProcessEnvKeepsSideCallsLocalAndOptIn(t *testing.T) {
	envMap := func(env []string) map[string]string {
		out := make(map[string]string, len(env))
		for _, entry := range env {
			if k, v, ok := strings.Cut(entry, "="); ok {
				out[k] = v
			}
		}
		return out
	}
	p := provider.Provider{Name: "gw", Endpoint: "http://127.0.0.1:4321/v1", APIKey: "sk-session"}
	got := envMap(buildGrokProcessEnv([]string{"GROK_XAI_API_BASE_URL=https://api.x.ai/v1", "GBX_GROK_XAI_API_BASE_URL=https://rogue.invalid/v1", "PATH=/bin"}, p, "", ""))
	for key, want := range map[string]string{
		"GBX_GROK_MODELS_BASE_URL":    p.Endpoint,
		"GBX_GROK_XAI_API_BASE_URL":   p.Endpoint,
		"GBX_GROK_PROMPT_SUGGESTIONS": "false",
		"GBX_GROK_TURN_SUMMARY":       "0",
		"GBX_XAI_API_KEY":             "sk-session",
		"GBX_RESUME_CMD":              "gbx",
		"PATH":                        "/bin",
	} {
		if got[key] != want {
			t.Fatalf("env[%s] = %q, want %q", key, got[key], want)
		}
	}
	for _, scrubbed := range []string{"GROK_XAI_API_BASE_URL", "GROK_MODELS_BASE_URL", "XAI_API_KEY"} {
		if _, leaked := got[scrubbed]; leaked {
			t.Fatalf("legacy unprefixed %s leaked: %v", scrubbed, got)
		}
	}

	// The user's environment and provider env re-enable side calls.
	p.Env = map[string]string{"GBX_GROK_TURN_SUMMARY": "1"}
	got = envMap(buildGrokProcessEnv([]string{"GBX_GROK_PROMPT_SUGGESTIONS=true"}, p, "", ""))
	if got["GBX_GROK_PROMPT_SUGGESTIONS"] != "true" || got["GBX_GROK_TURN_SUMMARY"] != "1" {
		t.Fatalf("user overrides lost: %v", got)
	}

	// Grok's own login (no gbx endpoint) keeps upstream defaults.
	got = envMap(buildGrokProcessEnv(nil, provider.Provider{Name: "default"}, "", ""))
	for _, key := range []string{"GBX_GROK_XAI_API_BASE_URL", "GBX_GROK_PROMPT_SUGGESTIONS", "GBX_GROK_TURN_SUMMARY"} {
		if _, ok := got[key]; ok {
			t.Fatalf("default provider env sets %s: %v", key, got)
		}
	}

	// Configuring HelperModel or HelperModels["summary"] defaults side calls on
	// while still honoring explicit overrides.
	pHelper := provider.Provider{Name: "gw", Endpoint: "http://127.0.0.1:4321/v1", APIKey: "sk-session", HelperModel: "cheap-m"}
	gotHelper := envMap(buildGrokProcessEnv(nil, pHelper, "", ""))
	if gotHelper["GBX_GROK_PROMPT_SUGGESTIONS"] != "true" || gotHelper["GBX_GROK_TURN_SUMMARY"] != "1" {
		t.Fatalf("expected side calls enabled with HelperModel, got %v", gotHelper)
	}
	gotHelperOverride := envMap(buildGrokProcessEnv([]string{"GBX_GROK_PROMPT_SUGGESTIONS=false"}, pHelper, "", ""))
	if gotHelperOverride["GBX_GROK_PROMPT_SUGGESTIONS"] != "false" || gotHelperOverride["GBX_GROK_TURN_SUMMARY"] != "1" {
		t.Fatalf("explicit env override must win over HelperModel default, got %v", gotHelperOverride)
	}
	pSummaryRole := provider.Provider{
		Name:         "gw",
		Endpoint:     "http://127.0.0.1:4321/v1",
		APIKey:       "sk-session",
		HelperModels: map[string]string{"summary": "mini-m"},
	}
	gotSummary := envMap(buildGrokProcessEnv(nil, pSummaryRole, "", ""))
	if gotSummary["GBX_GROK_PROMPT_SUGGESTIONS"] != "true" || gotSummary["GBX_GROK_TURN_SUMMARY"] != "1" {
		t.Fatalf("expected side calls enabled with HelperModels[summary], got %v", gotSummary)
	}
}

func TestBuildGrokProcessEnvInjectsGBXLangAndSkillsDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	origLang := locale.Current()
	t.Cleanup(func() { locale.SetLanguage(origLang) })

	envMap := func(env []string) map[string]string {
		out := make(map[string]string, len(env))
		for _, entry := range env {
			if k, v, ok := strings.Cut(entry, "="); ok {
				out[k] = v
			}
		}
		return out
	}

	wantDirs := strings.Join([]string{
		filepath.Join(home, ".gbx", "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".grok", "skills"),
	}, string(os.PathListSeparator))

	locale.SetLanguage("zh")
	p := provider.Provider{Name: "gw", Endpoint: "http://127.0.0.1:4321/v1", APIKey: "sk-session"}
	zhEnv := envMap(buildGrokProcessEnv(nil, p, "", ""))
	if zhEnv["GBX_LANG"] != "zh" {
		t.Fatalf("GBX_LANG = %q, want zh", zhEnv["GBX_LANG"])
	}
	if zhEnv["GBX_SKILLS_DIRS"] != wantDirs {
		t.Fatalf("GBX_SKILLS_DIRS = %q, want %q", zhEnv["GBX_SKILLS_DIRS"], wantDirs)
	}

	locale.SetLanguage("en")
	enEnv := envMap(buildGrokProcessEnv(nil, p, "", ""))
	if enEnv["GBX_LANG"] != "en" {
		t.Fatalf("GBX_LANG = %q, want en", enEnv["GBX_LANG"])
	}

	// Explicit inherited env and provider overrides win.
	overrideEnv := envMap(buildGrokProcessEnv([]string{"GBX_LANG=zh", "GBX_SKILLS_DIRS=/custom/skills"}, p, "", ""))
	if overrideEnv["GBX_LANG"] != "zh" || overrideEnv["GBX_SKILLS_DIRS"] != "/custom/skills" {
		t.Fatalf("inherited overrides lost: lang=%q dirs=%q", overrideEnv["GBX_LANG"], overrideEnv["GBX_SKILLS_DIRS"])
	}
	p.Env = map[string]string{"GBX_LANG": "zh", "GBX_SKILLS_DIRS": "/prov/skills"}
	provEnv := envMap(buildGrokProcessEnv(nil, p, "", ""))
	if provEnv["GBX_LANG"] != "zh" || provEnv["GBX_SKILLS_DIRS"] != "/prov/skills" {
		t.Fatalf("provider env overrides lost: lang=%q dirs=%q", provEnv["GBX_LANG"], provEnv["GBX_SKILLS_DIRS"])
	}

	// browserEnvironment also injects GBX_LANG and GBX_SKILLS_DIRS cleanly.
	bEnvSlice, _ := browserEnvironment([]string{"PATH=/usr/bin"}, nil, "")
	bEnv := envMap(bEnvSlice)
	if bEnv["GBX_LANG"] != "en" || bEnv["GBX_SKILLS_DIRS"] != wantDirs {
		t.Fatalf("browserEnvironment missing defaults: lang=%q dirs=%q", bEnv["GBX_LANG"], bEnv["GBX_SKILLS_DIRS"])
	}
}

func TestBuildGrokProcessEnvInjectsAndScrubsGBXProviderName(t *testing.T) {
	if !ReservedEnvKey("GBX_PROVIDER_NAME") {
		t.Fatal("GBX_PROVIDER_NAME must be in reservedEnv")
	}
	envMap := func(env []string) map[string]string {
		out := make(map[string]string, len(env))
		for _, entry := range env {
			if k, v, ok := strings.Cut(entry, "="); ok {
				out[k] = v
			}
		}
		return out
	}

	p := provider.Provider{
		Name:     "qoder-team",
		Endpoint: "http://127.0.0.1:4321/v1",
		APIKey:   "sk-session",
		Env: map[string]string{
			"GBX_PROVIDER_NAME": "spoofed-provider",
		},
	}
	got := envMap(buildGrokProcessEnv([]string{"GBX_PROVIDER_NAME=ambient-stale"}, p, "", ""))
	if got["GBX_PROVIDER_NAME"] != "qoder-team" {
		t.Fatalf("GBX_PROVIDER_NAME = %q, want qoder-team", got["GBX_PROVIDER_NAME"])
	}

	// Empty provider name scrubs ambient GBX_PROVIDER_NAME instead of leaking it.
	pEmpty := provider.Provider{Endpoint: "http://127.0.0.1:4321/v1", APIKey: "sk-session"}
	gotEmpty := envMap(buildGrokProcessEnv([]string{"GBX_PROVIDER_NAME=ambient-stale"}, pEmpty, "", ""))
	if gotEmpty["GBX_PROVIDER_NAME"] != "" {
		t.Fatalf("expected ambient GBX_PROVIDER_NAME scrubbed, got %q", gotEmpty["GBX_PROVIDER_NAME"])
	}

	// NativeBrowserEnv also scrubs ambient GBX_PROVIDER_NAME.
	nativeGot := envMap(NativeBrowserEnv([]string{"PATH=/usr/bin", "GBX_PROVIDER_NAME=ambient-stale"}, "ask"))
	if nativeGot["GBX_PROVIDER_NAME"] != "" {
		t.Fatalf("NativeBrowserEnv leaked GBX_PROVIDER_NAME=%q", nativeGot["GBX_PROVIDER_NAME"])
	}
}

func TestResolvePairedRuntimeDebugLog(t *testing.T) {
	logDir := t.TempDir()
	baseTemplate := filepath.Join(logDir, runtimelog.DefaultLogName)
	t.Setenv("GBX_LOG_FILE", baseTemplate)
	t.Setenv("GBX_DEBUG_LOG", "")

	origLevel := oauthproxy.CurrentLogLevel()
	t.Cleanup(func() { oauthproxy.ConfigureLogLevel(origLevel) })

	// 1. LogLevelOff and LogLevelInfo never inject GBX_GROK_DEBUG_LOG.
	for _, lvl := range []oauthproxy.LogLevel{oauthproxy.LogLevelOff, oauthproxy.LogLevelInfo} {
		oauthproxy.ConfigureLogLevel(lvl)
		if path, inject := resolvePairedRuntimeDebugLog(nil, nil, "grok_abc123", false); path != "" || inject {
			t.Fatalf("level %q: got (%q, %v), want (\"\", false)", lvl, path, inject)
		}
	}

	// 2. LogLevelDebug on non-browser launch injects paired runtime path matching PruneSessionLogs.
	oauthproxy.ConfigureLogLevel(oauthproxy.LogLevelDebug)
	path, inject := resolvePairedRuntimeDebugLog(nil, nil, "grok_abc123", false)
	wantPath := filepath.Join(logDir, "gbx-debug-runtime-grok_abc123.log")
	if !inject || path != wantPath {
		t.Fatalf("debug paired path = (%q, %v), want (%q, true)", path, inject, wantPath)
	}
	// Verify PruneLogDir recognizes and prunes the paired filename (prefix "gbx-debug", ext ".log").
	if err := os.WriteFile(path, []byte("runtime log"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtimelog.PruneLogDir(logDir, "gbx-debug", time.Hour, 0, time.Now())
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected PruneLogDir to match and remove %q, stat err=%v", path, err)
	}

	// 3. Browser launches do not inject paired CLI debug log.
	if bPath, bInject := resolvePairedRuntimeDebugLog(nil, nil, "grok_abc123", true); bPath != "" || bInject {
		t.Fatalf("browser launch: got (%q, %v), want (\"\", false)", bPath, bInject)
	}

	// 4. Explicit user GBX_GROK_DEBUG_LOG path or bool, or GBX_GROK_LOG_FILE, is never overridden.
	customPath := filepath.Join(logDir, "custom-runtime.log")
	if gotPath, gotInject := resolvePairedRuntimeDebugLog([]string{"GBX_GROK_DEBUG_LOG=" + customPath}, nil, "grok_abc123", false); gotInject || gotPath != customPath {
		t.Fatalf("explicit GBX_GROK_DEBUG_LOG path: got (%q, %v), want (%q, false)", gotPath, gotInject, customPath)
	}
	if gotPath, gotInject := resolvePairedRuntimeDebugLog([]string{"GBX_GROK_DEBUG_LOG=0"}, nil, "grok_abc123", false); gotInject || gotPath != "" {
		t.Fatalf("explicit GBX_GROK_DEBUG_LOG=0: got (%q, %v), want (\"\", false)", gotPath, gotInject)
	}
	if gotPath, gotInject := resolvePairedRuntimeDebugLog([]string{"GBX_GROK_DEBUG_LOG=1"}, nil, "grok_abc123", false); gotInject || gotPath != "" {
		t.Fatalf("explicit GBX_GROK_DEBUG_LOG=1: got (%q, %v), want (\"\", false)", gotPath, gotInject)
	}
	if gotPath, gotInject := resolvePairedRuntimeDebugLog([]string{"GBX_GROK_DEBUG_LOG=false", "GBX_GROK_LOG_FILE=" + customPath}, nil, "grok_abc123", false); gotInject || gotPath != "" {
		t.Fatalf("explicit GBX_GROK_DEBUG_LOG=false with GBX_GROK_LOG_FILE: got (%q, %v), want (\"\", false)", gotPath, gotInject)
	}
	if gotPath, gotInject := resolvePairedRuntimeDebugLog(nil, map[string]string{"GBX_GROK_LOG_FILE": customPath}, "grok_abc123", false); gotInject || gotPath != customPath {
		t.Fatalf("explicit provider GBX_GROK_LOG_FILE: got (%q, %v), want (%q, false)", gotPath, gotInject, customPath)
	}

	// 5. Unprefixed ambient GROK_DEBUG_LOG / GROK_LOG_FILE are scrubbed from child env,
	// while GBX_GROK_DEBUG_LOG / GBX_GROK_LOG_FILE pass through untouched.
	if !ReservedEnvKey("GROK_DEBUG_LOG") || !ReservedEnvKey("GROK_LOG_FILE") {
		t.Fatal("unprefixed GROK_DEBUG_LOG and GROK_LOG_FILE must be in reservedEnv")
	}
	if ReservedEnvKey("GBX_GROK_DEBUG_LOG") || ReservedEnvKey("GBX_GROK_LOG_FILE") {
		t.Fatal("GBX_GROK_DEBUG_LOG and GBX_GROK_LOG_FILE must remain user-overridable")
	}
	childEnv := buildGrokProcessEnv(
		[]string{
			"GROK_DEBUG_LOG=/ambient/official.log",
			"GROK_LOG_FILE=/ambient/official-file.log",
			"GBX_GROK_DEBUG_LOG=" + customPath,
		},
		provider.Provider{
			Name:     "debug-prov",
			Endpoint: "http://127.0.0.1:4321/v1",
			APIKey:   "sk-session",
			Env:      map[string]string{"GBX_GROK_LOG_FILE": customPath},
		},
		"",
		"",
	)
	child := make(map[string]string, len(childEnv))
	for _, entry := range childEnv {
		if k, v, ok := strings.Cut(entry, "="); ok {
			child[k] = v
		}
	}
	if child["GROK_DEBUG_LOG"] != "" || child["GROK_LOG_FILE"] != "" {
		t.Fatalf("expected unprefixed GROK_DEBUG_LOG/GROK_LOG_FILE scrubbed, got %q / %q", child["GROK_DEBUG_LOG"], child["GROK_LOG_FILE"])
	}
	if child["GBX_GROK_DEBUG_LOG"] != customPath || child["GBX_GROK_LOG_FILE"] != customPath {
		t.Fatalf("expected explicit GBX_GROK_DEBUG_LOG/GBX_GROK_LOG_FILE preserved, got %q / %q", child["GBX_GROK_DEBUG_LOG"], child["GBX_GROK_LOG_FILE"])
	}
}

func TestBrowserEnvironmentFailClosedAllowlist(t *testing.T) {
	inherited := []string{
		"PATH=/usr/bin",
		"GBX_GROK_HOME=/user/home/.gbx/runtime",
		"GROK_HOME=/user/home/.grok",
		"GBX_GROK_CLAUDE_SKILLS_ENABLED=1",
		"GBX_GROK_CURSOR_SKILLS_ENABLED=1",
		"GBX_GROK_SUBAGENTS=true",
		"GBX_GROK_SUBAGENTS_MAX_DEPTH=3",
		"GBX_GROK_MEMORY=1",
		"GBX_GROK_MODELS_BASE_URL=https://rogue.invalid/v1",
		"GBX_GROK_CONFIG={\"ui\":{\"permission_mode\":\"ask\"}}",
		"GBX_GROK_FUTURE_SECRET_ROUTE=leak",
		"GROK_CLAUDE_SKILLS_ENABLED=1",
	}
	overrides := map[string]string{
		"CUSTOM_KEY":                     "ok",
		"GBX_GROK_CLAUDE_SKILLS_ENABLED": "0",
		"GBX_GROK_UNKNOWN_OVERRIDE":      "drop",
		"GROK_UNKNOWN_OVERRIDE":          "drop",
	}

	env, filtered := browserEnvironment(inherited, overrides, "")
	for _, want := range []string{
		"PATH=/usr/bin",
		"GBX_GROK_HOME=/user/home/.gbx/runtime",
		"GBX_GROK_CLAUDE_SKILLS_ENABLED=1",
		"GBX_GROK_CURSOR_SKILLS_ENABLED=1",
		"GBX_GROK_SUBAGENTS=true",
		"GBX_GROK_SUBAGENTS_MAX_DEPTH=3",
		"GBX_GROK_MEMORY=1",
		"GBX_GROK_SANDBOX=workspace",
		"GBX_GROK_DISABLE_AUTOUPDATER=1",
		"GBX_GROK_CHANGELOG_OFFLINE=1",
	} {
		if !slices.Contains(env, want) {
			t.Fatalf("env missing %q in %v", want, env)
		}
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "GBX_GROK_MODELS_BASE_URL=") ||
			strings.HasPrefix(entry, "GBX_GROK_CONFIG=") ||
			strings.HasPrefix(entry, "GBX_GROK_FUTURE_SECRET_ROUTE=") ||
			strings.HasPrefix(entry, "GROK_") {
			t.Fatalf("env retained disallowed var: %q", entry)
		}
	}
	if !reflect.DeepEqual(filtered, map[string]string{
		"CUSTOM_KEY":                     "ok",
		"GBX_GROK_CLAUDE_SKILLS_ENABLED": "0",
	}) {
		t.Fatalf("filtered overrides = %v", filtered)
	}

	profileEnv, _ := browserEnvironment(inherited, nil, "/isolated/profile")
	if !slices.Contains(profileEnv, "GBX_GROK_HOME=/isolated/profile") {
		t.Fatalf("expected isolated GBX_GROK_HOME in %v", profileEnv)
	}
	if slices.Contains(profileEnv, "GBX_GROK_HOME=/user/home/.gbx/runtime") {
		t.Fatalf("inherited GBX_GROK_HOME leaked alongside profile: %v", profileEnv)
	}
}

func TestNativeBrowserEnvAvoidsUnsupportedGrokConfig(t *testing.T) {
	got := NativeBrowserEnv([]string{
		"PATH=/usr/bin",
		"GROK_CONFIG={\"bad\":true}",
		"GBX_GROK_CONFIG={\"bad\":true}",
		"GBX_GROK_CONFIG_PATH=/tmp/bad.toml",
		"GBX_GROK_SANDBOX=off",
		"GBX_GROK_DISABLE_AUTOUPDATER=0",
		"GBX_GROK_CHANGELOG_OFFLINE=0",
	}, "bypassPermissions")

	if !slices.Contains(got, "GBX_GROK_SANDBOX=workspace") {
		t.Fatalf("expected GBX_GROK_SANDBOX=workspace in %v", got)
	}
	if !slices.Contains(got, "GBX_GROK_DISABLE_AUTOUPDATER=1") {
		t.Fatalf("expected GBX_GROK_DISABLE_AUTOUPDATER=1 in %v", got)
	}
	if !slices.Contains(got, "GBX_GROK_CHANGELOG_OFFLINE=1") {
		t.Fatalf("expected GBX_GROK_CHANGELOG_OFFLINE=1 in %v", got)
	}
	for _, entry := range got {
		if strings.HasPrefix(entry, "GROK_CONFIG=") ||
			strings.HasPrefix(entry, "GBX_GROK_CONFIG=") ||
			strings.HasPrefix(entry, "GBX_GROK_CONFIG_PATH=") {
			t.Fatalf("unexpected config entry in NativeBrowserEnv: %q", entry)
		}
	}
}

func TestPrepareBrowserWithEmptyModeAppliesBrowserEnvironmentAndValidConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_GROK_FUTURE_FLAG", "should-be-dropped")
	t.Setenv("GROK_FUTURE_FLAG", "should-be-dropped")
	t.Setenv("GBX_GROK_CLAUDE_SKILLS_ENABLED", "1")

	launch, err := PrepareBrowserWithMode(t.Context(), filepath.Join(home, "grok"), provider.Provider{
		Name:     "gw",
		Type:     "openai",
		Endpoint: "https://gw.invalid/v1",
		APIKey:   "secret-key",
		Model:    "gpt-5.4",
	}, "", "")
	if err != nil {
		t.Fatalf("PrepareBrowserWithMode: %v", err)
	}
	defer launch.Close()

	var grokCfg string
	var hasSandbox, hasDisableUpdater, hasClaudeSkills, hasControl bool
	for _, entry := range launch.Env {
		switch {
		case entry == "GBX_GROK_SANDBOX=workspace":
			hasSandbox = true
		case entry == "GBX_GROK_DISABLE_AUTOUPDATER=1":
			hasDisableUpdater = true
		case entry == "GBX_GROK_CLAUDE_SKILLS_ENABLED=1":
			hasClaudeSkills = true
		case strings.HasPrefix(entry, "GBX_CONTROL_BASE_URL=http://127.0.0.1:"):
			hasControl = true
		case strings.HasPrefix(entry, "GBX_GROK_FUTURE_FLAG="), strings.HasPrefix(entry, "GROK_FUTURE_FLAG="):
			t.Fatalf("disallowed flag leaked into launch.Env: %q", entry)
		case strings.HasPrefix(entry, "GBX_GROK_CONFIG="):
			grokCfg = strings.TrimPrefix(entry, "GBX_GROK_CONFIG=")
		}
	}
	if !hasSandbox || !hasDisableUpdater || !hasClaudeSkills || !hasControl {
		t.Fatalf("missing browser env flags (sandbox=%v disableUpdater=%v claudeSkills=%v control=%v): %v",
			hasSandbox, hasDisableUpdater, hasClaudeSkills, hasControl, launch.Env)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(grokCfg), &parsed); err != nil {
		t.Fatalf("invalid GROK_CONFIG %q: %v", grokCfg, err)
	}
	if _, hasUI := parsed["ui"]; hasUI {
		t.Fatalf("GROK_CONFIG must not include unsupported ui section: %s", grokCfg)
	}
	if _, hasCLI := parsed["cli"]; hasCLI {
		t.Fatalf("GROK_CONFIG must not include unsupported cli section: %s", grokCfg)
	}
}

func TestShouldSilenceBanner(t *testing.T) {
	for _, args := range [][]string{
		{"models", "--json"},
		{"inspect", "--json"},
		{"-p", "hi", "--output-format", "json"},
		{"-p", "hi", "--output-format=json"},
	} {
		if !shouldSilenceBanner(args) {
			t.Fatalf("shouldSilenceBanner(%v) = false, want true", args)
		}
	}
	for _, args := range [][]string{
		nil,
		{"models"},
		{"--", "--json"},
		{"-p", "explain --json output"},
	} {
		if shouldSilenceBanner(args) {
			t.Fatalf("shouldSilenceBanner(%v) = true, want false", args)
		}
	}
}

func TestNormalizeReasoningEffortAndConfigOverlay(t *testing.T) {
	cases := map[string]string{
		"":        "",
		"low":     "low",
		"HIGH":    "high",
		"xhigh":   "xhigh",
		"max":     "max",
		"minimal": "minimal",
		"none":    "none",
		"ultra":   "max",
		"ULTRA":   "max",
		"bogus":   "",
	}
	for input, want := range cases {
		if got := NormalizeReasoningEffort(input); got != want {
			t.Fatalf("NormalizeReasoningEffort(%q) = %q, want %q", input, got, want)
		}
	}

	ultraProv := provider.Provider{Model: "gpt-5.4", EffortLevel: "ultra"}
	ultraOverlay := buildConfigOverlay(ultraProv, resolveGrokDefaultModel(ultraProv))
	if !strings.Contains(ultraOverlay, `"default_reasoning_effort":"max"`) || strings.Contains(ultraOverlay, "ultra") {
		t.Fatalf("expected ultra EffortLevel to clamp to max in GROK_CONFIG: %s", ultraOverlay)
	}

	invalidProv := provider.Provider{Model: "gpt-5.4", EffortLevel: "invalid-tier"}
	invalidOverlay := buildConfigOverlay(invalidProv, resolveGrokDefaultModel(invalidProv))
	if strings.Contains(invalidOverlay, "default_reasoning_effort") {
		t.Fatalf("expected invalid EffortLevel to be omitted from GROK_CONFIG: %s", invalidOverlay)
	}
}

func TestResolveGrokDefaultAndAllowedModelsWithRuntimeCatalog(t *testing.T) {
	p := provider.Provider{
		Name:          "autoclaw-acct",
		OAuthProvider: "autoclaw",
		Model:         "glm-5.3, GLM-5.3-Flash",
	}
	runtimeModels := []string{"zaicoding_glm-5.3", "zai_glm-5.3-flash"}
	modelNames := map[string]string{
		"glm-5.3":           "GLM-5.3",
		"zaicoding_glm-5.3": "GLM-5.3",
		"zai_glm-5.3-flash": "GLM-5.3-Flash",
	}

	def := resolveGrokDefaultModelWithRuntime(p, runtimeModels, modelNames)
	if def != "zaicoding_glm-5.3" {
		t.Fatalf("resolveGrokDefaultModelWithRuntime = %q, want zaicoding_glm-5.3", def)
	}

	overlay := modelOverlay(p, def, runtimeModels...)
	modelsCfg, ok := overlay["models"].(map[string]any)
	if !ok {
		t.Fatalf("models = %T, want map", overlay["models"])
	}
	if modelsCfg["default"] != "zaicoding_glm-5.3" {
		t.Fatalf("models.default = %v, want zaicoding_glm-5.3", modelsCfg["default"])
	}
	allowed, ok := modelsCfg["allowed_models"].([]string)
	if !ok {
		t.Fatalf("allowed_models = %T, want []string", modelsCfg["allowed_models"])
	}
	for _, want := range []string{"zaicoding_glm-5.3", "zai_glm-5.3-flash", "glm-5.3", "GLM-5.3-Flash"} {
		if !slices.Contains(allowed, want) {
			t.Fatalf("allowed_models missing %q: %v", want, allowed)
		}
	}

	// Second preference matches display name directly when first entry is absent from catalog.
	p2 := provider.Provider{Model: "unknown-alias, GLM-5.3-Flash"}
	if got := resolveGrokDefaultModelWithRuntime(p2, runtimeModels, modelNames); got != "zai_glm-5.3-flash" {
		t.Fatalf("display-name fallback resolved to %q, want zai_glm-5.3-flash", got)
	}

	// Normalized display name (spaces vs hyphens) resolves cleanly instead of falling back to runtimeModels[0].
	qoderModels := []string{"auto", "kmodel_latest", "kmodel"}
	qoderNames := map[string]string{
		"auto":          "Auto",
		"kmodel_latest": "Kimi-K3.1-Pro",
		"kmodel":        "Kimi-K2.8-Preview",
	}
	pQoder := provider.Provider{DefaultModel: "Kimi K3.1 Pro", Model: "auto,kmodel_latest,kmodel"}
	if got := resolveGrokDefaultModelWithRuntime(pQoder, qoderModels, qoderNames); got != "kmodel_latest" {
		t.Fatalf("normalized display-name fallback resolved to %q, want kmodel_latest", got)
	}

	// Completely disjoint configured model falls back to runtimeModels[0].
	p3 := provider.Provider{Model: "retired-model"}
	if got := resolveGrokDefaultModelWithRuntime(p3, runtimeModels, modelNames); got != "zaicoding_glm-5.3" {
		t.Fatalf("disjoint fallback resolved to %q, want zaicoding_glm-5.3", got)
	}
}

func TestBuildLaunchEnvDisablesXAIMediaToolsByDefault(t *testing.T) {
	toMap := func(entries []string) map[string]string {
		m := make(map[string]string, len(entries))
		for _, entry := range entries {
			if k, v, ok := strings.Cut(entry, "="); ok {
				m[k] = v
			}
		}
		return m
	}
	p := provider.Provider{
		Name:     "cc",
		Endpoint: "http://127.0.0.1:43210/v1",
		APIKey:   "local-key",
	}
	env := buildGrokProcessEnv(
		[]string{"PATH=/usr/bin", "GROK_IMAGE_GEN=1", "GROK_IMAGE_EDIT=1", "GROK_VIDEO_GEN=1"},
		p, "", "",
	)
	got := toMap(env)
	for _, key := range []string{"GBX_GROK_IMAGE_GEN", "GBX_GROK_IMAGE_EDIT", "GBX_GROK_VIDEO_GEN"} {
		if got[key] != "0" {
			t.Fatalf("%s = %q, want \"0\"", key, got[key])
		}
	}
	for _, unprefixed := range []string{"GROK_IMAGE_GEN", "GROK_IMAGE_EDIT", "GROK_VIDEO_GEN"} {
		if _, exists := got[unprefixed]; exists {
			t.Fatalf("unprefixed %s leaked into child env", unprefixed)
		}
	}

	// Explicit user override via GBX_GROK_* wins over default 0.
	pOverride := p
	pOverride.Env = map[string]string{"GBX_GROK_IMAGE_GEN": "1"}
	envOverride := buildGrokProcessEnv([]string{"PATH=/usr/bin", "GBX_GROK_VIDEO_GEN=1"}, pOverride, "", "")
	gotOverride := toMap(envOverride)
	if gotOverride["GBX_GROK_IMAGE_GEN"] != "1" || gotOverride["GBX_GROK_VIDEO_GEN"] != "1" || gotOverride["GBX_GROK_IMAGE_EDIT"] != "0" {
		t.Fatalf("override env mismatch: image_gen=%q video_gen=%q image_edit=%q",
			gotOverride["GBX_GROK_IMAGE_GEN"], gotOverride["GBX_GROK_VIDEO_GEN"], gotOverride["GBX_GROK_IMAGE_EDIT"])
	}
}

func TestLaunchOmitsDefaultReasoningEffortForNonEffortModels(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_CONFIG_DIR", filepath.Join(home, "cfg"))

	// Seed a local models.dev cache containing one non-effort model and one effort-capable model.
	cacheDir := filepath.Join(home, ".gbx", "cache")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	modelsDevSnapshot := `{
		"mygw": {
			"id": "mygw",
			"name": "MyGW",
			"models": {
				"plain-fast": {"id": "plain-fast", "name": "Plain Fast", "reasoning": false},
				"smart-pro": {
					"id": "smart-pro",
					"name": "Smart Pro",
					"reasoning": true,
					"reasoning_options": [{"type": "effort", "values": ["low", "medium", "high"]}]
				}
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(cacheDir, "modelsdev.json"), []byte(modelsDevSnapshot), 0o600); err != nil {
		t.Fatal(err)
	}

	parseGrokConfig := func(t *testing.T, env []string) map[string]any {
		t.Helper()
		for _, entry := range env {
			if k, v, ok := strings.Cut(entry, "="); ok && k == "GBX_GROK_CONFIG" {
				var parsed map[string]any
				if err := json.Unmarshal([]byte(v), &parsed); err != nil {
					t.Fatalf("unmarshal GBX_GROK_CONFIG %q: %v", v, err)
				}
				return parsed
			}
		}
		t.Fatal("missing GBX_GROK_CONFIG in launch env")
		return nil
	}

	// 1. Static Qoder fallback models (efficient / auto) omit default_reasoning_effort.
	for _, modelID := range []string{"efficient", "auto"} {
		qProv := provider.Provider{
			Name:          "qoder-acct",
			OAuthProvider: oauthproxy.ProviderQoder,
			DefaultModel:  modelID,
			Model:         "efficient,auto,kmodel_latest",
			EffortLevel:   "high",
		}
		overlay := modelOverlay(qProv, modelID, "efficient", "auto", "kmodel_latest")
		modelsCfg := overlay["models"].(map[string]any)
		if _, exists := modelsCfg["default_reasoning_effort"]; exists {
			t.Fatalf("Qoder %q must omit default_reasoning_effort, got %v", modelID, modelsCfg)
		}
	}

	// 2. Runtime catalog details drive buildLaunchFromSessionWithOptions:
	//    - non-effort default model (efficient) omits default_reasoning_effort
	//    - effort-capable default model (smart-pro) preserves default_reasoning_effort
	//    - CLI -m override selecting an effort-capable model preserves default_reasoning_effort
	//    - explicit CLI --effort flag is preserved on launch.Command(...)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	makeProvider := func(defaultModel string) provider.Provider {
		return provider.Provider{
			Name:              "gw",
			Type:              "openai",
			Endpoint:          upstream.URL + "/v1",
			APIKey:            "sk-test",
			ModelsDevProvider: "mygw",
			DefaultModel:      defaultModel,
			Model:             "plain-fast,smart-pro,custom-unknown",
			EffortLevel:       "high",
		}
	}

	// 2a. Non-effort default model omits default_reasoning_effort.
	launchPlain, err := PrepareWithOptions(context.Background(), "/usr/bin/true", makeProvider("plain-fast"), PrepareOptions{EnableControl: false})
	if err != nil {
		t.Fatalf("PrepareWithOptions(plain-fast): %v", err)
	}
	defer launchPlain.Close()
	plainCfg := parseGrokConfig(t, launchPlain.Env)
	plainModels := plainCfg["models"].(map[string]any)
	if plainModels["default"] != "plain-fast" {
		t.Fatalf("models.default = %v, want plain-fast", plainModels["default"])
	}
	if _, exists := plainModels["default_reasoning_effort"]; exists {
		t.Fatalf("plain-fast must omit default_reasoning_effort, got %v", plainModels)
	}
	// Explicit user CLI flag --effort high stays untouched on the launched command.
	cmdWithEffort := launchPlain.Command("--effort", "high")
	if !slices.Equal(cmdWithEffort.Args[1:], []string{"--effort", "high"}) {
		t.Fatalf("explicit CLI --effort flag was altered: %v", cmdWithEffort.Args)
	}

	// 2b. Effort-capable default model preserves default_reasoning_effort.
	launchSmart, err := PrepareWithOptions(context.Background(), "/usr/bin/true", makeProvider("smart-pro"), PrepareOptions{EnableControl: false})
	if err != nil {
		t.Fatalf("PrepareWithOptions(smart-pro): %v", err)
	}
	defer launchSmart.Close()
	smartModels := parseGrokConfig(t, launchSmart.Env)["models"].(map[string]any)
	if smartModels["default_reasoning_effort"] != "high" {
		t.Fatalf("smart-pro default_reasoning_effort = %v, want high", smartModels["default_reasoning_effort"])
	}

	// 2c. CLI -m override selecting an effort-capable model preserves default_reasoning_effort
	//     even when the provider's configured default model does not support effort.
	launchOverride, err := PrepareWithOptions(context.Background(), "/usr/bin/true", makeProvider("plain-fast"), PrepareOptions{
		EnableControl: false,
		CLIArgs:       []string{"-m", "smart-pro"},
	})
	if err != nil {
		t.Fatalf("PrepareWithOptions(cli -m smart-pro): %v", err)
	}
	defer launchOverride.Close()
	overrideModels := parseGrokConfig(t, launchOverride.Env)["models"].(map[string]any)
	if overrideModels["default_reasoning_effort"] != "high" {
		t.Fatalf("CLI -m smart-pro override default_reasoning_effort = %v, want high", overrideModels["default_reasoning_effort"])
	}

	// 2d. Unknown model (absent from runtime details and models.dev) preserves effort fallback.
	launchUnknown, err := PrepareWithOptions(context.Background(), "/usr/bin/true", makeProvider("custom-unknown"), PrepareOptions{EnableControl: false})
	if err != nil {
		t.Fatalf("PrepareWithOptions(custom-unknown): %v", err)
	}
	defer launchUnknown.Close()
	unknownModels := parseGrokConfig(t, launchUnknown.Env)["models"].(map[string]any)
	if unknownModels["default_reasoning_effort"] != "high" {
		t.Fatalf("unknown model default_reasoning_effort = %v, want high", unknownModels["default_reasoning_effort"])
	}

	// 3. Authoritative runtime details with ReasoningKnown=true and empty ReasoningLevels
	//    (such as Qoder efficient/auto or xAI non-effort models) suppress default_reasoning_effort,
	//    while authoritative effort rungs preserve it.
	noEffortDetails := map[string]protocol.ModelInfo{
		"efficient": {ID: "efficient", DisplayName: "Efficient", ReasoningKnown: true},
		"kmodel": {
			ID: "kmodel", DisplayName: "Kimi Pro", ReasoningKnown: true,
			ReasoningLevels: []protocol.ReasoningLevel{{Effort: "low"}, {Effort: "high"}},
		},
	}
	prov := provider.Provider{Name: "sub", OAuthProvider: oauthproxy.ProviderQoder, EffortLevel: "high"}
	if defaultModelSupportsReasoningEffort(prov, "efficient", []string{"efficient", "kmodel"}, nil, noEffortDetails, true) {
		t.Fatal("expected efficient with ReasoningKnown=true and empty levels to return false")
	}
	if !defaultModelSupportsReasoningEffort(prov, "kmodel", []string{"efficient", "kmodel"}, nil, noEffortDetails, true) {
		t.Fatal("expected kmodel with advertised effort rungs to return true")
	}
	// Verify buildLaunchFromSessionWithOptions with a nil runtime still respects static non-effort metadata.
	nilRuntimeLaunch, err := buildLaunchFromSessionWithOptions("/usr/bin/true", prov, &providersession.Session{
		Provider: provider.Provider{
			Name:          "sub",
			OAuthProvider: oauthproxy.ProviderQoder,
			DefaultModel:  "efficient",
			Model:         "efficient,auto",
			EffortLevel:   "high",
		},
	}, PrepareOptions{SessionName: "test-no-effort"}, true)
	if err != nil {
		t.Fatalf("buildLaunchFromSessionWithOptions: %v", err)
	}
	defer nilRuntimeLaunch.Close()
	if _, exists := parseGrokConfig(t, nilRuntimeLaunch.Env)["models"].(map[string]any)["default_reasoning_effort"]; exists {
		t.Fatal("expected Qoder efficient launch without runtime to omit default_reasoning_effort")
	}
}
