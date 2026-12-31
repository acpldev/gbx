package groklaunch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/grokbundle"
	"github.com/acpldev/gbx/internal/locale"
	"github.com/acpldev/gbx/internal/modelrouting"
	"github.com/acpldev/gbx/internal/modelsdev"
	"github.com/acpldev/gbx/internal/oauthproxy"
	"github.com/acpldev/gbx/internal/process"
	"github.com/acpldev/gbx/internal/protocol"
	"github.com/acpldev/gbx/internal/provider"
	"github.com/acpldev/gbx/internal/providersession"
)

// Launch is a prepared Grok Build process spec: its embedded loopback
// runtime, optional switchable control gateway, environment, and default model
// selection. The caller must Close it.
type Launch struct {
	Path            string
	AuthPath        string
	DefaultModel    string
	RuntimeLogPath  string
	Env             []string
	Session         *providersession.Session
	Control         *ControlGateway
	borrowedSession bool
}

// Close removes the per-session empty auth file and stops the embedded control
// gateway / proxy when owned by this launch. It is safe to call more than once.
func (l *Launch) Close() {
	if l == nil {
		return
	}
	if l.AuthPath != "" {
		_ = os.Remove(l.AuthPath)
		l.AuthPath = ""
	}
	if l.Control != nil {
		l.Control.Close()
		l.Control = nil
		return
	}
	if l.Session != nil && !l.borrowedSession {
		l.Session.Close()
	}
}

// Command returns a Grok Build process using this launch's path and env.
// Extra args are passed verbatim. Stdio is left unset.
func (l *Launch) Command(args ...string) *exec.Cmd {
	if l == nil {
		return nil
	}
	cmd := process.Command(l.Path, args...)
	cmd.Env = l.Env
	return cmd
}

func newGrokSessionName() string {
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return "grok_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "grok_" + hex.EncodeToString(raw)
}

func resolveGrokDefaultModel(p provider.Provider) string {
	if def := provider.StripContextSuffix(provider.NormalizeModelID(p.DefaultModel)); def != "" {
		return def
	}
	for _, candidate := range modelrouting.SplitCSV(provider.RuntimeModelSpec(p)) {
		if m := provider.StripContextSuffix(candidate); m != "" {
			return m
		}
	}
	return ""
}

