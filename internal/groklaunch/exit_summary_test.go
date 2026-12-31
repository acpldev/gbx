package groklaunch

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/acpldev/gbx/internal/oauthproxy"
	"github.com/acpldev/gbx/internal/provider"
)

func TestExitMetaFileRoundTrip(t *testing.T) {
	path, err := CreateExitMetaFile("test_roundtrip")
	if err != nil {
		t.Fatalf("CreateExitMetaFile: %v", err)
	}
	defer os.Remove(path)

	// Empty file returns nil.
	if got := ReadExitMetaFile(path); got != nil {
		t.Fatalf("expected nil for empty meta file, got %+v", got)
	}

	payload := `{"session_id":"01a2ca30-f056-7580-a115-f25e420c9a1e","minimal":true,"title":"Fix CI","model":"dfmodel","model_name":"DeepSeek-V4-Flash"}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	got := ReadExitMetaFile(path)
	if got == nil || got.SessionID != "01a2ca30-f056-7580-a115-f25e420c9a1e" || !got.Minimal || got.Title != "Fix CI" || got.Model != "dfmodel" || got.ModelName != "DeepSeek-V4-Flash" {
		t.Fatalf("unexpected ExitMeta: %+v", got)
	}
}

func TestFormatExitSummaryUnifiedOutput(t *testing.T) {
	if got := FormatExitSummary(ExitSummaryInput{}); got != "" {
		t.Fatalf("expected empty summary when no session/usage/log, got %q", got)
	}

	out := FormatExitSummary(ExitSummaryInput{
		Meta: &ExitMeta{
			SessionID: "01a2ca30-f056-7580-a115-f25e420c9a1e",
			Minimal:   false,
			Title:     "Refactor provider picker",
		},
		ProviderName: "qoder-demo",
		DefaultModel: "auto",
		ResumeCmd:    "gbx",
		Usage: []ExitUsageEntry{
			{
				Provider: "qoder-demo",
				UsageModelTotals: oauthproxy.UsageModelTotals{
					Model: "auto",
					UsageTotals: oauthproxy.UsageTotals{
						InputTokens:     12400,
						OutputTokens:    2500,
						CacheReadTokens: 4000,
						Requests:        3,
					},
				},
			},
		},
		LogPath: "/tmp/gbx-debug.log",
	})
	if !strings.HasPrefix(out, "── gbx ──") {
		t.Fatalf("exit summary must start immediately without leading blank line, got:\n%q", out)
	}
	for _, want := range []string{
		"Title:    Refactor provider picker",
		"Provider: qoder-demo (auto)",
		"Tokens:   12.4K in · 2.5K out · 4.0K cache (3 reqs)",
		"Resume:   gbx --resume 01a2ca30-f056-7580-a115-f25e420c9a1e",
		"Log:      /tmp/gbx-debug.log",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("exit summary missing %q:\n%s", want, out)
		}
	}
}

func TestBuildResumeCommandMinimalAndExplicitProvider(t *testing.T) {
	got := BuildResumeCommand("gbx --provider claude", true, "sess-123")
	if got != "gbx --provider claude --minimal --resume sess-123" {
		t.Fatalf("got %q", got)
	}
}

func TestResolveExitDisplayModelAndUsageRows(t *testing.T) {
	labels := map[string]string{
		"dfmodel": "DeepSeek-V4-Flash",
		"cmodel":  "Sonus",
		"auto":    "Auto",
	}
	resolve := func(raw string) string {
		if mapped := lookupCatalogDisplayName(raw, labels, nil); mapped != "" {
			return mapped
		}
		return strings.TrimSpace(raw)
	}

	// (a) ExitMeta.ModelName takes precedence (e.g. user switched via /model).
	if got := resolveExitDisplayModel(&ExitMeta{Model: "qmodel_max", ModelName: "Qwen Max"}, "dfmodel", resolve); got != "Qwen Max" {
		t.Fatalf("ModelName precedence got %q, want Qwen Max", got)
	}
	// (a') Raw opaque ID inside ExitMeta.ModelName still resolves to display name.
	if got := resolveExitDisplayModel(&ExitMeta{Model: "dfmodel", ModelName: "dfmodel"}, "cmodel", resolve); got != "DeepSeek-V4-Flash" {
		t.Fatalf("raw ModelName resolution got %q, want DeepSeek-V4-Flash", got)
	}
	// Case-only wrapped label ("auto" -> "Auto").
	if got := resolveExitDisplayModel(&ExitMeta{Model: "auto", ModelName: "auto"}, "dfmodel", resolve); got != "Auto" {
		t.Fatalf("auto -> Auto resolution got %q, want Auto", got)
	}
	// (b) ExitMeta.Model used when ModelName is empty.
	if got := resolveExitDisplayModel(&ExitMeta{Model: "cmodel"}, "dfmodel", resolve); got != "Sonus" {
		t.Fatalf("Model fallback resolution got %q, want Sonus", got)
	}
	// (c) Final fallback model resolves when ExitMeta has no model fields.
	if got := resolveExitDisplayModel(&ExitMeta{SessionID: "sess-1"}, "dfmodel", resolve); got != "DeepSeek-V4-Flash" {
		t.Fatalf("fallbackModel resolution got %q, want DeepSeek-V4-Flash", got)
	}

	// Multi-model Tokens rows resolve opaque IDs and merge same display-name aliases.
	usage := resolveProviderUsageDisplayNames([]ExitUsageEntry{
		{UsageModelTotals: oauthproxy.UsageModelTotals{Model: "dfmodel", UsageTotals: oauthproxy.UsageTotals{InputTokens: 1000, OutputTokens: 200, Requests: 1}}},
		{UsageModelTotals: oauthproxy.UsageModelTotals{Model: "dfmodel[1m]", UsageTotals: oauthproxy.UsageTotals{InputTokens: 500, OutputTokens: 100, Requests: 1}}},
		{UsageModelTotals: oauthproxy.UsageModelTotals{Model: "cmodel", UsageTotals: oauthproxy.UsageTotals{InputTokens: 2000, OutputTokens: 400, Requests: 2}}},
	}, func(_ string, raw string) string { return resolve(raw) })
	out := FormatExitSummary(ExitSummaryInput{
		Meta:         &ExitMeta{SessionID: "sess-wrapped", Title: "Check model names"},
		ProviderName: "qoder-team",
		DefaultModel: resolveExitDisplayModel(&ExitMeta{Model: "dfmodel"}, "cmodel", resolve),
		ResumeCmd:    "gbx",
		Usage:        usage,
	})
	if !strings.HasPrefix(out, "── gbx ──") {
		t.Fatalf("exit summary must start immediately without leading blank line, got:\n%q", out)
	}
	for _, want := range []string{
		"Provider: qoder-team (DeepSeek-V4-Flash)",
		"            DeepSeek-V4-Flash: 1.5K in / 300 out (2 reqs)",
		"            Sonus: 2.0K in / 400 out (2 reqs)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("exit summary missing %q:\n%s", want, out)
		}
	}
	for _, rawID := range []string{"dfmodel", "cmodel"} {
		if strings.Contains(out, rawID) {
			t.Fatalf("exit summary leaked raw model ID %q:\n%s", rawID, out)
		}
	}
}

func TestFormatExitSummaryProviderAttributedUsageHotSwitch(t *testing.T) {
	qoderLabels := map[string]string{
		"dfmodel": "DeepSeek-Flash",
		"auto":    "Auto",
	}
	resolve := func(providerName, raw string) string {
		if providerName == "qoder-team" {
			if mapped := lookupCatalogDisplayName(raw, qoderLabels, nil); mapped != "" {
				return mapped
			}
		}
		return strings.TrimSpace(raw)
	}

	// Same provider aliases merge, while different providers sharing a model name stay distinct.
	entries := resolveProviderUsageDisplayNames([]ExitUsageEntry{
		{Provider: "qoder-team", UsageModelTotals: oauthproxy.UsageModelTotals{Model: "dfmodel", UsageTotals: oauthproxy.UsageTotals{InputTokens: 60000, OutputTokens: 1500, Requests: 3}}},
		{Provider: "qoder-team", UsageModelTotals: oauthproxy.UsageModelTotals{Model: "dfmodel[1m]", UsageTotals: oauthproxy.UsageTotals{InputTokens: 3500, OutputTokens: 500, Requests: 1}}},
		{Provider: "qoder-team", UsageModelTotals: oauthproxy.UsageModelTotals{Model: "auto", UsageTotals: oauthproxy.UsageTotals{InputTokens: 2000, OutputTokens: 300, Requests: 1}}},
		{Provider: "cc", UsageModelTotals: oauthproxy.UsageModelTotals{Model: "deepseek-v4.1-flash", UsageTotals: oauthproxy.UsageTotals{InputTokens: 10000, OutputTokens: 800, Requests: 2}}},
		{Provider: "cc", UsageModelTotals: oauthproxy.UsageModelTotals{Model: "Auto", UsageTotals: oauthproxy.UsageTotals{InputTokens: 1000, OutputTokens: 100, Requests: 1}}},
	}, resolve)

	out := FormatExitSummary(ExitSummaryInput{
		Meta:         &ExitMeta{SessionID: "sess-hotswitch", Title: "Hot switch attribution"},
		ProviderName: "cc",
		DefaultModel: "deepseek-v4.1-flash",
		ResumeCmd:    "gbx --provider cc",
		Usage:        entries,
	})
	for _, want := range []string{
		"Provider: cc (deepseek-v4.1-flash)",
		"            qoder-team / DeepSeek-Flash: 63.5K in / 2.0K out (4 reqs)",
		"            qoder-team / Auto: 2.0K in / 300 out (1 reqs)",
		"            cc / deepseek-v4.1-flash: 10.0K in / 800 out (2 reqs)",
		"            cc / Auto: 1.0K in / 100 out (1 reqs)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("hot-switch exit summary missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "dfmodel") {
		t.Fatalf("hot-switch exit summary leaked raw dfmodel:\n%s", out)
	}

	// Single usage entry whose provider differs from final active ProviderName still renders sub-row.
	singleDiff := FormatExitSummary(ExitSummaryInput{
		Meta:         &ExitMeta{SessionID: "sess-diff-prov"},
		ProviderName: "cc",
		DefaultModel: "deepseek-v4.1-flash",
		Usage: []ExitUsageEntry{
			{Provider: "qoder-team", UsageModelTotals: oauthproxy.UsageModelTotals{Model: "DeepSeek-Flash", UsageTotals: oauthproxy.UsageTotals{InputTokens: 5000, OutputTokens: 400, Requests: 2}}},
		},
	})
	if !strings.Contains(singleDiff, "            qoder-team / DeepSeek-Flash: 5.0K in / 400 out (2 reqs)") {
		t.Fatalf("expected provider attribution sub-row when single usage entry differs from active provider:\n%s", singleDiff)
	}
}

func TestRunWithProfileAndResumeOmitsPreLaunchBannerAndDisplaysWrappedModel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX sh")
	}
	fakeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"dfmodel","name":"DeepSeek-V4-Flash","object":"model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(fakeUpstream.Close)

	scriptPath := filepath.Join(t.TempDir(), "fake-grok")
	script := `#!/bin/sh
if [ -n "$GBX_EXIT_META_FILE" ]; then
  printf '{"session_id":"sess-no-banner","title":"No Banner Test","model":"dfmodel"}\n' > "$GBX_EXIT_META_FILE"
fi
exit 0
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	origStderr := os.Stderr
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = wPipe
	defer func() { os.Stderr = origStderr }()

	prov := provider.Provider{
		Name:        "qoder-banner-test",
		Type:        "openai",
		Endpoint:    fakeUpstream.URL + "/v1",
		APIKey:      "test-key",
		Model:       "dfmodel",
		ModelLabels: map[string]string{"dfmodel": "DeepSeek-V4-Flash"},
	}
	runErr := RunWithProfileAndResume(scriptPath, prov, t.TempDir(), "gbx", nil)
	_ = wPipe.Close()
	os.Stderr = origStderr
	captured, readErr := io.ReadAll(rPipe)
	_ = rPipe.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if runErr != nil {
		t.Fatalf("RunWithProfileAndResume: %v (stderr=%s)", runErr, captured)
	}

	stderrText := string(captured)
	if strings.Contains(stderrText, "Using provider") || strings.Contains(stderrText, "with Grok Build") {
		t.Fatalf("legacy pre-launch banner must be removed, got stderr:\n%s", stderrText)
	}
	if !strings.HasPrefix(stderrText, "── gbx ──") {
		t.Fatalf("exit summary stderr must start immediately without leading blank line, got:\n%q", stderrText)
	}
	for _, want := range []string{
		"── gbx ──",
		"Title:    No Banner Test",
		"Provider: qoder-banner-test (DeepSeek-V4-Flash)",
		"Resume:   gbx --resume sess-no-banner",
	} {
		if !strings.Contains(stderrText, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderrText)
		}
	}
	if strings.Contains(stderrText, "dfmodel") {
		t.Fatalf("stderr leaked raw model ID dfmodel:\n%s", stderrText)
	}
}
