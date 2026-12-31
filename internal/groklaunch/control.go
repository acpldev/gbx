package groklaunch

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acpldev/gbx/internal/config"
	"github.com/acpldev/gbx/internal/modelrouting"
	"github.com/acpldev/gbx/internal/modelsdev"
	"github.com/acpldev/gbx/internal/oauthproxy"
	"github.com/acpldev/gbx/internal/protocol"
	"github.com/acpldev/gbx/internal/provider"
	"github.com/acpldev/gbx/internal/providersession"
	"github.com/tidwall/sjson"
)

const (
	controlQuotaCacheTTL       = 45 * time.Second
	controlQuotaTimeout        = 5 * time.Second
	controlSwitchTimeout       = 25 * time.Second
	controlStopTimeout         = 5 * time.Second
	controlMaxBodyBytes        = 64 << 10
	controlMaxQuotaBytes       = 512 << 10
	controlMaxRewriteBodyBytes = 64 << 20
	controlLoopbackHost        = "127.0.0.1"
	controlDefaultKeySize      = 24
	defaultBuiltinMCPName      = "gbx-computer-use"
	defaultCompactThresholdPct = 0.85
)

type controlHTTPError struct {
	status int
	msg    string
}

func (e *controlHTTPError) Error() string { return e.msg }

// UsageProviderInfo describes the currently active provider for /usage and /session-info.
type UsageProviderInfo struct {
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Protocol     string `json:"protocol"`
	Plan         string `json:"plan,omitempty"`
	DefaultModel string `json:"default_model,omitempty"`
}

// QuotaWindow represents one percentage-based usage limit window or credit
// bucket (e.g. 5h window, Weekly limit, Team Plan credits, Add-on Credits).
type QuotaWindow struct {
	Label     string   `json:"label"`
	UsedPct   float64  `json:"used_pct"`
	ResetAt   string   `json:"reset_at,omitempty"`
	Used      *float64 `json:"used,omitempty"`
	Total     *float64 `json:"total,omitempty"`
	Remaining *float64 `json:"remaining,omitempty"`
	Unit      string   `json:"unit,omitempty"`
}

// CreditsInfo represents monetary credit balance / spend cap information.
type CreditsInfo struct {
	BalanceUSD *float64 `json:"balance_usd,omitempty"`
	UsedUSD    *float64 `json:"used_usd,omitempty"`
	CapUSD     *float64 `json:"cap_usd,omitempty"`
	Currency   string   `json:"currency,omitempty"`
}

// SessionModelUsage is one model's cumulative token usage across the session.
type SessionModelUsage struct {
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	Requests         int    `json:"requests"`
}

// SessionUsage summarizes cumulative token usage across all models in this session.
type SessionUsage struct {
	Models                []SessionModelUsage `json:"models"`
	TotalInputTokens      int64               `json:"total_input_tokens"`
	TotalOutputTokens     int64               `json:"total_output_tokens"`
	TotalCacheReadTokens  int64               `json:"total_cache_read_tokens"`
	TotalCacheWriteTokens int64               `json:"total_cache_write_tokens"`
	TotalRequests         int                 `json:"total_requests"`
}

// UsageResponse is served by GET /gbx/v1/usage.
type UsageResponse struct {
	Provider     UsageProviderInfo               `json:"provider"`
	Quotas       []QuotaWindow                   `json:"quotas,omitempty"`
	Credits      *CreditsInfo                    `json:"credits,omitempty"`
	Session      SessionUsage                    `json:"session"`
	ProxyLogPath string                          `json:"proxy_log_path,omitempty"`
	ProxyStatus  *oauthproxy.ProxyStatusSnapshot `json:"proxy_status,omitempty"`
	Error        string                          `json:"error,omitempty"`
}

// HelperRoleBinding describes the effective model bound to one helper role.
type HelperRoleBinding struct {
	Model     string `json:"model,omitempty"`
	ModelName string `json:"model_name,omitempty"`
	Inherited bool   `json:"inherited,omitempty"`
}

// HelperModelResponse is returned by GET / POST /gbx/v1/helper-model.
type HelperModelResponse struct {
	Provider        string                       `json:"provider"`
	HelperModel     string                       `json:"helper_model,omitempty"`
	HelperModelName string                       `json:"helper_model_name,omitempty"`
	Roles           map[string]HelperRoleBinding `json:"roles"`
	Persisted       bool                         `json:"persisted,omitempty"`
}

// SetHelperModelRequest is accepted by POST /gbx/v1/helper-model.
type SetHelperModelRequest struct {
	Role    string `json:"role,omitempty"`
	Model   string `json:"model,omitempty"`
	Clear   bool   `json:"clear,omitempty"`
	Persist bool   `json:"persist,omitempty"`
}

// ProxyStatusResponse is served by GET /gbx/v1/status.
type ProxyStatusResponse struct {
	Provider           string                         `json:"provider"`
	Status             oauthproxy.ProxyStatusSnapshot `json:"status"`
	SuggestedProviders []string                       `json:"suggested_providers,omitempty"`
}

// LogStateResponse is returned by GET / POST /gbx/v1/log.
type LogStateResponse struct {
	Level string `json:"level"`
	Path  string `json:"path,omitempty"`
}

// SetLogLevelRequest is accepted by POST /gbx/v1/log.
type SetLogLevelRequest struct {
	Level string `json:"level"`
}

// ModelOption carries human-facing display names, reasoning-effort metadata,
// context/modality capabilities, and optional provider credit multipliers for
// one selectable model inside a provider (matching /v1/models and /model).
type ModelOption struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	SupportsEffort      bool     `json:"supports_effort,omitempty"`
	EffortLevels        []string `json:"effort_levels,omitempty"`
	DefaultEffort       string   `json:"default_effort,omitempty"`
	RateMultiplier      *float64 `json:"rate_multiplier,omitempty"`
	RateUnit            string   `json:"rate_unit,omitempty"`
	ContextWindow       int      `json:"context_window,omitempty"`
	CompactThresholdPct float64  `json:"compact_threshold_pct,omitempty"`
	InputModalities     []string `json:"input_modalities,omitempty"`
}

// ProviderSummary is a credential-free provider entry served by GET /gbx/v1/providers.
type ProviderSummary struct {
	Name         string        `json:"name"`
	Kind         string        `json:"kind"`
	Protocol     string        `json:"protocol"`
	Plan         string        `json:"plan,omitempty"`
	DefaultModel string        `json:"default_model,omitempty"`
	Models       []string      `json:"models,omitempty"`
	ModelOptions []ModelOption `json:"model_options,omitempty"`
	EffortLevel  string        `json:"effort_level,omitempty"`
	Active       bool          `json:"active"`
}

// ProvidersResponse is served by GET /gbx/v1/providers.
type ProvidersResponse struct {
	Active    string            `json:"active"`
	Providers []ProviderSummary `json:"providers"`
}

