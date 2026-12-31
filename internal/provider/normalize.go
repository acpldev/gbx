package provider

import "strings"

// Context preset spellings persisted in Provider.ContextPreset.
const (
	ContextPresetNameBalanced500K = "balanced-500k"
	ContextPresetNameBalanced800K = "balanced-800k"
)

// ProviderContextPreset returns p's context tier: the typed field, or — for a
// provider not yet normalized — an exact env triplet.
func ProviderContextPreset(p Provider) ContextPreset {
	switch strings.ToLower(strings.TrimSpace(p.ContextPreset)) {
	case ContextPresetNameBalanced500K:
		return ContextPresetBalanced500K
	case ContextPresetNameBalanced800K:
		return ContextPresetBalanced800K
	}
	return ContextPresetFromEnv(p.Env)
}

// SetProviderContextPreset records preset on p and removes any context env the
// field replaces.
func SetProviderContextPreset(p *Provider, preset ContextPreset) {
	if p == nil {
		return
	}
	switch preset {
	case ContextPresetBalanced500K:
		p.ContextPreset = ContextPresetNameBalanced500K
	case ContextPresetBalanced800K:
		p.ContextPreset = ContextPresetNameBalanced800K
	default:
		p.ContextPreset = ""
	}
	for _, key := range ManagedContextEnvKeys() {
		delete(p.Env, key)
	}
	if len(p.Env) == 0 {
		p.Env = nil
	}
}

// ContextPresetEnv returns the Claude Code variables a provider's preset
// expands to at launch (nil for Default).
func ContextPresetEnv(p Provider) map[string]string {
	maxContext, compactWindow, compactPct, ok := ContextPresetValues(ProviderContextPreset(p))
	if !ok {
		return nil
	}
	return map[string]string{
		EnvMaxContextTokens:  maxContext,
		EnvAutoCompactWindow: compactWindow,
		EnvAutoCompactPct:    compactPct,
	}
}

// HasUnsupportedContextEnv reports hand-written context variables that match
// no preset; the launcher drops them (and says so).
func HasUnsupportedContextEnv(p Provider) bool {
	return HasManagedContextEnv(p.Env) && ContextPresetFromEnv(p.Env) == ContextPresetDefault
}

// EffectiveType is the protocol type gbx dispatches p with. For an OAuth
// subscription it follows from the backend, never from what a file says.
func EffectiveType(p Provider) string {
	if runtimeType, ok := OAuthRuntimeType(p.OAuthProvider); ok {
		return runtimeType
	}
	return p.Type
}

// HelperRole names accepted in Provider.HelperModels and x-gbx-role routing.
const (
	HelperRoleSummary    = "summary"
	HelperRoleCompact    = "compact"
	HelperRoleClassifier = "classifier"
	HelperRoleSubagent   = "subagent"
)

// AllowedHelperRoles returns the canonical ordered role keys for HelperModels.
func AllowedHelperRoles() []string {
	return []string{HelperRoleSummary, HelperRoleCompact, HelperRoleClassifier, HelperRoleSubagent}
}

// NormalizeHelperRole canonicalizes role to a supported HelperModels key.
func NormalizeHelperRole(role string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case HelperRoleSummary:
		return HelperRoleSummary, true
	case HelperRoleCompact:
		return HelperRoleCompact, true
	case HelperRoleClassifier:
		return HelperRoleClassifier, true
	case HelperRoleSubagent:
		return HelperRoleSubagent, true
	default:
		return "", false
	}
}

// NormalizeHelperModels lowercases allowed role keys, trims/normalizes model
// IDs, and drops unknown or empty entries. Returns nil when no entries remain.
func NormalizeHelperModels(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for rawRole, rawModel := range in {
		role, ok := NormalizeHelperRole(rawRole)
		if !ok {
			continue
		}
		model := NormalizeModelID(rawModel)
		if model == "" {
			continue
		}
		// Prefer exact canonical key if both canonical and mixed-case duplicates exist.
		if _, exists := out[role]; !exists || rawRole == role {
			out[role] = model
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func stringMapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// NormalizeProvider derives the fields of one provider entry that are not
// persisted and reports whether a stored value had to change.
func NormalizeProvider(p *Provider) bool {
	changed := false

	// type: an OAuth backend's is derived (EffectiveType) and not persisted,
	// so filling it in is not a change; a stale persisted value is.
	if fixed, ok := OAuthRuntimeType(p.OAuthProvider); ok {
		if p.Type != "" && p.Type != fixed {
			changed = true
		}
		p.Type = fixed
	}
	if len(p.Env) == 0 && p.Env != nil {
		p.Env = nil
	}
	if def := NormalizeModelID(p.DefaultModel); def != p.DefaultModel {
		p.DefaultModel = def
		changed = true
	}
	if helper := NormalizeModelID(p.HelperModel); helper != p.HelperModel {
		p.HelperModel = helper
		changed = true
	}
	if normalizedHelpers := NormalizeHelperModels(p.HelperModels); !stringMapsEqual(p.HelperModels, normalizedHelpers) || (len(p.HelperModels) == 0 && p.HelperModels != nil) {
		if !stringMapsEqual(p.HelperModels, normalizedHelpers) {
			changed = true
		}
		p.HelperModels = normalizedHelpers
	}
	return changed
}

// Clone returns a deep copy of p: its maps and pointer structs are not shared with the original.
func (p Provider) Clone() Provider {
	cloned := p
	cloned.HelperModels = cloneStringMap(p.HelperModels)
	cloned.Env = cloneStringMap(p.Env)
	cloned.ModelProtocols = cloneStringMap(p.ModelProtocols)
	cloned.ModelEndpoints = cloneStringMap(p.ModelEndpoints)
	cloned.ModelLabels = cloneStringMap(p.ModelLabels)
	if p.Usage != nil {
		u := *p.Usage
		cloned.Usage = &u
	}
	return cloned
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