func normalizeGrokModelLookup(value string) string {
	value = strings.ToLower(strings.TrimSpace(provider.StripContextSuffix(value)))
	if value == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(value))
	for _, r := range value {
		switch r {
		case '-', '_', ' ', '\t', '\n', '\r':
			continue
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func resolveGrokDefaultModelWithRuntime(p provider.Provider, runtimeModels []string, modelNames map[string]string) string {
	if len(runtimeModels) == 0 {
		return resolveGrokDefaultModel(p)
	}
	lookupDisplay := func(key string) string {
		for k, v := range modelNames {
			if strings.EqualFold(strings.TrimSpace(k), key) ||
				strings.EqualFold(provider.StripContextSuffix(k), key) {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	candidates := make([]string, 0, 1+len(modelrouting.SplitCSV(provider.RuntimeModelSpec(p))))
	if def := provider.StripContextSuffix(provider.NormalizeModelID(p.DefaultModel)); def != "" {
		candidates = append(candidates, def)
	}
	candidates = append(candidates, modelrouting.SplitCSV(provider.RuntimeModelSpec(p))...)
	for _, rawCandidate := range candidates {
		candidate := provider.StripContextSuffix(rawCandidate)
		if candidate == "" {
			continue
		}
		for _, rm := range runtimeModels {
			stripped := provider.StripContextSuffix(rm)
			if stripped != "" && strings.EqualFold(stripped, candidate) {
				return stripped
			}
		}
		candDisplay := lookupDisplay(candidate)
		for _, rm := range runtimeModels {
			stripped := provider.StripContextSuffix(rm)
			if stripped == "" {
				continue
			}
			rmDisplay := lookupDisplay(stripped)
			if rmDisplay != "" && (strings.EqualFold(rmDisplay, candidate) || (candDisplay != "" && strings.EqualFold(rmDisplay, candDisplay))) {
				return stripped
			}
		}
		normCand := normalizeGrokModelLookup(candidate)
		if normCand != "" {
			matched := ""
			count := 0
			for _, rm := range runtimeModels {
				stripped := provider.StripContextSuffix(rm)
				if stripped == "" {
					continue
				}
				rmDisplay := lookupDisplay(stripped)
				if (rmDisplay != "" && normalizeGrokModelLookup(rmDisplay) == normCand) ||
					normalizeGrokModelLookup(stripped) == normCand {
					matched = stripped
					count++
				}
			}
			if count == 1 {
				return matched
			}
		}
	}
	for _, rm := range runtimeModels {
		if stripped := provider.StripContextSuffix(rm); stripped != "" {
			return stripped
		}
	}
	return resolveGrokDefaultModel(p)
}

func resolveGrokAllowedModels(p provider.Provider, extraModels ...string) []string {
	var allowed []string
	seen := make(map[string]struct{})
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		allowed = append(allowed, id)
	}
	for _, candidate := range modelrouting.SplitCSV(provider.RuntimeModelSpec(p)) {
		add(provider.StripContextSuffix(candidate))
		add(candidate)
	}
	for _, extra := range extraModels {
		add(provider.StripContextSuffix(extra))
		add(extra)
	}
	return allowed
}

func buildConfigOverlay(p provider.Provider, defaultModel string) string {
	raw, _ := json.Marshal(modelOverlay(p, defaultModel))
	return string(raw)
}

// NormalizeReasoningEffort maps a GBX reasoning effort tier onto Grok Build's
// accepted ReasoningEffort enum (none, minimal, low, medium, high, xhigh, max),
// clamping Codex's "ultra" tier to "max" and dropping unrecognized values.
func NormalizeReasoningEffort(level string) string {
	switch normalized := strings.ToLower(strings.TrimSpace(level)); normalized {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return normalized
	case "ultra":
		return "max"
	default:
		return ""
	}
}

// resolveGrokHelperModel returns the model for Grok's side calls (titles and
// prompt suggestions): the provider's summary role override or HelperModel
// matched case-insensitively against the runtime catalog, or the default model
// when none is configured.
func resolveGrokHelperModel(p provider.Provider, defaultModel string, runtimeModels []string) string {
	helper := ""
	if summary := strings.TrimSpace(provider.NormalizeHelperModels(p.HelperModels)[provider.HelperRoleSummary]); summary != "" {
		helper = provider.StripContextSuffix(provider.NormalizeModelID(summary))
	}
	if helper == "" {
		helper = provider.StripContextSuffix(provider.NormalizeModelID(p.HelperModel))
	}
	if helper == "" {
		return defaultModel
	}
	for _, rm := range runtimeModels {
		if stripped := provider.StripContextSuffix(rm); strings.EqualFold(stripped, helper) {
			return stripped
		}
	}
	return helper
}

func lookupModelDetailCI(details map[string]protocol.ModelInfo, modelID string) (protocol.ModelInfo, bool) {
	if len(details) == 0 {
		return protocol.ModelInfo{}, false
	}
	trimmed := strings.TrimSpace(modelID)
	if trimmed == "" {
		return protocol.ModelInfo{}, false
	}
	bare := strings.TrimSpace(provider.StripContextSuffix(trimmed))
	for _, key := range []string{trimmed, strings.ToLower(trimmed), bare, strings.ToLower(bare)} {
		if key == "" {
			continue
		}
		if info, ok := details[key]; ok {
			return info, true
		}
	}
	for k, info := range details {
		kTrim := strings.TrimSpace(k)
		if strings.EqualFold(kTrim, trimmed) || (bare != "" && strings.EqualFold(kTrim, bare)) {
			return info, true
		}
	}
	return protocol.ModelInfo{}, false
}

// defaultModelSupportsReasoningEffort reports whether modelID supports
// reasoning_effort controls according to runtime catalog metadata, static
// provider catalog metadata, and models.dev. Returning false avoids emitting a
// spurious models.default_reasoning_effort overlay on models whose /v1/models
// entry advertises supports_reasoning_effort=false (such as Qoder efficient/auto).
func defaultModelSupportsReasoningEffort(
	p provider.Provider,
	modelID string,
	runtimeModels []string,
	runtimeNames map[string]string,
	runtimeDetails map[string]protocol.ModelInfo,
	catalogAuthoritative bool,
) bool {
	trimmed := strings.TrimSpace(provider.StripContextSuffix(modelID))
	if trimmed == "" {
		return true
	}
	detail, hasDetail := lookupModelDetailCI(runtimeDetails, modelID)
	displayName := lookupModelLabelCaseInsensitive(runtimeNames, modelID)
	if displayName == "" && trimmed != strings.TrimSpace(modelID) {
		displayName = lookupModelLabelCaseInsensitive(runtimeNames, trimmed)
	}
	if displayName == "" && hasDetail {
		displayName = strings.TrimSpace(detail.DisplayName)
	}
	if !hasDetail {
		_, staticLabels, staticDetails, _ := oauthproxy.StaticProviderModelDetails(p)
		if staticDetail, ok := lookupModelDetailCI(staticDetails, modelID); ok {
			detail = staticDetail
			hasDetail = true
		}
		if displayName == "" {
			displayName = lookupModelLabelCaseInsensitive(staticLabels, modelID)
		}
	}
	if displayName == "" {
		displayName = lookupModelLabelCaseInsensitive(p.ModelLabels, modelID)
	}
	if !hasDetail && catalogAuthoritative && strings.EqualFold(strings.TrimSpace(p.OAuthProvider), oauthproxy.ProviderQoder) {
		for _, rm := range runtimeModels {
			if strings.EqualFold(provider.StripContextSuffix(rm), trimmed) {
				return false
			}
		}
	}
	index, _ := modelsdev.CachedIndex()
	mdProviderID := oauthproxy.ModelsDevProviderID(p)
	supports, _, _ := oauthproxy.ResolveGrokModelEffort(index, mdProviderID, trimmed, displayName, detail, hasDetail)
	return supports
}

func cliModelAndEffortOverrides(args []string) (modelOverride string, hasEffortOverride bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		switch {
		case arg == "--model" || arg == "-m":
			if i+1 < len(args) {
				modelOverride = strings.TrimSpace(args[i+1])
				i++
			}
		case strings.HasPrefix(arg, "--model="):
			modelOverride = strings.TrimSpace(strings.TrimPrefix(arg, "--model="))
		case strings.HasPrefix(arg, "-m") && len(arg) > 2:
			modelOverride = strings.TrimSpace(strings.TrimPrefix(arg, "-m"))
		case arg == "--effort" || arg == "--reasoning-effort":
			hasEffortOverride = true
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(arg, "--effort=") || strings.HasPrefix(arg, "--reasoning-effort="):
			hasEffortOverride = true
		case arg == "-p" || arg == "--prompt" || arg == "--prompt-file" || arg == "--prompt-json" ||
			arg == "--system-prompt" || arg == "--system-prompt-override" || arg == "--append-system-prompt":
			if i+1 < len(args) {
				i++
			}
		}
	}
	return modelOverride, hasEffortOverride
}

func modelOverlay(p provider.Provider, defaultModel string, runtimeModels ...string) map[string]any {
	emitEffort := defaultModelSupportsReasoningEffort(p, defaultModel, runtimeModels, nil, nil, false)
	return modelOverlayWithEffort(p, defaultModel, emitEffort, runtimeModels...)
}

func modelOverlayWithEffort(p provider.Provider, defaultModel string, emitEffort bool, runtimeModels ...string) map[string]any {
	modelsCfg := make(map[string]any)
	if defaultModel != "" {
		modelsCfg["default"] = defaultModel
		modelsCfg["web_search"] = defaultModel
		modelsCfg["image_description"] = defaultModel
	}
	helperModel := resolveGrokHelperModel(p, defaultModel, runtimeModels)
	if helperModel != "" {
		modelsCfg["session_summary"] = helperModel
		modelsCfg["prompt_suggestion"] = helperModel
	}
	allowed := make([]string, 0, 2+len(runtimeModels))
	seen := make(map[string]struct{})
	for _, pinned := range []string{defaultModel, helperModel} {
		if id := strings.TrimSpace(pinned); id != "" {
			if _, ok := seen[id]; !ok {
				allowed = append(allowed, id)
				seen[id] = struct{}{}
			}
		}
	}
	for _, id := range resolveGrokAllowedModels(p, runtimeModels...) {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		allowed = append(allowed, id)
	}
	if len(allowed) > 0 {
		modelsCfg["allowed_models"] = allowed
	}
	if emitEffort {
		if effort := NormalizeReasoningEffort(p.EffortLevel); effort != "" {
			modelsCfg["default_reasoning_effort"] = effort
		}
	}
	out := make(map[string]any)
	if len(modelsCfg) > 0 {
		out["models"] = modelsCfg
	}
	if defaultModel != "" || len(allowed) > 0 {
		out["features"] = map[string]any{
			"subagent_model_inheritance": true,
		}
	}
	return out
}

var reservedEnv = map[string]struct{}{
	// Prefixed runtime routing/auth variables owned by gbx.
	"GBX_GROK_MODELS_BASE_URL":          {},
	"GBX_GROK_MODELS_LIST_URL":          {},
	"GBX_GROK_CLI_CHAT_PROXY_BASE_URL":  {},
	"GBX_XAI_API_KEY":                   {},
	"GBX_GROK_CODE_XAI_API_KEY":         {},
	"GBX_GROK_AUTH":                     {},
	"GBX_GROK_AUTH_PATH":                {},
	"GBX_GROK_AUTH_PROVIDER_COMMAND":    {},
	"GBX_GROK_CONFIG":                   {},
	"GBX_GROK_CONFIG_PATH":              {},
	"GBX_GROK_DEFAULT_MODEL":            {},
	"GBX_GROK_WEB_SEARCH_MODEL":         {},
	"GBX_GROK_IMAGE_DESCRIPTION_MODEL":  {},
	"GBX_GROK_SESSION_SUMMARY_MODEL":    {},
	"GBX_GROK_PROMPT_SUGGESTIONS_MODEL": {},
	"GBX_GROK_XAI_API_BASE_URL":         {},
	"GBX_CONTROL_BASE_URL":              {},
	"GBX_PROVIDER_NAME":                 {},
	"GBX_RESUME_CMD":                    {},
	"GBX_BUILTIN_MCP_URL":               {},
	"GBX_BUILTIN_MCP_NAME":              {},
	// Legacy unprefixed Grok/xAI variables scrubbed so an ambient official
	// `grok` environment never leaks into gbx-runtime-gb.
	"GROK_MODELS_BASE_URL":          {},
	"GROK_MODELS_LIST_URL":          {},
	"GROK_CLI_CHAT_PROXY_BASE_URL":  {},
	"XAI_API_KEY":                   {},
	"GROK_CODE_XAI_API_KEY":         {},
	"GROK_AUTH":                     {},
	"GROK_AUTH_PATH":                {},
	"GROK_AUTH_PROVIDER_COMMAND":    {},
	"GROK_CONFIG":                   {},
	"GROK_CONFIG_PATH":              {},
	"GROK_DEFAULT_MODEL":            {},
	"GROK_WEB_SEARCH_MODEL":         {},
	"GROK_IMAGE_DESCRIPTION_MODEL":  {},
	"GROK_SESSION_SUMMARY_MODEL":    {},
	"GROK_PROMPT_SUGGESTIONS_MODEL": {},
	"GROK_XAI_API_BASE_URL":         {},
	"GROK_DEBUG_LOG":                {},
	"GROK_LOG_FILE":                 {},
	"GROK_IMAGE_GEN":                {},
	"GROK_IMAGE_EDIT":               {},
	"GROK_VIDEO_GEN":                {},
}

// gbxSideCallDefaults turns off Grok Build helper requests that would bill
// the user's provider on every turn when no dedicated helper model is set:
// next-prompt suggestions and the dashboard turn summary. When a helper model
// (or summary role override) is configured, side calls default on. The user's
// environment or provider env always wins.
var gbxSideCallDefaults = [][2]string{
	{"GBX_GROK_PROMPT_SUGGESTIONS", "false"},
	{"GBX_GROK_TURN_SUMMARY", "0"},
}

var gbxSideCallHelperDefaults = [][2]string{
	{"GBX_GROK_PROMPT_SUGGESTIONS", "true"},
	{"GBX_GROK_TURN_SUMMARY", "1"},
}

// gbxMediaToolDefaults disables xAI-only media generation tools (image_gen,
// image_edit, image_to_video, reference_to_video) on gbx-routed launches so
// third-party models do not waste prompt tokens on unusable xAI tool schemas.
// Explicit user environment or provider env overrides always win.
var gbxMediaToolDefaults = [][2]string{
	{"GBX_GROK_IMAGE_GEN", "0"},
	{"GBX_GROK_IMAGE_EDIT", "0"},
	{"GBX_GROK_VIDEO_GEN", "0"},
}

func defaultGBXLang() string {
	if locale.IsChinese() {
		return "zh"
	}
	return "en"
}

func defaultGBXSkillsDirs() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	dirs := []string{
		filepath.Join(home, ".gbx", "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".grok", "skills"),
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

func ensureGBXLocaleAndSkillsEnv(env []string) []string {
	hasLang := false
	hasSkills := false
	cleaned := make([]string, 0, len(env)+2)
	for _, entry := range env {
		key, val, ok := strings.Cut(entry, "=")
		if !ok {
			cleaned = append(cleaned, entry)
			continue
		}
		if sameEnvKey(key, "GBX_LANG") {
			if strings.TrimSpace(val) == "" {
				continue
			}
			hasLang = true
		}
		if sameEnvKey(key, "GBX_SKILLS_DIRS") {
			if strings.TrimSpace(val) == "" {
				continue
			}
			hasSkills = true
		}
		cleaned = append(cleaned, entry)
	}
	if !hasLang {
		cleaned = append(cleaned, "GBX_LANG="+defaultGBXLang())
	}
	if !hasSkills {
		if dirs := defaultGBXSkillsDirs(); dirs != "" {
			cleaned = append(cleaned, "GBX_SKILLS_DIRS="+dirs)
		}
	}
	return cleaned
}

func providerHasSummaryHelper(p provider.Provider) bool {
	if strings.TrimSpace(provider.NormalizeModelID(p.HelperModel)) != "" {
		return true
	}
	return strings.TrimSpace(provider.NormalizeHelperModels(p.HelperModels)[provider.HelperRoleSummary]) != ""
}

// ReservedEnvKey reports whether Grok routing owns a variable.
func ReservedEnvKey(key string) bool {
	_, ok := reservedEnv[strings.ToUpper(key)]
	return ok
}

func buildGrokProcessEnv(inherited []string, p provider.Provider, configJSON, authPath string) []string {
	return buildGrokProcessEnvWithControl(inherited, p, configJSON, authPath, "", "gbx")
}

func buildGrokProcessEnvWithControl(inherited []string, p provider.Provider, configJSON, authPath, controlBaseURL, resumeCmd string) []string {
	return buildGrokProcessEnvWithBuiltinMCP(inherited, p, configJSON, authPath, controlBaseURL, resumeCmd, "", "")
}

func buildGrokProcessEnvWithBuiltinMCP(inherited []string, p provider.Provider, configJSON, authPath, controlBaseURL, resumeCmd, builtinMCPURL, builtinMCPName string) []string {
	suppressed := make(map[string]struct{}, len(reservedEnv)+len(p.Env))
	for key := range reservedEnv {
		suppressed[key] = struct{}{}
	}
	for key := range p.Env {
		suppressed[key] = struct{}{}
	}
	present := make(map[string]struct{}, len(inherited)+len(p.Env))
	env := make([]string, 0, len(inherited)+len(p.Env)+12)
	for _, entry := range inherited {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			env = append(env, entry)
			continue
		}
		if _, drop := suppressedProcessEnvKey(suppressed, key); drop {
			continue
		}
		present[key] = struct{}{}
		env = append(env, entry)
	}
	for key, value := range p.Env {
		if ReservedEnvKey(key) {
			continue
		}
		present[key] = struct{}{}
		env = append(env, key+"="+value)
	}
	if configJSON != "" {
		env = append(env, "GBX_GROK_CONFIG="+configJSON)
	}
	if authPath != "" {
		env = append(env, "GBX_GROK_AUTH_PATH="+authPath)
	}
	if p.Endpoint != "" {
		env = append(env, "GBX_GROK_MODELS_BASE_URL="+p.Endpoint)
		env = append(env, "GBX_GROK_XAI_API_BASE_URL="+p.Endpoint)
		sideDefaults := gbxSideCallDefaults
		if providerHasSummaryHelper(p) {
			sideDefaults = gbxSideCallHelperDefaults
		}
		for _, kv := range sideDefaults {
			if _, set := suppressedProcessEnvKey(present, kv[0]); !set {
				env = append(env, kv[0]+"="+kv[1])
			}
		}
		for _, kv := range gbxMediaToolDefaults {
			if _, set := suppressedProcessEnvKey(present, kv[0]); !set {
				env = append(env, kv[0]+"="+kv[1])
			}
		}
	}
	if p.APIKey != "" {
		env = append(env, "GBX_XAI_API_KEY="+p.APIKey)
	}
	if strings.TrimSpace(controlBaseURL) != "" {
		env = append(env, "GBX_CONTROL_BASE_URL="+strings.TrimSpace(controlBaseURL))
	}
	if provName := strings.TrimSpace(p.Name); provName != "" {
		env = append(env, "GBX_PROVIDER_NAME="+provName)
	}
	if strings.TrimSpace(resumeCmd) != "" {
		env = append(env, "GBX_RESUME_CMD="+strings.TrimSpace(resumeCmd))
	}
	if urlStr := strings.TrimSpace(builtinMCPURL); urlStr != "" && !envSliceKeyTruthy(env, "GBX_NO_COMPUTER_USE") {
		name := strings.TrimSpace(builtinMCPName)
		if name == "" {
			name = defaultBuiltinMCPName
		}
		env = append(env, "GBX_BUILTIN_MCP_URL="+urlStr)
		env = append(env, "GBX_BUILTIN_MCP_NAME="+name)
	}
	return ensureGBXLocaleAndSkillsEnv(env)
}

func envSliceKeyTruthy(env []string, key string) bool {
	val := ""
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if ok && sameEnvKey(k, key) {
			val = v
		}
	}
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// BinaryEnv overrides the Grok Build executable gbx launches.
const BinaryEnv = "GBX_GROK_BIN"

// grokExecutableName is the Grok Build file name on this platform.
func grokExecutableName() string {
	if runtime.GOOS == "windows" {
		return "grok.exe"
	}
	return "grok"
}

// bundledPath is replaceable in tests.
var bundledPath = func() (string, bool) {
	return bundledPathContext(context.Background())
}

func bundledPathContext(ctx context.Context) (string, bool) {
	if !grokbundle.Available() {
		return "", false
	}
	path, err := grokbundle.Path(ctx)
	if err != nil {
		// Fall back to a system Grok Build rather than failing the launch.
		fmt.Fprintf(os.Stderr, "gbx: %v; trying a system Grok Build\n", err)
		return "", false
	}
	return path, true
}

// BundledPath returns the open-source Grok Build pinned by this gbx,
// downloading it the first time its commit is needed. Development builds
// pin none.
func BundledPath() (string, bool) { return bundledPath() }

// noUpdateEnv is forced on every Grok Build process gbx starts. The upstream
// updater checks x.ai and storage.googleapis.com at launch and stages a newer
// closed-source binary under ~/.grok/downloads, replacing the open-source
// build gbx pins; the changelog view fetches from x.ai. gbx owns the Grok
// version, so both stay off whatever the inherited environment says.
var noUpdateEnv = [][2]string{
	{"GBX_GROK_DISABLE_AUTOUPDATER", "1"},
	{"GBX_GROK_CHANGELOG_OFFLINE", "1"},
}

// WithNoUpdateEnv disables Grok Build's self-updater and online changelog
// for any Grok binary gbx launches: the pinned bundle, GBX_GROK_BIN or a
// system install. It also strips legacy unprefixed variants.
func WithNoUpdateEnv(env []string) []string {
	out := make([]string, 0, len(env)+len(noUpdateEnv))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if upper == "GROK_DISABLE_AUTOUPDATER" || upper == "GROK_CHANGELOG_OFFLINE" {
			continue
		}
		forced := false
		for _, kv := range noUpdateEnv {
			if strings.EqualFold(key, kv[0]) {
				forced = true
				break
			}
		}
		if !forced {
			out = append(out, entry)
		}
	}
	for _, kv := range noUpdateEnv {
		out = append(out, kv[0]+"="+kv[1])
	}
	return out
}

// LookPath locates the Grok Build executable: GBX_GROK_BIN, then the
// open-source Grok Build pinned by gbx (downloaded once per commit), then a
// system install.
func LookPath() (string, error) {
	if strings.TrimSpace(os.Getenv(BinaryEnv)) == "" {
		if bundled, ok := BundledPath(); ok {
			return bundled, nil
		}
	}
	return LookSystemPath()
}

// LookPathContext behaves like LookPath while canceling any in-flight pinned
// Grok Build download if ctx is canceled.
func LookPathContext(ctx context.Context) (string, error) {
	if ctx == nil || ctx == context.Background() {
		return LookPath()
	}
	if strings.TrimSpace(os.Getenv(BinaryEnv)) == "" {
		if bundled, ok := bundledPathContext(ctx); ok {
			return bundled, nil
		}
	}
	return LookSystemPath()
}

// LookSystemPath locates Grok Build without the pinned copy: GBX_GROK_BIN,
// then PATH, then ~/.grok/bin. It never downloads.
func LookSystemPath() (string, error) {
	if override := strings.TrimSpace(os.Getenv(BinaryEnv)); override != "" {
		path, err := exec.LookPath(override)
		if err != nil {
			return "", fmt.Errorf("%s=%s: %w", BinaryEnv, override, err)
		}
		return path, nil
	}
	path, err := exec.LookPath("grok")
	if err == nil {
		return path, nil
	}
	if home, homeErr := os.UserHomeDir(); homeErr == nil {
		if local, localErr := exec.LookPath(filepath.Join(home, ".grok", "bin", grokExecutableName())); localErr == nil {
			return local, nil
		}
	}
	return "", err
}

// ScrubServeEnv removes GBX web-server secrets (such as GBX_SERVE_TOKEN) from
// a child environment slice so sandboxed workers and helper subprocesses cannot
// authenticate against a parent gbx serve control API.
func ScrubServeEnv(inherited []string) []string {
	out := make([]string, 0, len(inherited))
	for _, entry := range inherited {
		key, _, ok := strings.Cut(entry, "=")
		if ok && strings.HasPrefix(strings.ToUpper(key), "GBX_SERVE_") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// NativeBrowserEnv builds the process environment for a browser worker running
// on Grok Build's own ~/.grok login.
func NativeBrowserEnv(inherited []string, permissionMode string) []string {
	_ = permissionMode
	env := make([]string, 0, len(inherited)+2)
	for _, entry := range inherited {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			env = append(env, entry)
			continue
		}
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "GBX_SERVE_") {
			continue
		}
		switch upper {
		case "GROK_CONFIG", "GROK_CONFIG_PATH", "GROK_SANDBOX",
			"GBX_GROK_CONFIG", "GBX_GROK_CONFIG_PATH", "GBX_GROK_SANDBOX",
			"GBX_PROVIDER_NAME",
			"GBX_BUILTIN_MCP_URL", "GBX_BUILTIN_MCP_NAME":
			continue
		}
		env = append(env, entry)
	}
	return ensureGBXLocaleAndSkillsEnv(WithNoUpdateEnv(append(env, "GBX_GROK_SANDBOX=workspace")))
}

// PrepareOptions customizes how PrepareWithOptions prepares a Grok Build
// launch (control gateway, optional mounted Streamable HTTP MCP handler,
// profile, resume command, and sandboxed browser mode).
type PrepareOptions struct {
	SessionName    string
	Profile        string
	ResumeCmd      string
	EnableControl  bool
	MCPHandler     http.Handler
	BuiltinMCPName string
	Browser        bool
	CLIArgs        []string
}

// Prepare resolves the provider runtime and creates an isolated Grok launch.
func Prepare(ctx context.Context, grokPath string, p provider.Provider) (*Launch, error) {
	return PrepareWithProfile(ctx, grokPath, p, "")
}

// PrepareWithProfile resolves the provider runtime and creates a Grok launch
// pinned to profile as GBX_GROK_HOME when profile is non-empty.
func PrepareWithProfile(ctx context.Context, grokPath string, p provider.Provider, profile string) (*Launch, error) {
	return PrepareWithOptions(ctx, grokPath, p, PrepareOptions{
		Profile:       profile,
		ResumeCmd:     "gbx",
		EnableControl: true,
	})
}

// PrepareWithOptions resolves the provider runtime and builds an isolated Grok
// launch honoring opts (including optional ControlGateway and /gbx/mcp).
func PrepareWithOptions(ctx context.Context, grokPath string, p provider.Provider, opts PrepareOptions) (*Launch, error) {
	sessionName := strings.TrimSpace(opts.SessionName)
	if sessionName == "" {
		sessionName = newGrokSessionName()
	}
	opts.SessionName = sessionName

	if !opts.Browser {
		sweepStaleSessionFiles()
		if oauthproxy.LogConfigured() {
			oauthproxy.PruneSessionLogs(oauthproxy.DefaultLogMaxAge, oauthproxy.DefaultLogMaxFiles)
			if err := oauthproxy.SetLogLevel(oauthproxy.CurrentLogLevel(), oauthproxy.SessionLogPath(sessionName)); err != nil {
				return nil, fmt.Errorf("open session log: %w", err)
			}
			oauthproxy.LogInfoEvent("session_start", "session", sessionName, "agent", "grokbuild", "provider", p.Name,
				"oauth", p.OAuthProvider, "protocol", provider.ProtocolLabelForProvider(p))
		}
	}
	return prepareWithOptions(ctx, grokPath, p, opts)
}

// PrepareBrowser gives the ACP worker its own Grok profile and keeps the
// surrounding server's log sink. Browser workers start in Ask mode by default.
func PrepareBrowser(ctx context.Context, grokPath string, p provider.Provider, profile string) (*Launch, error) {
	return PrepareBrowserWithMode(ctx, grokPath, p, profile, "ask")
}

// PrepareBrowserWithMode prepares an isolated Grok profile with an explicit permission mode.
func PrepareBrowserWithMode(ctx context.Context, grokPath string, p provider.Provider, profile, permissionMode string) (*Launch, error) {
	_ = permissionMode
	return PrepareWithOptions(ctx, grokPath, p, PrepareOptions{
		Profile:       profile,
		ResumeCmd:     "gbx",
		EnableControl: true,
		Browser:       true,
	})
}

// PrepareBrowserWithSession builds an isolated Grok launch against a caller-owned
// providersession.Session (such as a pooled runtime). Launch.Close removes only
// the per-turn auth file and leaves session open for reuse.
func PrepareBrowserWithSession(grokPath string, session *providersession.Session, profile, permissionMode string) (*Launch, error) {
	_ = permissionMode
	if session == nil {
		return nil, fmt.Errorf("provider session is required")
	}
	return buildLaunchFromSessionWithOptions(grokPath, session.Provider, session, PrepareOptions{
		SessionName: newGrokSessionName(),
		Profile:     profile,
		Browser:     true,
	}, true)
}

func prepareWithOptions(ctx context.Context, grokPath string, p provider.Provider, opts PrepareOptions) (*Launch, error) {
	sessionName := strings.TrimSpace(opts.SessionName)
	if sessionName == "" {
		sessionName = newGrokSessionName()
		opts.SessionName = sessionName
	}
	session, err := providersession.Prepare(ctx, p)
	if err != nil {
		oauthproxy.LogErrorEvent("session_setup_failed", "session", sessionName, "agent", "grokbuild", "provider", p.Name,
			"oauth", p.OAuthProvider, "protocol", provider.ProtocolLabelForProvider(p), "error", err)
		return nil, err
	}
	oauthproxy.LogInfoEvent("provider_ready", "session", sessionName, "agent", "grokbuild", "provider", p.Name,
		"oauth", p.OAuthProvider, "protocol", provider.ProtocolLabelForProvider(p),
		"data_plane", "gbx_proxy", "upstream_errors_visible", true,
		"base", oauthproxy.SafeLogEndpoint(session.Provider.Endpoint))
	return buildLaunchFromSessionWithOptions(grokPath, p, session, opts, false)
}

func buildLaunchFromSessionWithOptions(grokPath string, configured provider.Provider, session *providersession.Session, opts PrepareOptions, borrowed bool) (*Launch, error) {
	resolved := session.Provider.Clone()
	if strings.TrimSpace(resolved.Name) == "" {
		resolved.Name = strings.TrimSpace(configured.Name)
	}
	var runtimeModels []string
	var runtimeNames map[string]string
	var runtimeDetails map[string]protocol.ModelInfo
	catalogAuthoritative := true
	if session.Runtime != nil {
		runtimeModels = session.Runtime.Models()
		runtimeNames = session.Runtime.ModelDisplayNames()
		runtimeDetails = session.Runtime.ModelDetails()
		catalogAuthoritative = !session.Runtime.ModelCatalogIsFallback()
	}
	if provider.IsModelsDevType(resolved.Type) && len(runtimeModels) > 0 {
		// A saved pool can still contain models with a retired wire protocol.
		resolved.Model = strings.Join(runtimeModels, ",")
	}
	defaultModel := ""
	if catalogAuthoritative {
		defaultModel = resolveGrokDefaultModelWithRuntime(resolved, runtimeModels, runtimeNames)
	} else {
		defaultModel = resolveGrokDefaultModel(resolved)
		if defaultModel == "" {
			defaultModel = resolveGrokDefaultModelWithRuntime(resolved, runtimeModels, runtimeNames)
		}
	}
	cliModel, _ := cliModelAndEffortOverrides(opts.CLIArgs)
	effortTargetModel := defaultModel
	if cliModel != "" {
		if resolvedCLI := resolveRequestedModel(cliModel, runtimeModels, runtimeNames); resolvedCLI != "" {
			effortTargetModel = resolvedCLI
		} else {
			effortTargetModel = provider.StripContextSuffix(cliModel)
		}
	}
	emitEffort := defaultModelSupportsReasoningEffort(resolved, effortTargetModel, runtimeModels, runtimeNames, runtimeDetails, catalogAuthoritative)
	overlay := modelOverlayWithEffort(resolved, defaultModel, emitEffort, runtimeModels...)
	env := os.Environ()
	if opts.Browser {
		env, resolved.Env = browserEnvironment(env, resolved.Env, opts.Profile)
	} else if opts.Profile != "" {
		env = WithGrokHome(env, opts.Profile)
	}
	var configJSON string
	if len(overlay) > 0 {
		raw, _ := json.Marshal(overlay) // The overlay contains only JSON primitives and maps.
		configJSON = string(raw)
	}
	// Isolate Grok Build from any cached OIDC session in ~/.grok/auth.json.
	// Without this, Grok prefers its cached grok.com JWT over XAI_API_KEY on
	// inference requests, causing the GBX loopback runtime to reject the JWT
	// with 401 invalid_local_api_key.
	authPath, err := writeSettingsBytes([]byte("{}\n"), opts.SessionName)
	if err != nil {
		if !borrowed {
			session.Close()
		}
		return nil, fmt.Errorf("create grok auth file: %w", err)
	}

	runtimeLogPath, injectRuntimeDebugLog := resolvePairedRuntimeDebugLog(env, resolved.Env, opts.SessionName, opts.Browser)

	var control *ControlGateway
	var controlBaseURL string
	var builtinMCPURL string
	var builtinMCPName string
	if !borrowed && session.Runtime != nil && (opts.EnableControl || opts.MCPHandler != nil) {
		gw, gwErr := StartControlGateway(configured, session, defaultModel, ControlOptions{
			MCPHandler:     opts.MCPHandler,
			BuiltinMCPName: opts.BuiltinMCPName,
			SessionName:    opts.SessionName,
			RuntimeLogPath: runtimeLogPath,
		})
		if gwErr != nil {
			_ = os.Remove(authPath)
			session.Close()
			return nil, fmt.Errorf("start gbx control gateway: %w", gwErr)
		}
		control = gw
		controlBaseURL = gw.ControlBaseURL()
		builtinMCPURL = gw.BuiltinMCPURL()
		builtinMCPName = gw.BuiltinMCPName()
		resolved.Endpoint = gw.Endpoint()
		resolved.APIKey = gw.APIKey()
	}

	childEnv := WithNoUpdateEnv(buildGrokProcessEnvWithBuiltinMCP(env, resolved, configJSON, authPath, controlBaseURL, opts.ResumeCmd, builtinMCPURL, builtinMCPName))
	if injectRuntimeDebugLog && runtimeLogPath != "" {
		childEnv = withEnvEntry(childEnv, "GBX_GROK_DEBUG_LOG", runtimeLogPath)
	}

	return &Launch{
		Path:            grokPath,
		AuthPath:        authPath,
		DefaultModel:    defaultModel,
		RuntimeLogPath:  runtimeLogPath,
		Env:             childEnv,
		Session:         session,
		Control:         control,
		borrowedSession: borrowed,
	}, nil
}

func resolvePairedRuntimeDebugLog(inherited []string, providerEnv map[string]string, sessionName string, browser bool) (path string, inject bool) {
	if browser || oauthproxy.CurrentLogLevel() != oauthproxy.LogLevelDebug {
		return "", false
	}
	explicitDebug := effectiveLaunchEnvValue(inherited, providerEnv, "GBX_GROK_DEBUG_LOG")
	explicitFile := effectiveLaunchEnvValue(inherited, providerEnv, "GBX_GROK_LOG_FILE")
	if explicitDebug != "" || explicitFile != "" {
		if isDebugLogFalseToken(explicitDebug) {
			return "", false
		}
		if explicitDebug != "" && !isDebugLogBoolToken(explicitDebug) {
			return explicitDebug, false
		}
		if explicitFile != "" {
			return explicitFile, false
		}
		return "", false
	}
	paired := oauthproxy.SessionLogPath("runtime-" + strings.TrimSpace(sessionName))
	if strings.TrimSpace(paired) == "" {
		return "", false
	}
	if dir := filepath.Dir(paired); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o700)
	}
	return paired, true
}

func effectiveLaunchEnvValue(inherited []string, providerEnv map[string]string, targetKey string) string {
	val := ""
	for _, entry := range inherited {
		if k, v, ok := strings.Cut(entry, "="); ok && sameEnvKey(k, targetKey) {
			val = strings.TrimSpace(v)
		}
	}
	for k, v := range providerEnv {
		if sameEnvKey(k, targetKey) {
			val = strings.TrimSpace(v)
		}
	}
	return val
}

func isDebugLogFalseToken(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "no", "off":
		return true
	default:
		return false
	}
}

