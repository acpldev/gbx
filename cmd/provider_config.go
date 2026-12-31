package cmd

import (
	"fmt"
	"strings"

	"github.com/acpldev/gbx/internal/config"
	"github.com/acpldev/gbx/internal/locale"
	"github.com/acpldev/gbx/internal/provider"
)

func oneMModelsFromProvider(p provider.Provider) []string {
	var models []string
	seen := make(map[string]struct{})
	for _, raw := range parseModelList(provider.RuntimeModelSpec(p)) {
		if !hasOneMSuffix(raw) {
			continue
		}
		base := stripOneMSuffix(raw)
		if base == "" {
			continue
		}
		key := strings.ToLower(base)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		models = append(models, base)
	}
	return models
}

func stripOneMSuffix(model string) string {
	return provider.StripContextSuffix(model)
}

func hasOneMSuffix(model string) bool {
	return provider.HasOneMSuffix(model)
}

// updateProvider applies fn to one provider under the config lock, against the
// latest file, so a concurrent change to another field or provider survives.
func updateProvider(name string, fn func(*provider.Provider) error) error {
	return config.Update(func(cfg *provider.Config) error {
		p, ok := cfg.Providers[name]
		if !ok {
			return fmt.Errorf(locale.T("未找到 Provider %q", "provider %q not found in configuration"), name)
		}
		if err := fn(&p); err != nil {
			return err
		}
		cfg.Providers[name] = p
		return nil
	})
}

// replaceProvider stores p as the whole entry for name under the config lock.
// Commands that edit one provider as a unit (set) use it: the rest of the
// config — other providers, selections, settings — is re-read, not replayed.
func replaceProvider(name string, p provider.Provider) error {
	return config.Update(func(cfg *provider.Config) error {
		cfg.Providers[name] = p
		return nil
	})
}