// SwitchProviderRequest is accepted by POST /gbx/v1/provider/switch.
type SwitchProviderRequest struct {
	Provider string `json:"provider"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Persist  bool   `json:"persist"`
}

// SwitchProviderResponse is returned by POST /gbx/v1/provider/switch.
type SwitchProviderResponse struct {
	Provider         UsageProviderInfo `json:"provider"`
	DefaultModel     string            `json:"default_model,omitempty"`
	DefaultModelName string            `json:"default_model_name,omitempty"`
	Effort           string            `json:"effort,omitempty"`
	Models           []string          `json:"models,omitempty"`
	ModelOptions     []ModelOption     `json:"model_options,omitempty"`
	Persisted        bool              `json:"persisted"`
}

type discoveredProviderCatalog struct {
	models  []string
	labels  map[string]string
	details map[string]protocol.ModelInfo
}

type cachedQuota struct {
	plan      string
	quotas    []QuotaWindow
	credits   *CreditsInfo
	errMsg    string
	fetchedAt time.Time
}

// ControlGateway wraps a switchable providersession.Session on a single
// 127.0.0.1 loopback listener. It forwards /v1/* inference requests in-process
// to the active runtime, optionally serves built-in Streamable HTTP MCP at
// /gbx/mcp, and serves /gbx/v1/* control endpoints (usage, providers, and live
// provider hot-switching) using one per-session bearer key.
type usageBucketKey struct {
	provider string
	model    string
}

type ControlGateway struct {
	apiKey         string
	baseURL        string
	server         *http.Server
	listener       net.Listener
	mcpHandler     http.Handler
	builtinMCPName string
	sessionName    string

	mu                  sync.RWMutex
	switchMu            sync.Mutex
	session             *providersession.Session
	configured          provider.Provider
	initialProvider     string
	defaultModel        string
	switchedUnpersisted bool
	archivedUsage       map[usageBucketKey]oauthproxy.UsageTotals
	archivedOrder       []usageBucketKey
	seenProviders       map[string]provider.Provider
	quotaCache          map[string]cachedQuota
	discoveredCatalog   map[string]discoveredProviderCatalog
	activeStreams       int
	proxyStatus         oauthproxy.ProxyStatusSnapshot
	lastCacheHitPct     *float64
	sessionCacheHitPct  *float64
	closed              bool
	closeOnce           sync.Once

	// Replaceable in tests.
	loadConfig        func() (*provider.Config, error)
	updateConfig      func(func(*provider.Config) error) error
	prepareSession    func(context.Context, provider.Provider) (*providersession.Session, error)
	fetchRuntimeQuota func(context.Context, *oauthproxy.Runtime) (*oauthproxy.RuntimeQuotaSnapshot, error)
	getLogState       func() (string, string)
	setLogLevel       func(string) (string, string, error)
	httpClient        *http.Client
	logFilePath       func() string
	now               func() time.Time
}

// ControlOptions overrides hooks and optional mounted handlers for ControlGateway.
type ControlOptions struct {
	LoadConfig        func() (*provider.Config, error)
	UpdateConfig      func(func(*provider.Config) error) error
	PrepareSession    func(context.Context, provider.Provider) (*providersession.Session, error)
	FetchRuntimeQuota func(context.Context, *oauthproxy.Runtime) (*oauthproxy.RuntimeQuotaSnapshot, error)
	GetLogState       func() (string, string)
	SetLogLevel       func(string) (string, string, error)
	HTTPClient        *http.Client
	LogFilePath       func() string
	Now               func() time.Time
	MCPHandler        http.Handler
	BuiltinMCPName    string
	SessionName       string
}

// StartControlGateway starts a per-session loopback control gateway wrapping session.
// Ownership of session transfers to the gateway (closed on gateway Close or switch).
func StartControlGateway(configured provider.Provider, session *providersession.Session, defaultModel string, opts ...ControlOptions) (*ControlGateway, error) {
	if session == nil || session.Runtime == nil {
		return nil, errors.New("provider session with runtime is required")
	}
	key, err := randomControlKey()
	if err != nil {
		return nil, fmt.Errorf("generate session control key: %w", err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(controlLoopbackHost, "0"))
	if err != nil {
		return nil, fmt.Errorf("listen loopback control gateway: %w", err)
	}
	var opt ControlOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	if opt.LoadConfig == nil {
		opt.LoadConfig = config.Load
	}
	if opt.UpdateConfig == nil {
		opt.UpdateConfig = config.Update
	}
	if opt.PrepareSession == nil {
		opt.PrepareSession = providersession.Prepare
	}
	if opt.FetchRuntimeQuota == nil {
		opt.FetchRuntimeQuota = func(ctx context.Context, rt *oauthproxy.Runtime) (*oauthproxy.RuntimeQuotaSnapshot, error) {
			return rt.QuotaSnapshot(ctx)
		}
	}
	if opt.HTTPClient == nil {
		opt.HTTPClient = &http.Client{Timeout: controlQuotaTimeout}
	}
	if opt.LogFilePath == nil {
		opt.LogFilePath = oauthproxy.LogFilePath
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	builtinMCPName := strings.TrimSpace(opt.BuiltinMCPName)
	if builtinMCPName == "" {
		builtinMCPName = defaultBuiltinMCPName
	}
	sessionName := strings.TrimSpace(opt.SessionName)
	if sessionName == "" {
		sessionName = newGrokSessionName()
	}

	gw := &ControlGateway{
		apiKey:            key,
		baseURL:           "http://" + listener.Addr().String(),
		listener:          listener,
		mcpHandler:        opt.MCPHandler,
		builtinMCPName:    builtinMCPName,
		sessionName:       sessionName,
		session:           session,
		configured:        configured.Clone(),
		initialProvider:   configured.Name,
		defaultModel:      strings.TrimSpace(defaultModel),
		archivedUsage:     make(map[usageBucketKey]oauthproxy.UsageTotals),
		seenProviders:     map[string]provider.Provider{configured.Name: configured.Clone()},
		quotaCache:        make(map[string]cachedQuota),
		discoveredCatalog: map[string]discoveredProviderCatalog{configured.Name: snapshotRuntimeCatalog(session.Runtime)},
		proxyStatus:       oauthproxy.ProxyStatusSnapshot{State: oauthproxy.ProxyStateIdle},
		loadConfig:        opt.LoadConfig,
		updateConfig:      opt.UpdateConfig,
		prepareSession:    opt.PrepareSession,
		fetchRuntimeQuota: opt.FetchRuntimeQuota,
		getLogState:       opt.GetLogState,
		setLogLevel:       opt.SetLogLevel,
		httpClient:        opt.HTTPClient,
		logFilePath:       opt.LogFilePath,
		now:               opt.Now,
	}
	if gw.getLogState == nil {
		gw.getLogState = defaultControlGetLogState
	}
	if gw.setLogLevel == nil {
		gw.setLogLevel = gw.defaultControlSetLogLevel
	}
	gw.server = &http.Server{
		Handler:           gw,
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() {
		_ = gw.server.Serve(listener)
	}()
	return gw, nil
}

// Endpoint returns the inference API base URL (http://127.0.0.1:<port>/v1).
func (g *ControlGateway) Endpoint() string {
	if g == nil {
		return ""
	}
	return g.baseURL + "/v1"
}

// ControlBaseURL returns the control API base URL (http://127.0.0.1:<port>/gbx/v1).
func (g *ControlGateway) ControlBaseURL() string {
	if g == nil {
		return ""
	}
	return g.baseURL + "/gbx/v1"
}

// APIKey returns the per-session bearer key accepted by inference, control, and
// built-in MCP routes.
func (g *ControlGateway) APIKey() string {
	if g == nil {
		return ""
	}
	return g.apiKey
}

// BuiltinMCPURL returns the Streamable HTTP URL (http://127.0.0.1:<port>/gbx/mcp)
// when an in-process MCP handler is mounted on this gateway, or "" otherwise.
func (g *ControlGateway) BuiltinMCPURL() string {
	if g == nil || g.mcpHandler == nil {
		return ""
	}
	return g.baseURL + "/gbx/mcp"
}

// BuiltinMCPName returns the configured built-in MCP server name (default
// "gbx-computer-use").
func (g *ControlGateway) BuiltinMCPName() string {
	if g == nil {
		return ""
	}
	if strings.TrimSpace(g.builtinMCPName) == "" {
		return defaultBuiltinMCPName
	}
	return g.builtinMCPName
}

// DisplayModelName resolves an opaque model wire ID (such as "dfmodel") to its
// wrapped human-facing display name (such as "DeepSeek-V4-Flash") using active
// runtime display names, discovered catalogs, and static provider metadata.
// Returns trimmed rawID unchanged when no distinct display name is known.
func (g *ControlGateway) DisplayModelName(rawID string) string {
	return g.displayModelName(rawID, "", true)
}

// DisplayModelNameForProvider resolves rawID using the specific provider's
// live/discovered catalog and static metadata so hot-switched sessions never
// cross-contaminate display names between providers.
func (g *ControlGateway) DisplayModelNameForProvider(providerName, rawID string) string {
	prov := strings.TrimSpace(providerName)
	if prov == "" {
		return g.displayModelName(rawID, "", true)
	}
	return g.displayModelName(rawID, prov, false)
}

func (g *ControlGateway) displayModelName(rawID, providerName string, fallbackOtherProviders bool) string {
	raw := strings.TrimSpace(rawID)
	if raw == "" {
		return ""
	}
	if g == nil {
		return raw
	}

	g.mu.RLock()
	activeName := g.configured.Name
	targetName := strings.TrimSpace(providerName)
	if targetName == "" {
		targetName = activeName
	}
	configured, hasConfigured := g.seenProviders[targetName]
	if hasConfigured {
		configured = configured.Clone()
	} else if targetName == activeName {
		configured = g.configured.Clone()
		hasConfigured = true
	}
	activeSession := g.session
	discovered := make(map[string]discoveredProviderCatalog, len(g.discoveredCatalog))
	for k, v := range g.discoveredCatalog {
		discovered[k] = v
	}
	g.mu.RUnlock()

	if targetName == activeName && activeSession != nil && activeSession.Runtime != nil {
		live := snapshotRuntimeCatalog(activeSession.Runtime)
		if name := lookupCatalogDisplayName(raw, live.labels, live.details); name != "" {
			return name
		}
	}
	if targetCat, ok := discovered[targetName]; ok {
		if name := lookupCatalogDisplayName(raw, targetCat.labels, targetCat.details); name != "" {
			return name
		}
	}
	if hasConfigured {
		if len(configured.ModelLabels) > 0 {
			if name := lookupCatalogDisplayName(raw, configured.ModelLabels, nil); name != "" {
				return name
			}
		}
		if _, staticLabels, staticDetails, _ := oauthproxy.StaticProviderModelDetails(configured); len(staticLabels) > 0 || len(staticDetails) > 0 {
			if name := lookupCatalogDisplayName(raw, staticLabels, staticDetails); name != "" {
				return name
			}
		}
	}
	if fallbackOtherProviders {
		otherNames := make([]string, 0, len(discovered))
		for k := range discovered {
			if k != targetName {
				otherNames = append(otherNames, k)
			}
		}
		sort.Strings(otherNames)
		for _, k := range otherNames {
			if name := lookupCatalogDisplayName(raw, discovered[k].labels, discovered[k].details); name != "" {
				return name
			}
		}
	}
	return raw
}

// ActiveState returns the currently active provider name, default model, and
// whether the session hot-switched to a different provider without persisting.
func (g *ControlGateway) ActiveState() (providerName, defaultModel string, switchedUnpersisted bool) {
	if g == nil {
		return "", "", false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.configured.Name, g.defaultModel, g.switchedUnpersisted
}

// Close shuts down the loopback gateway and stops the active provider session.
func (g *ControlGateway) Close() {
	if g == nil {
		return
	}
	g.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), controlStopTimeout)
		defer cancel()
		_ = g.server.Shutdown(ctx)

		g.mu.Lock()
		g.closed = true
		active := g.session
		g.mergeSessionUsageLocked(g.configured.Name, active)
		g.session = nil
		g.mu.Unlock()

		if active != nil {
			active.Close()
		}
	})
}

// ProviderUsageSnapshot returns cumulative per-(provider, model) token totals
// across the entire session, including any providers hot-switched out earlier.
func (g *ControlGateway) ProviderUsageSnapshot() []ExitUsageEntry {
	if g == nil {
		return nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()

	combined := make(map[usageBucketKey]oauthproxy.UsageTotals, len(g.archivedUsage)+4)
	order := make([]usageBucketKey, 0, len(g.archivedOrder)+4)
	add := func(key usageBucketKey, t oauthproxy.UsageTotals) {
		if _, exists := combined[key]; !exists {
			order = append(order, key)
		}
		cur := combined[key]
		cur.InputTokens += t.InputTokens
		cur.OutputTokens += t.OutputTokens
		cur.CacheReadTokens += t.CacheReadTokens
		cur.CacheWriteTokens += t.CacheWriteTokens
		cur.Requests += t.Requests
		combined[key] = cur
	}
	for _, key := range g.archivedOrder {
		add(key, g.archivedUsage[key])
	}
	if g.session != nil && g.session.Runtime != nil {
		provName := strings.TrimSpace(g.configured.Name)
		if live, ok := g.session.Runtime.Usage().Snapshot(); ok {
			for _, entry := range live {
				add(usageBucketKey{provider: provName, model: entry.Model}, entry.UsageTotals)
			}
		}
	}
	if len(order) == 0 {
		return nil
	}
	out := make([]ExitUsageEntry, 0, len(order))
	for _, key := range order {
		out = append(out, ExitUsageEntry{
			Provider: key.provider,
			UsageModelTotals: oauthproxy.UsageModelTotals{
				Model:       key.model,
				UsageTotals: combined[key],
			},
		})
	}
	return out
}

// UsageSnapshot returns cumulative per-model token totals across the entire
// session, including any providers that were hot-switched out earlier.
func (g *ControlGateway) UsageSnapshot() []oauthproxy.UsageModelTotals {
	entries := g.ProviderUsageSnapshot()
	if len(entries) == 0 {
		return nil
	}
	combined := make(map[string]oauthproxy.UsageTotals, len(entries))
	order := make([]string, 0, len(entries))
	for _, entry := range entries {
		if _, exists := combined[entry.Model]; !exists {
			order = append(order, entry.Model)
		}
		cur := combined[entry.Model]
		cur.InputTokens += entry.InputTokens
		cur.OutputTokens += entry.OutputTokens
		cur.CacheReadTokens += entry.CacheReadTokens
		cur.CacheWriteTokens += entry.CacheWriteTokens
		cur.Requests += entry.Requests
		combined[entry.Model] = cur
	}
	out := make([]oauthproxy.UsageModelTotals, 0, len(order))
	for _, model := range order {
		out = append(out, oauthproxy.UsageModelTotals{Model: model, UsageTotals: combined[model]})
	}
	return out
}

func (g *ControlGateway) mergeSessionUsageLocked(providerName string, s *providersession.Session) {
	if s == nil || s.Runtime == nil {
		return
	}
	snap, ok := s.Runtime.Usage().Snapshot()
	if !ok {
		return
	}
	provName := strings.TrimSpace(providerName)
	for _, entry := range snap {
		key := usageBucketKey{provider: provName, model: entry.Model}
		if _, exists := g.archivedUsage[key]; !exists {
			g.archivedOrder = append(g.archivedOrder, key)
		}
		cur := g.archivedUsage[key]
		cur.InputTokens += entry.InputTokens
		cur.OutputTokens += entry.OutputTokens
		cur.CacheReadTokens += entry.CacheReadTokens
		cur.CacheWriteTokens += entry.CacheWriteTokens
		cur.Requests += entry.Requests
		g.archivedUsage[key] = cur
	}
}

func (g *ControlGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
		return
	}
	if !g.authorize(r) {
		writeControlJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_local_api_key"})
		return
	}
	switch r.URL.Path {
	case "/gbx/mcp":
		if g.mcpHandler == nil {
			writeControlJSON(w, http.StatusNotFound, map[string]string{"error": "builtin mcp not configured"})
			return
		}
		g.mcpHandler.ServeHTTP(w, r)
	case "/gbx/v1/usage":
		if r.Method != http.MethodGet {
			writeControlJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		g.handleUsage(w, r)
	case "/gbx/v1/providers":
		if r.Method != http.MethodGet {
			writeControlJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		g.handleProviders(w, r)
	case "/gbx/v1/provider/switch":
		if r.Method != http.MethodPost {
			writeControlJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		g.handleSwitchProvider(w, r)
	case "/gbx/v1/helper-model":
		switch r.Method {
		case http.MethodGet:
			writeControlJSON(w, http.StatusOK, g.HelperModels())
		case http.MethodPost:
			g.handleSetHelperModel(w, r)
		default:
			writeControlJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		}
	case "/gbx/v1/status":
		if r.Method != http.MethodGet {
			writeControlJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		writeControlJSON(w, http.StatusOK, g.Status(r.Context()))
	case "/gbx/v1/log":
		switch r.Method {
		case http.MethodGet:
			writeControlJSON(w, http.StatusOK, g.LogState())
		case http.MethodPost:
			g.handleSetLogLevel(w, r)
		default:
			writeControlJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		}
	default:
		g.handleProxy(w, r)
	}
}

func (g *ControlGateway) authorize(r *http.Request) bool {
	if g.apiKey == "" {
		return false
	}
	candidates := []string{
		strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")),
		strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "bearer ")),
		strings.TrimSpace(r.Header.Get("x-api-key")),
	}
	want := []byte(g.apiKey)
	for _, cand := range candidates {
		if len(cand) == len(want) && subtle.ConstantTimeCompare([]byte(cand), want) == 1 {
			return true
		}
	}
	return false
}

func (g *ControlGateway) handleProxy(w http.ResponseWriter, r *http.Request) {
	g.mu.RLock()
	active := g.session
	providerName := g.configured.Name
	g.mu.RUnlock()

	if active == nil || active.Runtime == nil || active.Runtime.Handler() == nil {
		writeControlJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no active provider runtime"})
		return
	}

	role := strings.ToLower(strings.TrimSpace(r.Header.Get("x-gbx-role")))
	if oauthproxy.LogEnabled() {
		sessionID := strings.TrimSpace(r.Header.Get("x-grok-session-id"))
		reqID := strings.TrimSpace(r.Header.Get("x-grok-req-id"))
		if sessionID != "" || reqID != "" || role != "" {
			oauthproxy.LogDebugEvent("runtime_request",
				"provider", providerName,
				"method", r.Method,
				"path", r.URL.Path,
				"role", role,
				"grok_session_id", sessionID,
				"grok_req_id", reqID)
		}
	}

	forwarded := r.Clone(r.Context())
	forwarded.Header = r.Header.Clone()
	forwarded.Header.Set("Authorization", "Bearer "+active.Runtime.APIKey())
	if forwarded.Header.Get("x-api-key") != "" {
		forwarded.Header.Set("x-api-key", active.Runtime.APIKey())
	}

	isInference := isControlInferenceRequest(r)
	if isInference && r.Body != nil {
		if targetModel := g.targetHelperModelForRole(role); targetModel != "" {
			if body, contentLen, ok := rewriteJSONTopLevelModel(r.Body, targetModel); ok {
				forwarded.Body = body
				forwarded.ContentLength = contentLen
				forwarded.Header.Del("Content-Length")
				if contentLen >= 0 {
					if seeker, ok := body.(interface{ Bytes() []byte }); ok {
						raw := seeker.Bytes()
						forwarded.GetBody = func() (io.ReadCloser, error) {
							return io.NopCloser(bytes.NewReader(raw)), nil
						}
					}
				}
			}
		}
	}

	if !isInference {
		active.Runtime.Handler().ServeHTTP(w, forwarded)
		return
	}

	beforeIn, beforeCacheRead := sumUsageInputAndCache(g.UsageSnapshot())
	beforeRetries := active.Runtime.RetryCount()
	g.beginInferenceStatus(active.Runtime)

	rw := &statusCapturingResponseWriter{
		ResponseWriter: w,
		onBeforeHeader: func(code int, hdr http.Header) {
			if retryDelta := active.Runtime.RetryCount() - beforeRetries; retryDelta > 0 {
				hdr.Set("X-GBX-Retry-Count", strconv.FormatInt(retryDelta, 10))
			}
			if code >= 200 && code < 300 {
				curIn, curCacheRead := sumUsageInputAndCache(g.UsageSnapshot())
				if pct, ok := computeCacheHitPct(curIn-beforeIn, curCacheRead-beforeCacheRead); ok && pct > 0 {
					hdr.Set("X-GBX-Cache-Hit-Pct", formatCacheHitPctHeader(pct))
				}
			}
		},
	}

	active.Runtime.Handler().ServeHTTP(rw, forwarded)

	statusCode := rw.statusCode()
	afterIn, afterCacheRead := sumUsageInputAndCache(g.UsageSnapshot())
	g.finishInferenceStatus(active.Runtime, statusCode, rw.Header().Get("Retry-After"), rw.errBody.String(), beforeIn, beforeCacheRead, afterIn, afterCacheRead)
}

func isControlInferenceRequest(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost {
		return false
	}
	p := strings.TrimSpace(r.URL.Path)
	return strings.HasPrefix(p, "/v1/responses") ||
		strings.HasPrefix(p, "/v1/chat/completions") ||
		p == "/responses" ||
		p == "/responses/compact" ||
		p == "/chat/completions"
}

type bufferedReadCloser struct {
	*bytes.Reader
	raw []byte
}

func (b *bufferedReadCloser) Close() error  { return nil }
func (b *bufferedReadCloser) Bytes() []byte { return b.raw }

type multiReadCloser struct {
	io.Reader
	closer io.Closer
}

func (m *multiReadCloser) Close() error {
	if m.closer == nil {
		return nil
	}
	return m.closer.Close()
}

func rewriteJSONTopLevelModel(body io.ReadCloser, targetModel string) (io.ReadCloser, int64, bool) {
	if body == nil || strings.TrimSpace(targetModel) == "" {
		return nil, 0, false
	}
	raw, err := io.ReadAll(io.LimitReader(body, controlMaxRewriteBodyBytes+1))
	if int64(len(raw)) > controlMaxRewriteBodyBytes {
		// Body exceeds rewrite limit: preserve the entire original stream without truncation.
		return &multiReadCloser{
			Reader: io.MultiReader(bytes.NewReader(raw), body),
			closer: body,
		}, -1, true
	}
	_ = body.Close()
	if err != nil {
		if len(raw) == 0 {
			return nil, 0, false
		}
		return &bufferedReadCloser{Reader: bytes.NewReader(raw), raw: raw}, int64(len(raw)), true
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return &bufferedReadCloser{Reader: bytes.NewReader(raw), raw: raw}, int64(len(raw)), true
	}
	updated, err := sjson.SetBytes(raw, "model", targetModel)
	if err != nil {
		return &bufferedReadCloser{Reader: bytes.NewReader(raw), raw: raw}, int64(len(raw)), true
	}
	return &bufferedReadCloser{Reader: bytes.NewReader(updated), raw: updated}, int64(len(updated)), true
}

type statusCapturingResponseWriter struct {
	http.ResponseWriter
	wroteHeader    bool
	status         int
	errBody        bytes.Buffer
	onBeforeHeader func(code int, hdr http.Header)
}

func (w *statusCapturingResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.status = code
	if w.onBeforeHeader != nil {
		w.onBeforeHeader(code, w.ResponseWriter.Header())
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCapturingResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.status >= 400 && w.errBody.Len() < 2048 {
		remain := 2048 - w.errBody.Len()
		if len(p) > remain {
			w.errBody.Write(p[:remain])
		} else {
			w.errBody.Write(p)
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusCapturingResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusCapturingResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *statusCapturingResponseWriter) statusCode() int {
	if !w.wroteHeader {
		return http.StatusOK
	}
	return w.status
}

func sumUsageInputAndCache(totals []oauthproxy.UsageModelTotals) (input int64, cacheRead int64) {
	for _, t := range totals {
		input += t.InputTokens
		cacheRead += t.CacheReadTokens
	}
	return input, cacheRead
}

func computeCacheHitPct(input, cacheRead int64) (float64, bool) {
	if input < 0 {
		input = 0
	}
	if cacheRead <= 0 {
		return 0, false
	}
	denom := input + cacheRead
	if denom <= 0 {
		return 0, false
	}
	pct := (float64(cacheRead) / float64(denom)) * 100.0
	if math.IsNaN(pct) || math.IsInf(pct, 0) || pct <= 0 {
		return 0, false
	}
	if pct > 100 {
		pct = 100
	}
	return math.Round(pct*10) / 10, true
}

func formatCacheHitPctHeader(pct float64) string {
	return strconv.FormatFloat(pct, 'f', 1, 64)
}

func (g *ControlGateway) beginInferenceStatus(rt *oauthproxy.Runtime) {
	nowStr := g.now().UTC().Format(time.RFC3339)
	streaming := oauthproxy.ProxyStatusSnapshot{
		State:     oauthproxy.ProxyStateStreaming,
		UpdatedAt: nowStr,
	}
	if rt != nil {
		rt.SetProxyStatus(streaming)
	}
	g.mu.Lock()
	g.activeStreams++
	g.proxyStatus = streaming
	g.mu.Unlock()
}

func (g *ControlGateway) finishInferenceStatus(rt *oauthproxy.Runtime, statusCode int, retryAfterHeader, errBody string, beforeIn, beforeCacheRead, afterIn, afterCacheRead int64) {
	nowStr := g.now().UTC().Format(time.RFC3339)

	lastPct, hasLast := computeCacheHitPct(afterIn-beforeIn, afterCacheRead-beforeCacheRead)
	sessPct, hasSess := computeCacheHitPct(afterIn, afterCacheRead)

	var next oauthproxy.ProxyStatusSnapshot
	if statusCode >= 200 && statusCode < 300 {
		next = oauthproxy.ProxyStatusSnapshot{
			State:     oauthproxy.ProxyStateIdle,
			UpdatedAt: nowStr,
		}
	} else {
		next = classifyControlErrorStatus(statusCode, retryAfterHeader, errBody, nowStr)
	}

	g.mu.Lock()
	if g.activeStreams > 0 {
		g.activeStreams--
	}
	if hasLast {
		v := lastPct
		g.lastCacheHitPct = &v
	}
	if hasSess {
		v := sessPct
		g.sessionCacheHitPct = &v
	}
	if next.State == oauthproxy.ProxyStateIdle && g.activeStreams > 0 {
		next.State = oauthproxy.ProxyStateStreaming
	}
	if g.lastCacheHitPct != nil {
		v := *g.lastCacheHitPct
		next.LastCacheHitPct = &v
	}
	if g.sessionCacheHitPct != nil {
		v := *g.sessionCacheHitPct
		next.SessionCacheHitPct = &v
	}
	g.proxyStatus = next.Clone()
	g.mu.Unlock()

	if rt != nil {
		rt.SetProxyStatus(next)
	}
}

func classifyControlErrorStatus(statusCode int, retryAfterHeader, errBody, updatedAt string) oauthproxy.ProxyStatusSnapshot {
	lowerBody := strings.ToLower(errBody)
	retrySec := parseRetryAfterSeconds(retryAfterHeader)
	isQuota := strings.Contains(lowerBody, "insufficient_quota") ||
		strings.Contains(lowerBody, "quota_exceeded") ||
		strings.Contains(lowerBody, "usage_limit") ||
		strings.Contains(lowerBody, "monthly_request_count") ||
		strings.Contains(lowerBody, "out of credits") ||
		strings.Contains(lowerBody, "billing") ||
		(strings.Contains(lowerBody, "quota") && !strings.Contains(lowerBody, "rate_limit"))

	switch {
	case statusCode == http.StatusUnauthorized:
		return oauthproxy.ProxyStatusSnapshot{
			State:         oauthproxy.ProxyStateAuthExpired,
			StatusCode:    statusCode,
			Message:       "Authentication expired (HTTP 401)",
			LastErrorKind: oauthproxy.ProxyErrorAuthExpired,
			UpdatedAt:     updatedAt,
		}
	case statusCode == http.StatusTooManyRequests && isQuota, statusCode == http.StatusForbidden && isQuota:
		return oauthproxy.ProxyStatusSnapshot{
			State:         oauthproxy.ProxyStateQuotaExceeded,
			StatusCode:    statusCode,
			RetryAfterSec: retrySec,
			Message:       fmt.Sprintf("Quota exceeded (HTTP %d)", statusCode),
			LastErrorKind: oauthproxy.ProxyErrorQuotaExceeded,
			UpdatedAt:     updatedAt,
		}
	case statusCode == http.StatusTooManyRequests:
		return oauthproxy.ProxyStatusSnapshot{
			State:         oauthproxy.ProxyStateRateLimited,
			StatusCode:    statusCode,
			RetryAfterSec: retrySec,
			Message:       "Rate limited (HTTP 429)",
			LastErrorKind: oauthproxy.ProxyErrorRateLimit,
			UpdatedAt:     updatedAt,
		}
	default:
		return oauthproxy.ProxyStatusSnapshot{
			State:         oauthproxy.ProxyStateUpstreamError,
			StatusCode:    statusCode,
			RetryAfterSec: retrySec,
			Message:       fmt.Sprintf("Upstream error (HTTP %d)", statusCode),
			LastErrorKind: oauthproxy.ProxyErrorUpstream,
			UpdatedAt:     updatedAt,
		}
	}
}

func parseRetryAfterSeconds(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		return n
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 {
		return int(math.Ceil(f))
	}
	if when, err := http.ParseTime(raw); err == nil {
		if d := time.Until(when); d > 0 {
			return int(math.Ceil(d.Seconds()))
		}
	}
	return 0
}

// Usage returns provider plan/quota info, wrapped display model names,
// cumulative session token usage, and proxy log path. Shared in-process by
// GET /gbx/v1/usage and gbx serve.
func (g *ControlGateway) Usage(ctx context.Context, refresh bool) UsageResponse {
	if g == nil {
		return UsageResponse{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	g.mu.RLock()
	configured := g.configured.Clone()
	active := g.session
	defaultModel := g.defaultModel
	g.mu.RUnlock()

	quota := g.resolveQuota(ctx, configured, active, refresh)

	totals := resolveProviderUsageDisplayNames(g.ProviderUsageSnapshot(), g.DisplayModelNameForProvider)
	sessionUsage := buildSessionUsage(totals)

	plan := quota.plan
	if plan == "" && configured.Usage != nil {
		plan = strings.TrimSpace(configured.Usage.Plan)
	}

	statusCopy := g.currentProxyStatusSnapshot()
	return UsageResponse{
		Provider: UsageProviderInfo{
			Name:         configured.Name,
			Kind:         providerKindLabel(configured),
			Protocol:     provider.ProtocolLabelForProvider(configured),
			Plan:         plan,
			DefaultModel: g.DisplayModelName(defaultModel),
		},
		Quotas:       quota.quotas,
		Credits:      quota.credits,
		Session:      sessionUsage,
		ProxyLogPath: g.logFilePath(),
		ProxyStatus:  &statusCopy,
		Error:        quota.errMsg,
	}
}

// Status returns live proxy transport status (retries, account switching,
// cache hit rate, error kind) plus alternative configured providers when an
// error occurred. Shared in-process by GET /gbx/v1/status and gbx serve.
func (g *ControlGateway) Status(_ context.Context) ProxyStatusResponse {
	if g == nil {
		return ProxyStatusResponse{Status: oauthproxy.ProxyStatusSnapshot{State: oauthproxy.ProxyStateIdle}}
	}
	g.mu.RLock()
	activeName := g.configured.Name
	g.mu.RUnlock()

	snap := g.currentProxyStatusSnapshot()
	var suggested []string
	if snap.LastErrorKind != "" {
		if cfg, err := g.loadConfig(); err == nil && cfg != nil {
			names := make([]string, 0, len(cfg.Providers))
			for name, p := range cfg.Providers {
				if name == activeName {
					continue
				}
				p.Name = name
				if provider.ValidateRuntime(p) != nil {
					continue
				}
				names = append(names, name)
			}
			sort.Strings(names)
			suggested = names
		}
	}
	return ProxyStatusResponse{
		Provider:           activeName,
		Status:             snap,
		SuggestedProviders: suggested,
	}
}

func (g *ControlGateway) currentProxyStatusSnapshot() oauthproxy.ProxyStatusSnapshot {
	if g == nil {
		return oauthproxy.ProxyStatusSnapshot{State: oauthproxy.ProxyStateIdle}
	}
	g.mu.RLock()
	active := g.session
	activeStreams := g.activeStreams
	snap := g.proxyStatus.Clone()
	lastPct := g.lastCacheHitPct
	sessPct := g.sessionCacheHitPct
	g.mu.RUnlock()

	// Prefer live runtime retrying / switching_account transitions while a request is in flight.
	if active != nil && active.Runtime != nil {
		rtSnap := active.Runtime.ProxyStatus()
		switch rtSnap.State {
		case oauthproxy.ProxyStateRetrying, oauthproxy.ProxyStateSwitchingAccount:
			snap = rtSnap
		default:
			if activeStreams > 0 && snap.State == oauthproxy.ProxyStateIdle {
				snap.State = oauthproxy.ProxyStateStreaming
			}
			if snap.LastErrorKind == "" && rtSnap.LastErrorKind != "" {
				snap = rtSnap
			}
		}
	}

	if snap.LastCacheHitPct == nil && lastPct != nil {
		v := *lastPct
		snap.LastCacheHitPct = &v
	}
	if snap.SessionCacheHitPct == nil {
		if sessPct != nil {
			v := *sessPct
			snap.SessionCacheHitPct = &v
		} else {
			in, cacheRead := sumUsageInputAndCache(g.UsageSnapshot())
			if pct, ok := computeCacheHitPct(in, cacheRead); ok {
				snap.SessionCacheHitPct = &pct
			}
		}
	}
	if snap.State == "" {
		snap.State = oauthproxy.ProxyStateIdle
	}
	return snap
}

// HelperModels returns the active provider's global helper model and effective
// per-role bindings ("summary", "compact", "classifier", "subagent").
func (g *ControlGateway) HelperModels() HelperModelResponse {
	if g == nil {
		return HelperModelResponse{Roles: emptyHelperRoleMap()}
	}
	g.mu.RLock()
	configured := g.configured.Clone()
	g.mu.RUnlock()

	return g.buildHelperModelResponse(configured, false)
}

func (g *ControlGateway) buildHelperModelResponse(configured provider.Provider, persisted bool) HelperModelResponse {
	globalWire := strings.TrimSpace(provider.NormalizeModelID(configured.HelperModel))
	globalName := ""
	if globalWire != "" {
		globalName = g.DisplayModelName(globalWire)
	}
	normalized := provider.NormalizeHelperModels(configured.HelperModels)
	roles := make(map[string]HelperRoleBinding, len(provider.AllowedHelperRoles()))
	for _, role := range provider.AllowedHelperRoles() {
		if explicit := strings.TrimSpace(normalized[role]); explicit != "" {
			roles[role] = HelperRoleBinding{
				Model:     explicit,
				ModelName: g.DisplayModelName(explicit),
				Inherited: false,
			}
			continue
		}
		if role != provider.HelperRoleSubagent && globalWire != "" {
			roles[role] = HelperRoleBinding{
				Model:     globalWire,
				ModelName: globalName,
				Inherited: true,
			}
			continue
		}
		roles[role] = HelperRoleBinding{}
	}
	return HelperModelResponse{
		Provider:        configured.Name,
		HelperModel:     globalWire,
		HelperModelName: globalName,
		Roles:           roles,
		Persisted:       persisted,
	}
}

func emptyHelperRoleMap() map[string]HelperRoleBinding {
	roles := make(map[string]HelperRoleBinding, len(provider.AllowedHelperRoles()))
	for _, role := range provider.AllowedHelperRoles() {
		roles[role] = HelperRoleBinding{}
	}
	return roles
}

// SetHelperModel updates or clears the active provider's global helper model or
// a specific role override ("summary", "compact", "classifier", "subagent"),
// optionally persisting the change through config.Update.
func (g *ControlGateway) SetHelperModel(_ context.Context, req SetHelperModelRequest) (*HelperModelResponse, error) {
	if g == nil {
		return nil, &controlHTTPError{status: http.StatusServiceUnavailable, msg: "control gateway is nil"}
	}
	rawRole := strings.TrimSpace(req.Role)
	role := ""
	if rawRole != "" {
		normalizedRole, ok := provider.NormalizeHelperRole(rawRole)
		if !ok {
			return nil, &controlHTTPError{
				status: http.StatusBadRequest,
				msg:    fmt.Sprintf("unsupported helper role %q (allowed: summary, compact, classifier, subagent)", rawRole),
			}
		}
		role = normalizedRole
	}

	resolvedModel := ""
	if !req.Clear {
		requested := strings.TrimSpace(req.Model)
		if requested == "" {
			return nil, &controlHTTPError{status: http.StatusBadRequest, msg: "model is required unless clear is true"}
		}
		resolvedModel = g.resolveActiveWireModel(requested)
	}

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil, &controlHTTPError{status: http.StatusServiceUnavailable, msg: "gateway closed"}
	}
	targetName := g.configured.Name
	if role == "" {
		g.configured.HelperModel = resolvedModel
	} else {
		if resolvedModel == "" {
			delete(g.configured.HelperModels, role)
			if len(g.configured.HelperModels) == 0 {
				g.configured.HelperModels = nil
			}
		} else {
			if g.configured.HelperModels == nil {
				g.configured.HelperModels = make(map[string]string)
			}
			g.configured.HelperModels[role] = resolvedModel
		}
	}
	updated := g.configured.Clone()
	g.mu.Unlock()

	persisted := false
	if req.Persist && targetName != "" {
		if err := g.updateConfig(func(c *provider.Config) error {
			existing, ok := c.Providers[targetName]
			if !ok {
				return fmt.Errorf("provider %q no longer exists", targetName)
			}
			if role == "" {
				existing.HelperModel = resolvedModel
			} else {
				existing.HelperModels = provider.NormalizeHelperModels(existing.HelperModels)
				if resolvedModel == "" {
					delete(existing.HelperModels, role)
					if len(existing.HelperModels) == 0 {
						existing.HelperModels = nil
					}
				} else {
					if existing.HelperModels == nil {
						existing.HelperModels = make(map[string]string)
					}
					existing.HelperModels[role] = resolvedModel
				}
			}
			c.Providers[targetName] = existing
			return nil
		}); err != nil {
			oauthproxy.LogWarnEvent("helper_model_persist_failed", "provider", targetName, "role", role, "error", err)
		} else {
			persisted = true
		}
	}

	resp := g.buildHelperModelResponse(updated, persisted)
	return &resp, nil
}

func (g *ControlGateway) handleSetHelperModel(w http.ResponseWriter, r *http.Request) {
	var req SetHelperModelRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, controlMaxBodyBytes)).Decode(&req); err != nil {
		writeControlJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body: " + err.Error()})
		return
	}
	resp, err := g.SetHelperModel(r.Context(), req)
	if err != nil {
		status := http.StatusInternalServerError
		var httpErr *controlHTTPError
		if errors.As(err, &httpErr) && httpErr.status > 0 {
			status = httpErr.status
		}
		writeControlJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeControlJSON(w, http.StatusOK, resp)
}

func (g *ControlGateway) targetHelperModelForRole(role string) string {
	normalizedRole, ok := provider.NormalizeHelperRole(role)
	if !ok {
		return ""
	}
	g.mu.RLock()
	configured := g.configured.Clone()
	g.mu.RUnlock()

	raw := strings.TrimSpace(provider.NormalizeHelperModels(configured.HelperModels)[normalizedRole])
	if raw == "" && normalizedRole != provider.HelperRoleSubagent {
		raw = strings.TrimSpace(provider.NormalizeModelID(configured.HelperModel))
	}
	if raw == "" {
		return ""
	}
	return g.resolveActiveWireModel(raw)
}

func (g *ControlGateway) resolveActiveWireModel(requested string) string {
	g.mu.RLock()
	activeName := g.configured.Name
	configured := g.configured.Clone()
	activeSession := g.session
	discovered := g.discoveredCatalog[activeName]
	g.mu.RUnlock()

	var models []string
	names := make(map[string]string)
	if activeSession != nil && activeSession.Runtime != nil {
		live := snapshotRuntimeCatalog(activeSession.Runtime)
		models = append(models, live.models...)
		for k, v := range live.labels {
			names[k] = v
		}
	}
	models = append(models, discovered.models...)
	for k, v := range discovered.labels {
		if _, exists := names[k]; !exists {
			names[k] = v
		}
	}
	staticModels, staticLabels, _, _ := oauthproxy.StaticProviderModelDetails(configured)
	models = append(models, staticModels...)
	for k, v := range staticLabels {
		if _, exists := names[k]; !exists {
			names[k] = v
		}
	}
	models = append(models, modelrouting.SplitCSV(provider.RuntimeModelSpec(configured))...)
	return resolveRequestedModel(requested, models, names)
}

// LogState returns the current live session log level ("off"|"info"|"debug")
// and active log file path.
func (g *ControlGateway) LogState() LogStateResponse {
	if g == nil || g.getLogState == nil {
		return LogStateResponse{Level: "off"}
	}
	level, path := g.getLogState()
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		level = "off"
	}
	return LogStateResponse{Level: level, Path: strings.TrimSpace(path)}
}

// SetLogLevel dynamically toggles live session logging ("off"|"info"|"debug",
// accepting "on" as an alias for "debug").
func (g *ControlGateway) SetLogLevel(rawLevel string) (LogStateResponse, error) {
	if g == nil {
		return LogStateResponse{}, &controlHTTPError{status: http.StatusServiceUnavailable, msg: "control gateway is nil"}
	}
	normalized, ok := normalizeControlLogLevel(rawLevel)
	if !ok {
		return LogStateResponse{}, &controlHTTPError{
			status: http.StatusBadRequest,
			msg:    fmt.Sprintf("invalid log level %q (allowed: off, info, debug, on)", rawLevel),
		}
	}
	level, path, err := g.setLogLevel(normalized)
	if err != nil {
		return LogStateResponse{}, &controlHTTPError{status: http.StatusInternalServerError, msg: err.Error()}
	}
	return LogStateResponse{Level: level, Path: strings.TrimSpace(path)}, nil
}

func (g *ControlGateway) handleSetLogLevel(w http.ResponseWriter, r *http.Request) {
	var req SetLogLevelRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, controlMaxBodyBytes)).Decode(&req); err != nil {
		writeControlJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body: " + err.Error()})
		return
	}
	resp, err := g.SetLogLevel(req.Level)
	if err != nil {
		status := http.StatusInternalServerError
		var httpErr *controlHTTPError
		if errors.As(err, &httpErr) && httpErr.status > 0 {
			status = httpErr.status
		}
		writeControlJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeControlJSON(w, http.StatusOK, resp)
}

func normalizeControlLogLevel(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off":
		return "off", true
	case "info":
		return "info", true
	case "debug", "on":
		return "debug", true
	default:
		return "", false
	}
}

func defaultControlGetLogState() (string, string) {
	if !oauthproxy.LogEnabled() {
		return "off", ""
	}
	level := strings.ToLower(strings.TrimSpace(string(oauthproxy.CurrentLogLevel())))
	if level == "" || level == "off" {
		return "off", ""
	}
	return level, oauthproxy.LogFilePath()
}

func (g *ControlGateway) defaultControlSetLogLevel(normalized string) (string, string, error) {
	if normalized == "off" {
		if err := oauthproxy.SetLogLevel(oauthproxy.LogLevelOff, ""); err != nil {
			return "", "", err
		}
		return "off", "", nil
	}
	path := strings.TrimSpace(oauthproxy.LogFilePath())
	if path == "" {
		oauthproxy.PruneSessionLogs(oauthproxy.DefaultLogMaxAge, oauthproxy.DefaultLogMaxFiles)
		path = oauthproxy.SessionLogPath(g.sessionName)
	}
	level := oauthproxy.LogLevelInfo
	if normalized == "debug" {
		level = oauthproxy.LogLevelDebug
	}
	if err := oauthproxy.SetLogLevel(level, path); err != nil {
		return "", "", err
	}
	return normalized, oauthproxy.LogFilePath(), nil
}

func (g *ControlGateway) handleUsage(w http.ResponseWriter, r *http.Request) {
	forceRefresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	writeControlJSON(w, http.StatusOK, g.Usage(r.Context(), forceRefresh))
}

// Providers returns the sanitized provider catalog with rich model options and
// active-provider indicator. Shared in-process by GET /gbx/v1/providers and
// gbx serve.
func (g *ControlGateway) Providers(ctx context.Context) ProvidersResponse {
	if g == nil {
		return ProvidersResponse{}
	}
	resp, err := g.providers(ctx)
	if err != nil {
		g.mu.RLock()
		activeName := g.configured.Name
		g.mu.RUnlock()
		return ProvidersResponse{Active: activeName}
	}
	return resp
}

func (g *ControlGateway) providers(_ context.Context) (ProvidersResponse, error) {
	cfg, err := g.loadConfig()
	if err != nil {
		return ProvidersResponse{}, fmt.Errorf("load config: %w", err)
	}
	g.mu.RLock()
	activeName := g.configured.Name
	activeSession := g.session
	activeDefault := g.defaultModel
	discovered := make(map[string]discoveredProviderCatalog, len(g.discoveredCatalog))
	for k, v := range g.discoveredCatalog {
		discovered[k] = v
	}
	g.mu.RUnlock()

	names := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)

	index, _ := modelsdev.CachedIndex()
	summaries := make([]ProviderSummary, 0, len(names))
	for _, name := range names {
		p := cfg.Providers[name]
		p.Name = name
		if provider.ValidateRuntime(p) != nil {
			continue
		}
		var plan string
		if p.Usage != nil {
			plan = strings.TrimSpace(p.Usage.Plan)
		}
		live := discovered[name]
		defModel := resolveGrokDefaultModel(p)
		if name == activeName {
			if activeSession != nil && activeSession.Runtime != nil {
				if snap := snapshotRuntimeCatalog(activeSession.Runtime); len(snap.models) > 0 {
					live = snap
				}
			}
			if activeDefault != "" {
				defModel = activeDefault
			}
		}
		modelOpts := buildProviderModelOptions(p, defModel, live, index)
		pickerModels := make([]string, 0, len(modelOpts))
		for _, opt := range modelOpts {
			pickerModels = append(pickerModels, opt.ID)
		}
		if defModel == "" && len(pickerModels) > 0 {
			defModel = pickerModels[0]
		}
		summaries = append(summaries, ProviderSummary{
			Name:         name,
			Kind:         providerKindLabel(p),
			Protocol:     provider.ProtocolLabelForProvider(p),
			Plan:         plan,
			DefaultModel: defModel,
			Models:       pickerModels,
			ModelOptions: modelOpts,
			EffortLevel:  NormalizeReasoningEffort(p.EffortLevel),
			Active:       name == activeName,
		})
	}
	return ProvidersResponse{
		Active:    activeName,
		Providers: summaries,
	}, nil
}

func (g *ControlGateway) handleProviders(w http.ResponseWriter, r *http.Request) {
	resp, err := g.providers(r.Context())
	if err != nil {
		writeControlJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeControlJSON(w, http.StatusOK, resp)
}

// SwitchProvider atomically hot-switches the active upstream runtime behind
// this loopback gateway (archiving previous session token totals and optionally
// persisting active_provider). Shared in-process by POST /gbx/v1/provider/switch,
// gbx acp, and gbx serve.
func (g *ControlGateway) SwitchProvider(ctx context.Context, req SwitchProviderRequest) (*SwitchProviderResponse, error) {
	if g == nil {
		return nil, &controlHTTPError{status: http.StatusServiceUnavailable, msg: "control gateway is nil"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	targetName := strings.TrimSpace(req.Provider)
	if targetName == "" {
		return nil, &controlHTTPError{status: http.StatusBadRequest, msg: "provider name is required"}
	}

	g.switchMu.Lock()
	defer g.switchMu.Unlock()

	cfg, err := g.loadConfig()
	if err != nil {
		return nil, &controlHTTPError{status: http.StatusInternalServerError, msg: "load config: " + err.Error()}
	}
	target, ok := cfg.Providers[targetName]
	if !ok {
		return nil, &controlHTTPError{status: http.StatusNotFound, msg: fmt.Sprintf("provider %q not found", targetName)}
	}
	target.Name = targetName
	if err := provider.ValidateRuntime(target); err != nil {
		return nil, &controlHTTPError{status: http.StatusBadRequest, msg: err.Error()}
	}

	g.mu.RLock()
	sameActive := !g.closed && g.session != nil && g.session.Runtime != nil && g.configured.Name == targetName
	currentSession := g.session
	g.mu.RUnlock()

	var nextSession *providersession.Session
	reusedSession := false
	if sameActive {
		nextSession = currentSession
		reusedSession = true
	} else {
		prepCtx, cancel := context.WithTimeout(ctx, controlSwitchTimeout)
		defer cancel()
		prepared, perr := g.prepareSession(prepCtx, target)
		if perr != nil {
			return nil, &controlHTTPError{status: http.StatusBadGateway, msg: "prepare provider: " + perr.Error()}
		}
		nextSession = prepared
	}

	snap := snapshotRuntimeCatalog(nextSession.Runtime)
	runtimeModels := snap.models
	runtimeNames := snap.labels
	defaultModel := resolveGrokDefaultModelWithRuntime(nextSession.Provider, runtimeModels, runtimeNames)
	if requested := strings.TrimSpace(req.Model); requested != "" {
		if resolved := resolveRequestedModel(requested, runtimeModels, runtimeNames); resolved != "" {
			defaultModel = resolved
		}
	}
	effort := NormalizeReasoningEffort(req.Effort)
	models := resolveGrokAllowedModels(nextSession.Provider, append(append([]string(nil), runtimeModels...), defaultModel)...)
	index, _ := modelsdev.CachedIndex()
	modelOpts := buildProviderModelOptions(target, defaultModel, snap, index)

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		if !reusedSession {
			nextSession.Close()
		}
		return nil, &controlHTTPError{status: http.StatusServiceUnavailable, msg: "gateway closed"}
	}
	var oldSession *providersession.Session
	if !reusedSession {
		oldSession = g.session
		prevName := g.configured.Name
		g.seenProviders[prevName] = g.configured.Clone()
		if oldSession != nil && oldSession.Runtime != nil {
			prevSnap := snapshotRuntimeCatalog(oldSession.Runtime)
			if len(prevSnap.models) > 0 || len(prevSnap.labels) > 0 || len(prevSnap.details) > 0 {
				g.discoveredCatalog[prevName] = mergeDiscoveredCatalog(g.discoveredCatalog[prevName], prevSnap)
			}
		}
		g.mergeSessionUsageLocked(prevName, oldSession)
		g.session = nextSession
		delete(g.quotaCache, targetName)
		g.proxyStatus = oauthproxy.ProxyStatusSnapshot{
			State:              oauthproxy.ProxyStateIdle,
			SessionCacheHitPct: g.sessionCacheHitPct,
			UpdatedAt:          g.now().UTC().Format(time.RFC3339),
		}
		g.lastCacheHitPct = nil
	}
	g.configured = target.Clone()
	g.seenProviders[targetName] = target.Clone()
	g.defaultModel = defaultModel
	g.discoveredCatalog[targetName] = mergeDiscoveredCatalog(g.discoveredCatalog[targetName], snap)
	g.mu.Unlock()

	if oldSession != nil {
		go oldSession.Close()
	}

	persisted := false
	if req.Persist {
		if err := g.updateConfig(func(c *provider.Config) error {
			if _, exists := c.Providers[targetName]; !exists {
				return fmt.Errorf("provider %q no longer exists", targetName)
			}
			c.ActiveProvider = targetName
			return nil
		}); err != nil {
			oauthproxy.LogWarnEvent("provider_switch_persist_failed", "provider", targetName, "error", err)
		} else {
			persisted = true
		}
	}

	g.mu.Lock()
	g.switchedUnpersisted = !persisted && targetName != g.initialProvider
	g.mu.Unlock()

	oauthproxy.LogInfoEvent("provider_switched",
		"provider", targetName,
		"protocol", provider.ProtocolLabelForProvider(target),
		"default_model", defaultModel,
		"effort", effort,
		"reused_session", reusedSession,
		"persisted", persisted)

	var plan string
	if target.Usage != nil {
		plan = strings.TrimSpace(target.Usage.Plan)
	}
	defaultModelName := g.DisplayModelName(defaultModel)
	return &SwitchProviderResponse{
		Provider: UsageProviderInfo{
			Name:         targetName,
			Kind:         providerKindLabel(target),
			Protocol:     provider.ProtocolLabelForProvider(target),
			Plan:         plan,
			DefaultModel: defaultModelName,
		},
		DefaultModel:     defaultModel,
		DefaultModelName: defaultModelName,
		Effort:           effort,
		Models:           models,
		ModelOptions:     modelOpts,
		Persisted:        persisted,
	}, nil
}

func (g *ControlGateway) handleSwitchProvider(w http.ResponseWriter, r *http.Request) {
	var req SwitchProviderRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, controlMaxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeControlJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body: " + err.Error()})
		return
	}
	resp, err := g.SwitchProvider(r.Context(), req)
	if err != nil {
		status := http.StatusInternalServerError
		var httpErr *controlHTTPError
		if errors.As(err, &httpErr) && httpErr.status > 0 {
			status = httpErr.status
		}
		writeControlJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeControlJSON(w, http.StatusOK, resp)
}

func (g *ControlGateway) resolveQuota(ctx context.Context, p provider.Provider, active *providersession.Session, force bool) cachedQuota {
	now := g.now()
	if !force {
		g.mu.RLock()
		cached, ok := g.quotaCache[p.Name]
		g.mu.RUnlock()
		if ok && now.Sub(cached.fetchedAt) < controlQuotaCacheTTL {
			return cached
		}
	}

	result := g.fetchQuota(ctx, p, active)
	result.fetchedAt = now

	g.mu.Lock()
	g.quotaCache[p.Name] = result
	g.mu.Unlock()
	return result
}

func (g *ControlGateway) fetchQuota(ctx context.Context, p provider.Provider, active *providersession.Session) cachedQuota {
	var out cachedQuota
	if p.Usage != nil {
		out.plan = strings.TrimSpace(p.Usage.Plan)
		if strings.EqualFold(strings.TrimSpace(p.Usage.Type), "none") {
			if p.Usage.MonthlyBudgetUSD > 0 {
				capVal := p.Usage.MonthlyBudgetUSD
				out.credits = &CreditsInfo{CapUSD: &capVal, Currency: "USD"}
			}
			return out
		}
	}

	// 1. OAuth subscription providers: surface credential identity and live quota
	//    status without ever exposing raw OAuth tokens.
	if oauthKind := strings.ToLower(strings.TrimSpace(p.OAuthProvider)); oauthKind != "" {
		var accountLabel string
		var authQuotaExceeded bool
		var authNextRecoverAt time.Time
		if active != nil && active.Runtime != nil {
			for _, info := range active.Runtime.ListAuths() {
				if info == nil {
					continue
				}
				accountLabel = strings.TrimSpace(info.Label)
				authQuotaExceeded = info.Quota.Exceeded
				authNextRecoverAt = info.Quota.NextRecoverAt
				break
			}
		}

		if active != nil && active.Runtime != nil && g.fetchRuntimeQuota != nil {
			fetchCtx, cancel := context.WithTimeout(ctx, controlQuotaTimeout)
			snap, qerr := g.fetchRuntimeQuota(fetchCtx, active.Runtime)
			cancel()
			if qerr != nil {
				out.errMsg = qerr.Error()
			}
			if snap != nil {
				if out.plan == "" && strings.TrimSpace(snap.Plan) != "" {
					out.plan = strings.TrimSpace(snap.Plan)
				}
				for _, qw := range snap.Quotas {
					win := QuotaWindow{
						Label:   strings.TrimSpace(qw.Label),
						UsedPct: qw.UsedPct,
						ResetAt: strings.TrimSpace(qw.ResetAt),
						Unit:    strings.TrimSpace(qw.Unit),
					}
					if qw.Used != nil {
						v := *qw.Used
						win.Used = &v
					}
					if qw.Total != nil {
						v := *qw.Total
						win.Total = &v
					}
					if qw.Remaining != nil {
						v := *qw.Remaining
						win.Remaining = &v
					}
					out.quotas = append(out.quotas, win)
				}
				if snap.Exceeded && len(out.quotas) == 0 {
					label := strings.TrimSpace(snap.Plan)
					if label == "" {
						label = "Plan Credits"
					}
					out.quotas = append(out.quotas, QuotaWindow{
						Label:   label,
						UsedPct: 100,
						Unit:    "credits",
					})
				}
			}
		}

		if out.plan == "" {
			if oauthKind == oauthproxy.ProviderQoder {
				out.plan = "Qoder"
			} else {
				out.plan = defaultOAuthPlanLabel(oauthKind)
			}
			if accountLabel != "" && !strings.Contains(out.plan, accountLabel) {
				out.plan = fmt.Sprintf("%s (%s)", out.plan, accountLabel)
			}
		} else if oauthKind != oauthproxy.ProviderQoder && accountLabel != "" && !strings.Contains(out.plan, accountLabel) {
			out.plan = fmt.Sprintf("%s (%s)", out.plan, accountLabel)
		}

		if authQuotaExceeded && len(out.quotas) == 0 {
			reset := ""
			if !authNextRecoverAt.IsZero() {
				reset = authNextRecoverAt.Local().Format("Jan 2, 15:04")
			}
			out.quotas = append(out.quotas, QuotaWindow{
				Label:   "Subscription limit",
				UsedPct: 100,
				ResetAt: reset,
			})
		}
		return out
	}

	// 2. API-key gateways: detect or use configured usage fetcher preset.
	preset := ""
	customURL := ""
	if p.Usage != nil {
		preset = strings.ToLower(strings.TrimSpace(p.Usage.Type))
		customURL = strings.TrimSpace(p.Usage.URL)
	}
	if preset == "" || preset == "auto" {
		if parsed, err := url.Parse(strings.TrimSpace(p.Endpoint)); err == nil {
			host := strings.ToLower(parsed.Hostname())
			if host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai") {
				preset = "openrouter"
			}
		}
	}

	fetchCtx, cancel := context.WithTimeout(ctx, controlQuotaTimeout)
	defer cancel()

	switch preset {
	case "openrouter":
		g.fetchOpenRouterQuota(fetchCtx, p, customURL, &out)
	case "newapi", "oneapi":
		g.fetchOneAPIQuota(fetchCtx, p, customURL, &out)
	case "custom":
		if customURL != "" {
			g.fetchCustomQuota(fetchCtx, p, customURL, &out)
		}
	}

	if out.credits == nil && p.Usage != nil && p.Usage.MonthlyBudgetUSD > 0 {
		capVal := p.Usage.MonthlyBudgetUSD
		out.credits = &CreditsInfo{CapUSD: &capVal, Currency: "USD"}
	}
	return out
}

func (g *ControlGateway) fetchOpenRouterQuota(ctx context.Context, p provider.Provider, overrideURL string, out *cachedQuota) {
	endpoint := overrideURL
	if endpoint == "" {
		base := strings.TrimRight(strings.TrimSpace(p.Endpoint), "/")
		if base == "" {
			base = "https://openrouter.ai/api/v1"
		}
		endpoint = base + "/key"
	}
	body, err := g.doAuthorizedJSONGet(ctx, endpoint, p.APIKey)
	if err != nil {
		out.errMsg = err.Error()
		return
	}
	var payload struct {
		Data struct {
			Label          string   `json:"label"`
			Usage          *float64 `json:"usage"`
			Limit          *float64 `json:"limit"`
			LimitRemaining *float64 `json:"limit_remaining"`
			IsFreeTier     bool     `json:"is_free_tier"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		out.errMsg = "decode openrouter usage: " + err.Error()
		return
	}
	if out.plan == "" {
		if payload.Data.IsFreeTier {
			out.plan = "OpenRouter Free"
		} else {
			out.plan = "OpenRouter"
		}
	}
	credits := &CreditsInfo{
		UsedUSD:    payload.Data.Usage,
		CapUSD:     payload.Data.Limit,
		BalanceUSD: payload.Data.LimitRemaining,
		Currency:   "USD",
	}
	if credits.UsedUSD != nil || credits.CapUSD != nil || credits.BalanceUSD != nil {
		out.credits = credits
	}
	if payload.Data.Limit != nil && *payload.Data.Limit > 0 && payload.Data.Usage != nil {
		pct := (*payload.Data.Usage / *payload.Data.Limit) * 100
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		out.quotas = append(out.quotas, QuotaWindow{
			Label:   "Credit limit",
			UsedPct: pct,
		})
	}
}