func isDebugLogBoolToken(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "1", "true", "false", "yes", "no", "on", "off":
		return true
	default:
		return false
	}
}

func withEnvEntry(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if k, _, ok := strings.Cut(entry, "="); ok && sameEnvKey(k, key) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, key+"="+value)
}

var allowedBrowserGrokEnv = map[string]struct{}{
	"GBX_GROK_CLAUDE_SKILLS_ENABLED": {},
	"GBX_GROK_CURSOR_SKILLS_ENABLED": {},
	"GBX_GROK_SUBAGENTS":             {},
	"GBX_GROK_SUBAGENTS_MAX_DEPTH":   {},
	"GBX_GROK_MEMORY":                {},
}

func browserEnvironment(inherited []string, overrides map[string]string, profile string) ([]string, map[string]string) {
	keepKey := func(key string) bool {
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "GBX_SERVE_") {
			return false
		}
		// Never forward ambient unprefixed GROK_* vars into sandboxed workers.
		if strings.HasPrefix(upper, "GROK_") {
			return false
		}
		if !strings.HasPrefix(upper, "GBX_GROK_") {
			return true
		}
		if profile == "" && upper == "GBX_GROK_HOME" {
			return true
		}
		_, ok := allowedBrowserGrokEnv[upper]
		return ok
	}
	env := make([]string, 0, len(inherited)+3)
	for _, entry := range inherited {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || keepKey(key) {
			env = append(env, entry)
		}
	}
	filtered := make(map[string]string, len(overrides))
	for key, value := range overrides {
		if keepKey(key) {
			filtered[key] = value
		}
	}
	if profile != "" {
		env = append(env, "GBX_GROK_HOME="+profile)
	}
	hasLangOverride := false
	hasSkillsOverride := false
	for k, v := range filtered {
		if sameEnvKey(k, "GBX_LANG") && strings.TrimSpace(v) != "" {
			hasLangOverride = true
		}
		if sameEnvKey(k, "GBX_SKILLS_DIRS") && strings.TrimSpace(v) != "" {
			hasSkillsOverride = true
		}
	}
	outEnv := WithNoUpdateEnv(append(env, "GBX_GROK_SANDBOX=workspace"))
	if !hasLangOverride || !hasSkillsOverride {
		enriched := ensureGBXLocaleAndSkillsEnv(outEnv)
		// Drop default injection for any key that will be supplied by filtered overrides.
		if hasLangOverride || hasSkillsOverride {
			trimmed := make([]string, 0, len(enriched))
			for _, entry := range enriched {
				k, _, ok := strings.Cut(entry, "=")
				if ok && ((hasLangOverride && sameEnvKey(k, "GBX_LANG") && !slicesContainsKey(outEnv, "GBX_LANG")) ||
					(hasSkillsOverride && sameEnvKey(k, "GBX_SKILLS_DIRS") && !slicesContainsKey(outEnv, "GBX_SKILLS_DIRS"))) {
					continue
				}
				trimmed = append(trimmed, entry)
			}
			enriched = trimmed
		}
		outEnv = enriched
	}
	return outEnv, filtered
}

