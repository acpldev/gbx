// Package providersession prepares the one provider runtime shape shared by
// Grok Build, Codex, and management commands.
package providersession

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/grokbuildx/gbx/internal/oauthproxy"
	"github.com/grokbuildx/gbx/internal/protocol"
	"github.com/grokbuildx/gbx/internal/provider"
)

// Session is the resolved provider view for one operation. Provider is always
// a copy, so preparing a session never mutates persisted configuration.
type Session struct {
	Provider provider.Provider
	Runtime  *oauthproxy.Runtime

	closeOnce sync.Once
}

// PrepareOptions customizes the embedded provider runtime.
type PrepareOptions struct {
	// DisableHistoryCache skips the loopback previous_response_id cache when an
	// outer gateway (such as codex.Gateway) already maintains conversation history.
	DisableHistoryCache bool
}

// Prepare discovers any missing API-key gateway models and starts a Responses runtime.
func Prepare(ctx context.Context, configured provider.Provider) (*Session, error) {
	return PrepareWithOptions(ctx, configured, PrepareOptions{})
}

// PrepareWithOptions discovers any missing API-key gateway models and starts a
// Responses runtime with the supplied options.
func PrepareWithOptions(ctx context.Context, configured provider.Provider, options PrepareOptions) (*Session, error) {
	if err := provider.ValidateRuntime(configured); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resolved := configured.Clone()
	resolved.Type = provider.EffectiveType(resolved)

	if strings.TrimSpace(resolved.OAuthProvider) == "" && strings.TrimSpace(resolved.Endpoint) == "" {
		return nil, fmt.Errorf("provider %q requires an endpoint", resolved.Name)
	}

	// The provider has not declared its own model pool: discover it from the
	// gateway's OpenAI-shaped model list before the runtime starts.
	if resolved.OAuthProvider == "" && strings.TrimSpace(resolved.Model) == "" {
		infos, err := protocol.GetOpenAIModelInfosContext(ctx, resolved.Endpoint, resolved.APIKey)
		if err != nil {
			return nil, fmt.Errorf("discover OpenAI models before starting the provider runtime: %w", err)
		}
		models := make([]string, 0, len(infos))
		for _, info := range infos {
			id := strings.TrimSpace(info.ID)
			if id == "" {
				continue
			}
			models = append(models, id)
			if label := strings.TrimSpace(info.DisplayName); label != "" && label != id {
				if resolved.ModelLabels == nil {
					resolved.ModelLabels = make(map[string]string)
				}
				if !hasModelLabelKey(resolved.ModelLabels, id) {
					resolved.ModelLabels[id] = label
				}
			}
		}
		resolved.Model = strings.Join(models, ",")
	}

	runtime, err := oauthproxy.StartProvider(ctx, oauthproxy.StartOptions{
		Protocol:               upstreamProtocol(resolved),
		Endpoint:               resolved.Endpoint,
		APIKey:                 resolved.APIKey,
		ModelSpec:              provider.RuntimeModelSpec(resolved),
		OAuthProvider:          resolved.OAuthProvider,
		OAuthAccountCredential: resolved.OAuthAccountCredential,
		ModelProtocols:         resolved.ModelProtocols,
		ModelEndpoints:         resolved.ModelEndpoints,
		ModelsDevProvider:      oauthproxy.ModelsDevProviderID(resolved),
		ModelLabels:            resolved.ModelLabels,
		DisableHistoryCache:    options.DisableHistoryCache,
	})
	if err != nil {
		return nil, fmt.Errorf("start embedded provider runtime: %w", err)
	}

	resolved.Endpoint = runtime.Endpoint()
	resolved.APIKey = runtime.APIKey()
	if runtimeModels := runtime.Models(); len(runtimeModels) > 0 {
		// A successful OAuth catalog fetch is authoritative for the account. This
		// refreshes stale persisted pools (for example Grok 4.5 -> 4.6) before the
		// launcher validates slot mappings. A compatibility fallback never replaces
		// a non-empty saved pool because it is only a guess.
		if strings.TrimSpace(resolved.Model) == "" || (strings.TrimSpace(resolved.OAuthProvider) != "" && !runtime.ModelCatalogIsFallback()) {
			resolved.Model = strings.Join(runtimeModels, ",")
		}
	}
	if runtimeNames := runtime.ModelDisplayNames(); len(runtimeNames) > 0 {
		if resolved.ModelLabels == nil {
			resolved.ModelLabels = make(map[string]string, len(runtimeNames))
		}
		authoritative := strings.TrimSpace(resolved.OAuthProvider) != "" && !runtime.ModelCatalogIsFallback()
		for rawID, rawName := range runtimeNames {
			id, name := strings.TrimSpace(rawID), strings.TrimSpace(rawName)
			if id == "" || name == "" || name == id {
				continue
			}
			if authoritative {
				setModelLabelCI(resolved.ModelLabels, id, name)
			} else if !hasModelLabelKey(resolved.ModelLabels, id) {
				resolved.ModelLabels[id] = name
			}
		}
	}
	return &Session{Provider: resolved, Runtime: runtime}, nil
}

func setModelLabelCI(labels map[string]string, id, name string) {
	for k := range labels {
		if k != id && strings.EqualFold(strings.TrimSpace(k), id) {
			delete(labels, k)
		}
	}
	labels[id] = name
}

func hasModelLabelKey(labels map[string]string, id string) bool {
	if len(labels) == 0 {
		return false
	}
	if strings.TrimSpace(labels[id]) != "" {
		return true
	}
	for k, v := range labels {
		if strings.TrimSpace(v) != "" && strings.EqualFold(strings.TrimSpace(k), id) {
			return true
		}
	}
	return false
}

func upstreamProtocol(p provider.Provider) oauthproxy.UpstreamProtocol {
	if provider.IsOpenAIResponsesType(p.Type) {
		return oauthproxy.ProtocolOpenAIResponses
	}
	// OAuth backends select their executor by OAuthProvider; this value only
	// matters for manual API-key gateways.
	return oauthproxy.ProtocolOpenAIChat
}

// Close releases the embedded runtime. It is safe to call more than once.
func (s *Session) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		if s.Runtime != nil {
			s.Runtime.Stop()
		}
	})
}