func (g *ControlGateway) fetchOneAPIQuota(ctx context.Context, p provider.Provider, overrideURL string, out *cachedQuota) {
	base := strings.TrimRight(overrideURL, "/")
	if base == "" {
		parsed, err := url.Parse(strings.TrimSpace(p.Endpoint))
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			out.errMsg = "invalid gateway endpoint for billing lookup"
			return
		}
		base = parsed.Scheme + "://" + parsed.Host + "/v1/dashboard/billing"
	}
	subBody, err := g.doAuthorizedJSONGet(ctx, base+"/subscription", p.APIKey)
	if err != nil {
		out.errMsg = err.Error()
		return
	}
	var sub struct {
		HardLimitUSD float64 `json:"hard_limit_usd"`
		AccessUntil  int64   `json:"access_until"`
		PlanTitle    string  `json:"plan_title"`
	}
	if err := json.Unmarshal(subBody, &sub); err != nil {
		out.errMsg = "decode billing subscription: " + err.Error()
		return
	}
	if out.plan == "" && strings.TrimSpace(sub.PlanTitle) != "" {
		out.plan = strings.TrimSpace(sub.PlanTitle)
	}

	var usedUSD *float64
	if usageBody, uerr := g.doAuthorizedJSONGet(ctx, base+"/usage", p.APIKey); uerr == nil {
		var u struct {
			TotalUsage float64 `json:"total_usage"` // cents in OpenAI/OneAPI billing schema
		}
		if json.Unmarshal(usageBody, &u) == nil {
			val := u.TotalUsage / 100.0
			usedUSD = &val
		}
	}

	credits := &CreditsInfo{Currency: "USD", UsedUSD: usedUSD}
	if sub.HardLimitUSD > 0 {
		capVal := sub.HardLimitUSD
		credits.CapUSD = &capVal
		if usedUSD != nil {
			rem := capVal - *usedUSD
			if rem < 0 {
				rem = 0
			}
			credits.BalanceUSD = &rem
			pct := (*usedUSD / capVal) * 100
			if pct > 100 {
				pct = 100
			}
			reset := ""
			if sub.AccessUntil > 0 {
				reset = time.Unix(sub.AccessUntil, 0).Local().Format("Jan 2, 15:04")
			}
			out.quotas = append(out.quotas, QuotaWindow{
				Label:   "Quota",
				UsedPct: pct,
				ResetAt: reset,
			})
		}
	}
	if credits.CapUSD != nil || credits.UsedUSD != nil || credits.BalanceUSD != nil {
		out.credits = credits
	}
}

