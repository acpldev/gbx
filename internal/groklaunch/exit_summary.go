package groklaunch

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/oauthproxy"
)

// ExitMetaFileEnv tells gbx-runtime-gb to write its structured exit metadata
// JSON to this file and suppress its own stderr resume hint so parent `gbx`
// renders one unified exit summary.
const ExitMetaFileEnv = "GBX_EXIT_META_FILE"

// ExitMeta is the structured exit payload written by gbx-runtime-gb on quit.
type ExitMeta struct {
	SessionID    string `json:"session_id"`
	Minimal      bool   `json:"minimal,omitempty"`
	Title        string `json:"title,omitempty"`
	LastPrompt   string `json:"last_prompt,omitempty"`
	LastResponse string `json:"last_response,omitempty"`
	Model        string `json:"model,omitempty"`
	ModelName    string `json:"model_name,omitempty"`
}

// ExitSummaryInput collects everything gbx renders in its unified post-exit block.
type ExitSummaryInput struct {
	Meta         *ExitMeta
	ProviderName string
	DefaultModel string
	ResumeCmd    string
	Usage        []oauthproxy.UsageModelTotals
	LogPath      string
	Duration     time.Duration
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
	if meta.SessionID == "" && meta.Title == "" && meta.Model == "" && meta.ModelName == "" {
		return nil
	}
	return &meta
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
	if in.Meta != nil {
		sessionID = strings.TrimSpace(in.Meta.SessionID)
		minimal = in.Meta.Minimal
		title = strings.TrimSpace(in.Meta.Title)
	}
	logPath := strings.TrimSpace(in.LogPath)
	if sessionID == "" && len(in.Usage) == 0 && logPath == "" {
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
	if len(in.Usage) > 0 {
		rows = append(rows, formatExitTokenRows(in.Usage)...)
	}
	if resume := BuildResumeCommand(in.ResumeCmd, minimal, sessionID); resume != "" {
		rows = append(rows, fmt.Sprintf("  Resume:   %s", resume))
	}
	if logPath != "" {
		rows = append(rows, fmt.Sprintf("  Log:      %s", logPath))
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

func formatExitTokenRows(totals []oauthproxy.UsageModelTotals) []string {
	var totalIn, totalOut, totalCacheRead, totalCacheWrite int64
	totalReqs := 0
	for _, entry := range totals {
		totalIn += entry.InputTokens
		totalOut += entry.OutputTokens
		totalCacheRead += entry.CacheReadTokens
		totalCacheWrite += entry.CacheWriteTokens
		totalReqs += entry.Requests
	}
	if totalReqs == 0 && totalIn == 0 && totalOut == 0 {
		return nil
	}
	line := fmt.Sprintf("  Tokens:   %s in · %s out", formatCompactTokens(totalIn), formatCompactTokens(totalOut))
	if totalCacheRead > 0 || totalCacheWrite > 0 {
		line += fmt.Sprintf(" · %s cache", formatCompactTokens(totalCacheRead+totalCacheWrite))
	}
	if totalReqs > 0 {
		unit := "reqs"
		if totalReqs == 1 {
			unit = "req"
		}
		line += fmt.Sprintf(" (%d %s)", totalReqs, unit)
	}
	rows := []string{line}
	if len(totals) > 1 {
		for _, entry := range totals {
			rows = append(rows, fmt.Sprintf("            %s: %s in / %s out (%d reqs)",
				entry.Model,
				formatCompactTokens(entry.InputTokens),
				formatCompactTokens(entry.OutputTokens),
				entry.Requests))
		}
	}
	return rows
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

func resolveUsageModelDisplayNames(totals []oauthproxy.UsageModelTotals, resolve func(string) string) []oauthproxy.UsageModelTotals {
	if len(totals) == 0 || resolve == nil {
		return totals
	}
	out := make([]oauthproxy.UsageModelTotals, 0, len(totals))
	indexByName := make(map[string]int, len(totals))
	for _, entry := range totals {
		label := strings.TrimSpace(resolve(entry.Model))
		if label == "" {
			label = strings.TrimSpace(entry.Model)
		}
		if idx, exists := indexByName[label]; exists {
			out[idx].InputTokens += entry.InputTokens
			out[idx].OutputTokens += entry.OutputTokens
			out[idx].CacheReadTokens += entry.CacheReadTokens
			out[idx].CacheWriteTokens += entry.CacheWriteTokens
			out[idx].Requests += entry.Requests
			continue
		}
		indexByName[label] = len(out)
		entry.Model = label
		out = append(out, entry)
	}
	return out
}
