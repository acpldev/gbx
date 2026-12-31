package groklaunch

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// ExitMetaFileEnv tells gbx-runtime-gb to write its structured exit metadata
// JSON to this file and suppress its own stderr resume hint so parent `gbx`
// renders one unified exit summary.
const ExitMetaFileEnv = "GBX_EXIT_META_FILE"

// ExitUsageModel is one (provider, model) token bucket reported by
// gbx-runtime-gb in GBX_EXIT_META_FILE.
type ExitUsageModel struct {
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64  `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int64  `json:"reasoning_tokens,omitempty"`
	Requests         int    `json:"requests"`
}

// ExitUsage is the session token usage summary written by gbx-runtime-gb into
// GBX_EXIT_META_FILE. InputTokens is full prompt input (inclusive of CacheReadTokens).
type ExitUsage struct {
	InputTokens      int64            `json:"input_tokens"`
	OutputTokens     int64            `json:"output_tokens"`
	CacheReadTokens  int64            `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64            `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int64            `json:"reasoning_tokens,omitempty"`
	Requests         int              `json:"requests"`
	Models           []ExitUsageModel `json:"models,omitempty"`
}

// ExitMeta is the structured exit payload written by gbx-runtime-gb on quit.
type ExitMeta struct {
	SessionID    string     `json:"session_id"`
	Minimal      bool       `json:"minimal,omitempty"`
	Title        string     `json:"title,omitempty"`
	LastPrompt   string     `json:"last_prompt,omitempty"`
	LastResponse string     `json:"last_response,omitempty"`
	Model        string     `json:"model,omitempty"`
	ModelName    string     `json:"model_name,omitempty"`
	Usage        *ExitUsage `json:"usage,omitempty"`
}

// ExitSummaryInput collects everything gbx renders in its unified post-exit block.
type ExitSummaryInput struct {
	Meta           *ExitMeta
	ProviderName   string
	DefaultModel   string
	ResumeCmd      string
	LogPath        string
	RuntimeLogPath string
	Duration       time.Duration
}

// CreateExitMetaFile reserves a unique mode-0600 temp file path for the child
// runtime to write its structured ExitMeta JSON before exiting.
func CreateExitMetaFile(sessionName string) (string, error) {
	prefix := "gbx-exit-"
	if clean := strings.TrimSpace(sessionName); clean != "" {
		prefix += clean + "-"
	}
	f, err := os.CreateTemp("", prefix+"*.json")
	if err != nil {
		return "", err
	}
	path := f.Name()
	_ = f.Chmod(0o600)
	_ = f.Close()
	return path, nil
}

// ReadExitMetaFile decodes the structured ExitMeta written by gbx-runtime-gb.
// Returns nil if the file is missing, empty, or not valid JSON.
func ReadExitMetaFile(path string) *ExitMeta {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var meta ExitMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil
	}
	meta.SessionID = strings.TrimSpace(meta.SessionID)
	meta.Title = strings.TrimSpace(meta.Title)
	meta.LastPrompt = strings.TrimSpace(meta.LastPrompt)
	meta.LastResponse = strings.TrimSpace(meta.LastResponse)
	meta.Model = strings.TrimSpace(meta.Model)
	meta.ModelName = strings.TrimSpace(meta.ModelName)
	if meta.Usage != nil {
		for i := range meta.Usage.Models {
			meta.Usage.Models[i].Provider = strings.TrimSpace(meta.Usage.Models[i].Provider)
			meta.Usage.Models[i].Model = strings.TrimSpace(meta.Usage.Models[i].Model)
		}
	}
	if meta.SessionID == "" && meta.Title == "" && meta.Model == "" && meta.ModelName == "" && !hasExitUsage(meta.Usage) {
		return nil
	}
	return &meta
}

func hasExitUsage(u *ExitUsage) bool {
	return u != nil && (u.Requests > 0 || u.InputTokens > 0 || u.OutputTokens > 0 || len(u.Models) > 0)
}

// WithExitMetaFile returns env with GBX_EXIT_META_FILE set to path.
func WithExitMetaFile(env []string, path string) []string {
	path = strings.TrimSpace(path)
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if k, _, ok := strings.Cut(entry, "="); ok && strings.EqualFold(k, ExitMetaFileEnv) {
			continue
		}
		out = append(out, entry)
	}
	if path != "" {
		out = append(out, ExitMetaFileEnv+"="+path)
	}
	return out
}

// BuildResumeCommand formats the pasteable resume command for a session.
func BuildResumeCommand(baseCmd string, minimal bool, sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}
	cmd := strings.TrimSpace(baseCmd)
	if cmd == "" {
		cmd = "gbx"
	}
	if minimal {
		return fmt.Sprintf("%s --minimal --resume %s", cmd, sessionID)
	}
	return fmt.Sprintf("%s --resume %s", cmd, sessionID)
}

// FormatExitSummary renders one unified post-exit footer owned by gbx.
// Returns "" when there is no session ID, token usage, or log file to display.
func FormatExitSummary(in ExitSummaryInput) string {
	sessionID := ""
	minimal := false
	title := ""
	var usage *ExitUsage
	if in.Meta != nil {
		sessionID = strings.TrimSpace(in.Meta.SessionID)
		minimal = in.Meta.Minimal
		title = strings.TrimSpace(in.Meta.Title)
		if hasExitUsage(in.Meta.Usage) {
			usage = in.Meta.Usage
		}
	}
	logPath := strings.TrimSpace(in.LogPath)
	runtimeLogPath := strings.TrimSpace(in.RuntimeLogPath)
	if sessionID == "" && usage == nil && logPath == "" && runtimeLogPath == "" {
		return ""
	}

	var rows []string
	if title != "" {
		rows = append(rows, fmt.Sprintf("  Title:    %s", truncateExitField(title, 72)))
	}
	if prov := strings.TrimSpace(in.ProviderName); prov != "" {
		if model := strings.TrimSpace(in.DefaultModel); model != "" {
			rows = append(rows, fmt.Sprintf("  Provider: %s (%s)", prov, model))
		} else {
			rows = append(rows, fmt.Sprintf("  Provider: %s", prov))
		}
	}
	if usage != nil {
		rows = append(rows, formatExitTokenRows(usage, in.ProviderName)...)
	}
	if resume := BuildResumeCommand(in.ResumeCmd, minimal, sessionID); resume != "" {
		rows = append(rows, fmt.Sprintf("  Resume:   %s", resume))
	}
	if logPath != "" {
		rows = append(rows, fmt.Sprintf("  Log:      %s", logPath))
	}
	if runtimeLogPath != "" {
		rows = append(rows, fmt.Sprintf("  Runtime:  %s", runtimeLogPath))
	}
	if len(rows) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("── gbx ─────────────────────────────────────────────────\n")
	for _, row := range rows {
		b.WriteString(row)
		b.WriteByte('\n')
	}
	b.WriteString("────────────────────────────────────────────────────────\n")
	return b.String()
}

func formatExitTokenRows(usage *ExitUsage, activeProvider string) []string {
	if !hasExitUsage(usage) {
		return nil
	}
	models := mergeExitUsageModels(usage.Models)

	totalIn := usage.InputTokens
	totalOut := usage.OutputTokens
	totalCacheRead := usage.CacheReadTokens
	totalCacheWrite := usage.CacheWriteTokens
	totalReqs := usage.Requests
	if totalIn == 0 && totalOut == 0 && totalReqs == 0 && len(models) > 0 {
		for _, m := range models {
			totalIn += m.InputTokens
			totalOut += m.OutputTokens
			totalCacheRead += m.CacheReadTokens
			totalCacheWrite += m.CacheWriteTokens
			totalReqs += m.Requests
		}
	}
	if totalReqs == 0 && totalIn == 0 && totalOut == 0 {
		return nil
	}

	var line string
	switch {
	case totalCacheRead > 0 && totalCacheWrite > 0:
		line = fmt.Sprintf("  Tokens:   %s in (%s cached, %s cache write) · %s out",
			formatCompactTokens(totalIn),
			formatCompactTokens(totalCacheRead),
			formatCompactTokens(totalCacheWrite),
			formatCompactTokens(totalOut))
	case totalCacheRead > 0:
		line = fmt.Sprintf("  Tokens:   %s in (%s cached) · %s out",
			formatCompactTokens(totalIn),
			formatCompactTokens(totalCacheRead),
			formatCompactTokens(totalOut))
	case totalCacheWrite > 0:
		line = fmt.Sprintf("  Tokens:   %s in (%s cache write) · %s out",
			formatCompactTokens(totalIn),
			formatCompactTokens(totalCacheWrite),
			formatCompactTokens(totalOut))
	default:
		line = fmt.Sprintf("  Tokens:   %s in · %s out",
			formatCompactTokens(totalIn),
			formatCompactTokens(totalOut))
	}
	if totalReqs > 0 {
		line += fmt.Sprintf(" (%d %s)", totalReqs, formatReqUnit(totalReqs))
	}

	rows := []string{line}
	showBreakdown := len(models) > 1 ||
		(len(models) == 1 &&
			models[0].Provider != "" &&
			models[0].Provider != strings.TrimSpace(activeProvider))
	if showBreakdown {
		for _, m := range models {
			label := m.Model
			if m.Provider != "" {
				label = m.Provider + " / " + label
			}
			if m.Requests > 0 {
				rows = append(rows, fmt.Sprintf("            %s: %s in / %s out (%d %s)",
					label,
					formatCompactTokens(m.InputTokens),
					formatCompactTokens(m.OutputTokens),
					m.Requests,
					formatReqUnit(m.Requests)))
			} else {
				rows = append(rows, fmt.Sprintf("            %s: %s in / %s out",
					label,
					formatCompactTokens(m.InputTokens),
					formatCompactTokens(m.OutputTokens)))
			}
		}
	}
	return rows
}

func formatReqUnit(n int) string {
	if n == 1 {
		return "req"
	}
	return "reqs"
}

func mergeExitUsageModels(models []ExitUsageModel) []ExitUsageModel {
	if len(models) == 0 {
		return nil
	}
	type mergeKey struct {
		provider string
		model    string
	}
	out := make([]ExitUsageModel, 0, len(models))
	indexByKey := make(map[mergeKey]int, len(models))
	for _, entry := range models {
		prov := strings.TrimSpace(entry.Provider)
		model := strings.TrimSpace(entry.Model)
		if model == "" {
			continue
		}
		key := mergeKey{provider: prov, model: model}
		if idx, exists := indexByKey[key]; exists {
			out[idx].InputTokens += entry.InputTokens
			out[idx].OutputTokens += entry.OutputTokens
			out[idx].CacheReadTokens += entry.CacheReadTokens
			out[idx].CacheWriteTokens += entry.CacheWriteTokens
			out[idx].ReasoningTokens += entry.ReasoningTokens
			out[idx].Requests += entry.Requests
			continue
		}
		indexByKey[key] = len(out)
		entry.Provider = prov
		entry.Model = model
		out = append(out, entry)
	}
	return out
}

func formatCompactTokens(n int64) string {
	abs := n
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000.0)
	case abs >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000.0)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func truncateExitField(s string, maxRunes int) string {
	runes := []rune(strings.Join(strings.Fields(s), " "))
	if len(runes) <= maxRunes || maxRunes <= 1 {
		return string(runes)
	}
	return string(runes[:maxRunes-1]) + "…"
}

// ShouldSilenceBanner reports whether args request machine-readable JSON output
// where human-readable launch/exit banners must be omitted.
func ShouldSilenceBanner(args []string) bool {
	return shouldSilenceBanner(args)
}

func resolveExitDisplayModel(meta *ExitMeta, fallbackModel string, resolve func(string) string) string {
	if resolve == nil {
		resolve = func(s string) string { return strings.TrimSpace(s) }
	}
	if meta != nil {
		if name := strings.TrimSpace(meta.ModelName); name != "" {
			if mapped := strings.TrimSpace(resolve(name)); mapped != "" {
				return mapped
			}
			return name
		}
		if model := strings.TrimSpace(meta.Model); model != "" {
			return strings.TrimSpace(resolve(model))
		}
	}
	return strings.TrimSpace(resolve(fallbackModel))
}