func slicesContainsKey(env []string, key string) bool {
	for _, entry := range env {
		if k, _, ok := strings.Cut(entry, "="); ok && sameEnvKey(k, key) {
			return true
		}
	}
	return false
}

func shouldSilenceBanner(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if arg == "--json" || arg == "--output-format=json" {
			return true
		}
		if arg == "--output-format" && i+1 < len(args) && args[i+1] == "json" {
			return true
		}
	}
	return false
}

// Run launches the Grok Build CLI with settings derived from p, forwarding extra args.
func Run(grokPath string, p provider.Provider, args []string) error {
	return RunWithProfile(grokPath, p, "", args)
}

// RunWithProfile launches the Grok Build CLI with settings derived from p and
// GBX_GROK_HOME pinned to profile when profile is non-empty.
func RunWithProfile(grokPath string, p provider.Provider, profile string, args []string) error {
	return RunWithProfileAndResume(grokPath, p, profile, "gbx", args)
}

// RunWithProfileAndResume launches the Grok Build CLI with an explicit exit
// resume command prefix (e.g. "gbx" or "gbx --provider foo").
func RunWithProfileAndResume(grokPath string, p provider.Provider, profile, resumeCmd string, args []string) error {
	return RunWithOptions(grokPath, p, PrepareOptions{
		Profile:       profile,
		ResumeCmd:     resumeCmd,
		EnableControl: true,
	}, args)
}

