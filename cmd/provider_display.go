package cmd

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/acpldev/gbx/internal/provider"
)

func providerAuthLabel(p provider.Provider) string {
	if p.OAuthProvider != "" {
		return "oauth/" + p.OAuthProvider
	}
	if provider.IsOpenAICompatibleType(p.Type) || provider.IsModelsDevType(p.Type) {
		return "bearer"
	}
	return "unknown"
}

func providerEffortSummary(p provider.Provider) string {
	summary := "default"
	if level := strings.TrimSpace(p.EffortLevel); level != "" {
		summary = level
	}
	return summary
}

func providerDefaultModelSummary(p provider.Provider) string {
	if def := strings.TrimSpace(p.DefaultModel); def != "" {
		return def
	}
	if def := provider.EffectiveDefaultModel(p); def != "" {
		return "auto (" + def + ")"
	}
	return "auto"
}

func providerCatalogModelLabel(model string, names map[string]string) string {
	technical := strings.TrimSpace(model)
	base := stripOneMSuffix(technical)
	if base == "" {
		return technical
	}
	display := ""
	for id, name := range names {
		if strings.EqualFold(strings.TrimSpace(id), base) {
			display = strings.TrimSpace(name)
			break
		}
	}
	if display == "" || strings.EqualFold(display, base) {
		return technical
	}
	label := display + " (" + base + ")"
	if base != technical {
		label += " · 1M"
	}
	return label
}

func setProviderAuthHeaders(req *http.Request, p provider.Provider) {
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
}

func printProviderExperienceWarnings(p provider.Provider) {
	if level := strings.TrimSpace(p.EffortLevel); level != "" {
		doctorInfo(fmt.Sprintf("Effort starts at %s each session (change or clear it in gbx set).", level))
	}
	if p.OAuthProvider == "" && provider.IsOpenAICompatibleType(p.Type) && endpointPathIsEmpty(p.Endpoint) {
		doctorWarn("OpenAI-compatible endpoint has no path; if model tests fail, try adding /v1.")
	}
}

func endpointPathIsEmpty(endpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return false
	}
	return strings.Trim(u.Path, "/") == ""
}