func (g *ControlGateway) fetchCustomQuota(ctx context.Context, p provider.Provider, customURL string, out *cachedQuota) {
	body, err := g.doAuthorizedJSONGet(ctx, customURL, p.APIKey)
	if err != nil {
		out.errMsg = err.Error()
		return
	}
	var payload struct {
		Plan       string        `json:"plan"`
		Quotas     []QuotaWindow `json:"quotas"`
		Credits    *CreditsInfo  `json:"credits"`
		UsedPct    *float64      `json:"used_pct"`
		ResetAt    string        `json:"reset_at"`
		BalanceUSD *float64      `json:"balance_usd"`
		UsedUSD    *float64      `json:"used_usd"`
		CapUSD     *float64      `json:"cap_usd"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		out.errMsg = "decode custom usage: " + err.Error()
		return
	}
	if out.plan == "" && strings.TrimSpace(payload.Plan) != "" {
		out.plan = strings.TrimSpace(payload.Plan)
	}
	if len(payload.Quotas) > 0 {
		out.quotas = append(out.quotas, payload.Quotas...)
	} else if payload.UsedPct != nil {
		out.quotas = append(out.quotas, QuotaWindow{
			Label:   "Usage",
			UsedPct: *payload.UsedPct,
			ResetAt: strings.TrimSpace(payload.ResetAt),
		})
	}
	if payload.Credits != nil {
		out.credits = payload.Credits
	} else if payload.BalanceUSD != nil || payload.UsedUSD != nil || payload.CapUSD != nil {
		out.credits = &CreditsInfo{
			BalanceUSD: payload.BalanceUSD,
			UsedUSD:    payload.UsedUSD,
			CapUSD:     payload.CapUSD,
			Currency:   "USD",
		}
	}
}

func (g *ControlGateway) doAuthorizedJSONGet(ctx context.Context, targetURL, apiKey string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}
	resp, err := g.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, controlMaxQuotaBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("quota HTTP %d", resp.StatusCode)
	}
	return body, nil
}

func buildSessionUsage(totals []ExitUsageEntry) SessionUsage {
	out := SessionUsage{Models: make([]SessionModelUsage, 0, len(totals))}
	for _, t := range totals {
		out.Models = append(out.Models, SessionModelUsage{
			Provider:         t.Provider,
			Model:            t.Model,
			InputTokens:      t.InputTokens,
			OutputTokens:     t.OutputTokens,
			CacheReadTokens:  t.CacheReadTokens,
			CacheWriteTokens: t.CacheWriteTokens,
			Requests:         t.Requests,
		})
		out.TotalInputTokens += t.InputTokens
		out.TotalOutputTokens += t.OutputTokens
		out.TotalCacheReadTokens += t.CacheReadTokens
		out.TotalCacheWriteTokens += t.CacheWriteTokens
		out.TotalRequests += t.Requests
	}
	return out
}

func mergeDiscoveredCatalog(prev, next discoveredProviderCatalog) discoveredProviderCatalog {
	models := next.models
	if len(models) == 0 {
		models = prev.models
	}
	labels := make(map[string]string, len(prev.labels)+len(next.labels))
	for k, v := range prev.labels {
		labels[k] = v
	}
	for k, v := range next.labels {
		labels[k] = v
	}
	details := make(map[string]protocol.ModelInfo, len(prev.details)+len(next.details))
	for k, v := range prev.details {
		details[k] = v
	}
	for k, v := range next.details {
		details[k] = v
	}
	return discoveredProviderCatalog{
		models:  append([]string(nil), models...),
		labels:  labels,
		details: details,
	}
}

func providerKindLabel(p provider.Provider) string {
	if oauth := strings.ToLower(strings.TrimSpace(p.OAuthProvider)); oauth != "" {
		return "oauth:" + oauth
	}
	if t := strings.ToLower(strings.TrimSpace(p.Type)); t != "" {
		return t
	}
	return "openai"
}

func defaultOAuthPlanLabel(oauthKind string) string {
	switch oauthKind {
	case "gpt", "codex":
		return "ChatGPT Subscription"
	case "grok", "xai":
		return "Grok Subscription"
	case "cursor":
		return "Cursor Subscription"
	case "kiro":
		return "Kiro Subscription"
	case "kimi":
		return "Kimi Subscription"
	case "qoder":
		return "Qoder Subscription"
	case "autoclaw":
		return "AutoClaw Plan"
	default:
		return oauthKind
	}
}

func snapshotRuntimeCatalog(rt *oauthproxy.Runtime) discoveredProviderCatalog {
	if rt == nil {
		return discoveredProviderCatalog{}
	}
	labels := make(map[string]string)
	for k, v := range rt.ModelDisplayNames() {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k != "" && v != "" {
			labels[k] = v
		}
	}
	details := make(map[string]protocol.ModelInfo)
	for k, v := range rt.ModelDetails() {
		k = strings.ToLower(strings.TrimSpace(k))
		if k != "" {
			details[k] = v
		}
	}
	return discoveredProviderCatalog{
		models:  append([]string(nil), rt.Models()...),
		labels:  labels,
		details: details,
	}
}

func buildProviderModelOptions(p provider.Provider, defaultModel string, live discoveredProviderCatalog, index *modelsdev.Index) []ModelOption {
	staticModels, mergedLabels, mergedDetails, mdProviderID := oauthproxy.StaticProviderModelDetails(p)
	for k, v := range live.labels {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k != "" && v != "" {
			mergedLabels[k] = v
		}
	}
	for k, v := range live.details {
		k = strings.ToLower(strings.TrimSpace(k))
		if k != "" {
			mergedDetails[k] = v
		}
	}

	rawOrder := make([]string, 0, len(live.models)+len(staticModels)+4)
	if strings.TrimSpace(defaultModel) != "" {
		rawOrder = append(rawOrder, defaultModel)
	}
	rawOrder = append(rawOrder, live.models...)
	rawOrder = append(rawOrder, staticModels...)
	configuredModels := modelrouting.SplitCSV(provider.RuntimeModelSpec(p))
	rawOrder = append(rawOrder, configuredModels...)

	hasOneM := make(map[string]bool, len(rawOrder))
	for _, entry := range rawOrder {
		trimmed := strings.TrimSpace(entry)
		if strings.HasSuffix(strings.ToLower(trimmed), "[1m]") {
			if bare := strings.ToLower(strings.TrimSpace(provider.StripContextSuffix(trimmed))); bare != "" {
				hasOneM[bare] = true
			}
		}
	}
	presetContextWindow := 0
	switch provider.ProviderContextPreset(p) {
	case provider.ContextPresetBalanced800K:
		presetContextWindow = 800_000
	case provider.ContextPresetBalanced500K:
		presetContextWindow = 500_000
	}

	explicitEffort := NormalizeReasoningEffort(p.EffortLevel)
	seen := make(map[string]struct{}, len(rawOrder))
	opts := make([]ModelOption, 0, len(rawOrder))
	for _, raw := range rawOrder {
		id := strings.TrimSpace(provider.StripContextSuffix(raw))
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}

		detail, hasDetail := mergedDetails[strings.ToLower(strings.TrimSpace(raw))]
		if !hasDetail {
			detail, hasDetail = mergedDetails[key]
		}
		name := lookupModelLabelCaseInsensitive(mergedLabels, id)
		if name == "" {
			name = lookupModelLabelCaseInsensitive(mergedLabels, raw)
		}
		if name == "" {
			name = strings.TrimSpace(detail.DisplayName)
		}
		if name == "" {
			name = id
		}

		opt := ModelOption{ID: id, Name: name}
		if hasDetail && detail.RateMultiplier != nil {
			rate := *detail.RateMultiplier
			opt.RateMultiplier = &rate
			opt.RateUnit = strings.TrimSpace(detail.RateUnit)
		}

		contextWindow := 0
		if hasDetail && detail.ContextWindow > 0 {
			contextWindow = detail.ContextWindow
		}
		if contextWindow <= 0 && index != nil {
			if cw, found := index.ContextWindow(mdProviderID, id, name); found && cw > 0 {
				contextWindow = cw
			}
		}
		if hasOneM[key] && contextWindow < 1_000_000 {
			contextWindow = 1_000_000
		}
		if contextWindow <= 0 && presetContextWindow > 0 {
			contextWindow = presetContextWindow
		}
		if contextWindow > 0 {
			opt.ContextWindow = contextWindow
			opt.CompactThresholdPct = defaultCompactThresholdPct
		}

		var modalities []string
		if hasDetail && len(detail.InputModalities) > 0 {
			modalities = slices.Clone(detail.InputModalities)
		} else if index != nil {
			if mod, found := index.InputModalities(mdProviderID, id, name); found && len(mod) > 0 {
				modalities = mod
			}
		}
		if len(modalities) > 0 {
			opt.InputModalities = modalities
		}

		supports, levels, resolvedDefault := oauthproxy.ResolveGrokModelEffort(index, mdProviderID, id, name, detail, hasDetail)
		if supports && len(levels) > 0 {
			opt.SupportsEffort = true
			opt.EffortLevels = levels
			opt.DefaultEffort = resolvedDefault
			if explicitEffort != "" && explicitEffort != "none" {
				for _, lvl := range levels {
					if strings.EqualFold(lvl, explicitEffort) {
						opt.DefaultEffort = lvl
						break
					}
				}
			}
		}
		opts = append(opts, opt)
	}
	return opts
}

func lookupCatalogDisplayName(rawID string, labels map[string]string, details map[string]protocol.ModelInfo) string {
	raw := strings.TrimSpace(rawID)
	if raw == "" {
		return ""
	}
	bare := strings.TrimSpace(provider.StripContextSuffix(raw))
	isDistinct := func(candidate string) bool {
		candidate = strings.TrimSpace(candidate)
		return candidate != "" && candidate != raw && candidate != bare
	}
	if name := lookupModelLabelCaseInsensitive(labels, raw); isDistinct(name) {
		return name
	}
	if bare != "" && bare != raw {
		if name := lookupModelLabelCaseInsensitive(labels, bare); isDistinct(name) {
			return name
		}
	}
	for _, key := range []string{strings.ToLower(raw), strings.ToLower(bare)} {
		if key == "" {
			continue
		}
		if detail, ok := details[key]; ok {
			if name := strings.TrimSpace(detail.DisplayName); isDistinct(name) {
				return name
			}
		}
	}
	for key, detail := range details {
		k := strings.TrimSpace(key)
		if strings.EqualFold(k, raw) || (bare != "" && strings.EqualFold(provider.StripContextSuffix(k), bare)) {
			if name := strings.TrimSpace(detail.DisplayName); isDistinct(name) {
				return name
			}
		}
	}
	return ""
}

func resolveLaunchDisplayModelName(configured provider.Provider, session *providersession.Session, rawID string) string {
	raw := strings.TrimSpace(rawID)
	if raw == "" {
		return ""
	}
	if session != nil && session.Runtime != nil {
		live := snapshotRuntimeCatalog(session.Runtime)
		if name := lookupCatalogDisplayName(raw, live.labels, live.details); name != "" {
			return name
		}
	}
	if session != nil && len(session.Provider.ModelLabels) > 0 {
		if name := lookupCatalogDisplayName(raw, session.Provider.ModelLabels, nil); name != "" {
			return name
		}
	}
	if _, staticLabels, staticDetails, _ := oauthproxy.StaticProviderModelDetails(configured); len(staticLabels) > 0 || len(staticDetails) > 0 {
		if name := lookupCatalogDisplayName(raw, staticLabels, staticDetails); name != "" {
			return name
		}
	}
	return raw
}

func lookupModelLabelCaseInsensitive(labels map[string]string, key string) string {
	key = strings.TrimSpace(key)
	if key == "" || len(labels) == 0 {
		return ""
	}
	if v := strings.TrimSpace(labels[key]); v != "" {
		return v
	}
	for k, v := range labels {
		if strings.EqualFold(strings.TrimSpace(k), key) ||
			strings.EqualFold(provider.StripContextSuffix(k), key) {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func resolveRequestedModel(requested string, runtimeModels []string, runtimeNames map[string]string) string {
	strippedReq := strings.TrimSpace(provider.StripContextSuffix(requested))
	if strippedReq == "" {
		return ""
	}
	for _, rm := range runtimeModels {
		stripped := strings.TrimSpace(provider.StripContextSuffix(rm))
		if stripped != "" && strings.EqualFold(stripped, strippedReq) {
			return stripped
		}
	}
	for _, rm := range runtimeModels {
		stripped := strings.TrimSpace(provider.StripContextSuffix(rm))
		if stripped == "" {
			continue
		}
		if label := lookupModelLabelCaseInsensitive(runtimeNames, stripped); label != "" && strings.EqualFold(label, strippedReq) {
			return stripped
		}
	}
	return strippedReq
}

func randomControlKey() (string, error) {
	raw := make([]byte, controlDefaultKeySize)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return "gbx-ctrl-" + hex.EncodeToString(raw), nil
}

func writeControlJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// Unused import guard for modelrouting if needed later.
var _ = modelrouting.SplitCSV
