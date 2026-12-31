package webui

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/config"
	"github.com/acpldev/gbx/internal/groklaunch"
	"github.com/acpldev/gbx/internal/provider"
	"github.com/acpldev/gbx/internal/providersession"
)

const usageGatewayIdleTTL = 5 * time.Minute

type cachedUsageGateway struct {
	fingerprint string
	gateway     *groklaunch.ControlGateway
	lastUsed    time.Time
}

// handleUsage serves GET /api/usage with live provider quota, credits, wrapped
// display model names, and session token usage backed by ControlGateway.Usage
// and oauthproxy.Runtime.QuotaSnapshot. Raw API keys and OAuth tokens are never
// included in the response.
func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	refresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	providerName := strings.TrimSpace(r.URL.Query().Get("provider"))
	if providerName == "" {
		if sessionID := strings.TrimSpace(r.URL.Query().Get("session")); sessionID != "" {
			session, err := s.store.Open(sessionID)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					writeError(w, http.StatusNotFound, "session not found")
					return
				}
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			providerName = strings.TrimSpace(session.Meta().Provider)
		}
	}
	if providerName == "" {
		providerName = s.effectiveDefaultProvider()
	}

	if isNativeProvider(providerName) {
		writeJSON(w, http.StatusOK, groklaunch.UsageResponse{
			Provider: groklaunch.UsageProviderInfo{
				Name:     provider.DefaultProvider,
				Kind:     "native",
				Protocol: "grok",
			},
			Session: groklaunch.SessionUsage{Models: []groklaunch.SessionModelUsage{}},
		})
		return
	}

	cfg, err := config.Load()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "load gbx config: "+err.Error())
		return
	}
	p, ok := cfg.Providers[providerName]
	if !ok {
		writeError(w, http.StatusNotFound, "provider not found")
		return
	}
	p.Name = providerName
	if err := provider.ValidateRuntime(p); err != nil {
		writeError(w, http.StatusBadRequest, redactSecrets(err.Error()))
		return
	}

	resp := s.usageForProvider(r.Context(), p, refresh)
	if resp.Error != "" {
		resp.Error = redactSecrets(resp.Error)
	}
	if resp.Session.Models == nil {
		resp.Session.Models = []groklaunch.SessionModelUsage{}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) usageForProvider(ctx context.Context, p provider.Provider, refresh bool) groklaunch.UsageResponse {
	if s != nil && s.usageFetcher != nil {
		return s.usageFetcher(ctx, p, refresh)
	}
	if s != nil && s.workerPool != nil {
		if gw := s.workerPool.ActiveControlGateway(p.Name); gw != nil {
			return gw.Usage(ctx, refresh)
		}
	}
	gw, err := s.getOrCreateUsageGateway(ctx, p)
	if err != nil {
		return groklaunch.UsageResponse{
			Provider: groklaunch.UsageProviderInfo{
				Name:         p.Name,
				Kind:         usageProviderKind(p),
				Protocol:     provider.ProtocolLabelForProvider(p),
				DefaultModel: s.resolveProviderDisplayDefaultModel(p),
			},
			Session: groklaunch.SessionUsage{Models: []groklaunch.SessionModelUsage{}},
			Error:   redactSecrets(err.Error()),
		}
	}
	return gw.Usage(ctx, refresh)
}

func usageProviderKind(p provider.Provider) string {
	if strings.TrimSpace(p.OAuthProvider) != "" {
		return "oauth"
	}
	return "api"
}

func (s *Server) resolveProviderDisplayDefaultModel(p provider.Provider) string {
	def := provider.EffectiveDefaultModel(p)
	if def == "" {
		return ""
	}
	choices := s.modelChoicesForProvider(p.Name, p)
	if display := resolveDefaultModelDisplayName(def, choices, p.ModelLabels); display != "" {
		return display
	}
	return stripOneM(def)
}

func (s *Server) getOrCreateUsageGateway(ctx context.Context, p provider.Provider) (*groklaunch.ControlGateway, error) {
	fingerprint := providerRuntimeFingerprint(p)
	now := time.Now()

	var stale []*groklaunch.ControlGateway
	s.usageGatewaysMu.Lock()
	if s.closing.Load() {
		s.usageGatewaysMu.Unlock()
		return nil, ErrClosing
	}
	for name, entry := range s.usageGateways {
		if now.Sub(entry.lastUsed) > usageGatewayIdleTTL {
			stale = append(stale, entry.gateway)
			delete(s.usageGateways, name)
		}
	}
	if entry, ok := s.usageGateways[p.Name]; ok && entry.fingerprint == fingerprint {
		entry.lastUsed = now
		gw := entry.gateway
		s.usageGatewaysMu.Unlock()
		for _, old := range stale {
			old.Close()
		}
		return gw, nil
	}
	s.usageGatewaysMu.Unlock()
	for _, old := range stale {
		old.Close()
	}

	startCtx, cancelStart := context.WithCancel(context.Background())
	stopWatch := context.AfterFunc(ctx, cancelStart)
	session, err := providersession.Prepare(startCtx, p)
	stopWatch()
	if err != nil {
		cancelStart()
		return nil, err
	}
	if ctx.Err() != nil {
		session.Close()
		cancelStart()
		return nil, ctx.Err()
	}
	cancelStart()

	if session.Runtime != nil {
		s.recordProviderCatalog(p.Name, session.Runtime.Models(), session.Runtime.ModelDisplayNames(), session.Runtime.ModelDetails())
	}
	defaultModel := provider.StripContextSuffix(provider.EffectiveDefaultModel(p))
	gw, err := groklaunch.StartControlGateway(p, session, defaultModel)
	if err != nil {
		session.Close()
		return nil, err
	}

	var replaced *groklaunch.ControlGateway
	s.usageGatewaysMu.Lock()
	if s.closing.Load() {
		s.usageGatewaysMu.Unlock()
		gw.Close()
		return nil, ErrClosing
	}
	if s.usageGateways == nil {
		s.usageGateways = make(map[string]*cachedUsageGateway)
	}
	if existing, ok := s.usageGateways[p.Name]; ok {
		if existing.fingerprint == fingerprint {
			existing.lastUsed = time.Now()
			winner := existing.gateway
			s.usageGatewaysMu.Unlock()
			gw.Close()
			return winner, nil
		}
		replaced = existing.gateway
	}
	s.usageGateways[p.Name] = &cachedUsageGateway{
		fingerprint: fingerprint,
		gateway:     gw,
		lastUsed:    time.Now(),
	}
	s.usageGatewaysMu.Unlock()
	if replaced != nil {
		replaced.Close()
	}
	return gw, nil
}

func (s *Server) invalidateUsageGateway(name string) {
	if s == nil || strings.TrimSpace(name) == "" {
		return
	}
	s.usageGatewaysMu.Lock()
	entry, ok := s.usageGateways[name]
	if ok {
		delete(s.usageGateways, name)
	}
	s.usageGatewaysMu.Unlock()
	if ok && entry.gateway != nil {
		entry.gateway.Close()
	}
}

func (s *Server) closeUsageGateways() {
	if s == nil {
		return
	}
	s.usageGatewaysMu.Lock()
	gws := make([]*groklaunch.ControlGateway, 0, len(s.usageGateways))
	for _, entry := range s.usageGateways {
		if entry != nil && entry.gateway != nil {
			gws = append(gws, entry.gateway)
		}
	}
	s.usageGateways = nil
	s.usageGatewaysMu.Unlock()
	for _, gw := range gws {
		gw.Close()
	}
}