// RunWithOptions launches the Grok Build CLI using PrepareOptions (e.g. with an
// in-process MCPHandler mounted on ControlGateway at /gbx/mcp).
func RunWithOptions(grokPath string, p provider.Provider, opts PrepareOptions, args []string) error {
	sessionName := strings.TrimSpace(opts.SessionName)
	if sessionName == "" {
		sessionName = newGrokSessionName()
		opts.SessionName = sessionName
	}
	opts.EnableControl = true
	if strings.TrimSpace(opts.ResumeCmd) == "" {
		opts.ResumeCmd = "gbx"
	}
	if len(opts.CLIArgs) == 0 && len(args) > 0 {
		opts.CLIArgs = args
	}
	resumeCmd := opts.ResumeCmd

	launch, err := PrepareWithOptions(context.Background(), grokPath, p, opts)
	if err != nil {
		return err
	}
	defer launch.Close()

	quiet := shouldSilenceBanner(args)

	cmd := launch.Command(args...)
	var exitMetaPath string
	if path, merr := CreateExitMetaFile(sessionName); merr == nil {
		exitMetaPath = path
		defer os.Remove(exitMetaPath)
		cmd.Env = WithExitMetaFile(cmd.Env, exitMetaPath)
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	start := time.Now()
	runErr := RunCommand(cmd)

	finalProvider := p.Name
	finalModel := launch.DefaultModel
	finalResumeCmd := resumeCmd
	if launch.Control != nil {
		if activeProv, activeModel, unpersisted := launch.Control.ActiveState(); activeProv != "" {
			finalProvider = activeProv
			if activeModel != "" {
				finalModel = activeModel
			}
			if unpersisted {
				finalResumeCmd = "gbx --provider " + activeProv
			} else if strings.HasPrefix(strings.TrimSpace(resumeCmd), "gbx --provider ") {
				finalResumeCmd = "gbx --provider " + activeProv
			}
		}
	}

	if !quiet {
		exitMeta := ReadExitMetaFile(exitMetaPath)
		resolveModelForProvider := func(providerName, rawID string) string {
			if launch.Control != nil {
				return launch.Control.DisplayModelNameForProvider(providerName, rawID)
			}
			return resolveLaunchDisplayModelName(p, launch.Session, rawID)
		}
		displayModel := resolveExitDisplayModel(exitMeta, finalModel, func(rawID string) string {
			return resolveModelForProvider(finalProvider, rawID)
		})
		runtimeLogPath := ""
		if candidate := strings.TrimSpace(launch.RuntimeLogPath); candidate != "" {
			if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
				runtimeLogPath = candidate
			}
		}
		if summary := FormatExitSummary(ExitSummaryInput{
			Meta:           exitMeta,
			ProviderName:   finalProvider,
			DefaultModel:   displayModel,
			ResumeCmd:      finalResumeCmd,
			LogPath:        oauthproxy.LogFilePath(),
			RuntimeLogPath: runtimeLogPath,
			Duration:       time.Since(start),
		}); summary != "" {
			fmt.Fprint(os.Stderr, summary)
		}
	}

	if oauthproxy.LogEnabled() {
		spec := provider.RuntimeModelSpec(p)
		modelCount := 0
		if spec != "" {
			modelCount = len(strings.Split(spec, ","))
		}
		outcome := "ok"
		if runErr != nil {
			outcome = runErr.Error()
		}
		oauthproxy.LogInfoEvent("session_exit", "agent", "grokbuild", "provider", p.Name, "oauth", p.OAuthProvider,
			"protocol", provider.ProtocolLabelForProvider(p), "base", oauthproxy.SafeLogEndpoint(launch.Session.Provider.Endpoint),
			"model_count", modelCount, "env_override", len(p.Env),
			"outcome", outcome,
			"duration", time.Since(start).Round(time.Millisecond))
	}
	return runErr
}

func suppressedProcessEnvKey(suppressed map[string]struct{}, key string) (string, bool) {
	if _, ok := suppressed[key]; ok {
		return key, true
	}
	for candidate := range suppressed {
		if sameEnvKey(candidate, key) {
			return candidate, true
		}
	}
	return "", false
}

func sameEnvKey(left, right string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(left, right)
	}
	return left == right
}

// RunCommand runs cmd while catching the signals that would
// otherwise kill gbx before its deferred cleanup (settings file, embedded
// runtime) can run, forwarding the ones Grok Build would not receive itself.
func RunCommand(cmd *exec.Cmd) error {
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, launchSignals...)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case sig := <-signals:
				if forwardLaunchSignal(sig) && cmd.Process != nil {
					_ = cmd.Process.Signal(sig)
				}
			case <-done:
				return
			}
		}
	}()
	return cmd.Wait()
}

func writeSettingsBytes(data []byte, session string) (string, error) {

	path := sessionSettingsPath(session)
	// O_EXCL: never reuse or overwrite another session's settings file.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("create settings file: %w", err)
	}

	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return "", fmt.Errorf("write settings file: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return "", fmt.Errorf("close settings file: %w", err)
	}
	return path, nil
}
