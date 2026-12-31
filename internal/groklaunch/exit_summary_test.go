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
	"github.com/acpldev/gbx/internal/runtimelog"
)

func TestExitMetaFileRoundTripWithRuntimeUsage(t *testing.T) {
	path, err := CreateExitMetaFile("test_roundtrip")
	if err != nil {
		t.Fatalf("CreateExitMetaFile: %v", err)
	}
	defer os.Remove(path)

	// Empty file returns nil.
	if got := ReadExitMetaFile(path); got != nil {
		t.Fatalf("expected nil for empty meta file, got %+v", got)
	}

	payload := `{"session_id":"01a2ca30-f056-7580-a115-f25e420c9a1e","minimal":true,"title":"Fix CI","model":"dfmodel","model_name":"DeepSeek-V4-Flash","usage":{"input_tokens":585800,"output_tokens":5600,"cache_read_tokens":453200,"cache_write_tokens":1200,"reasoning_tokens":800,"requests":10,"models":[{"provider":"qoder-team","model":"DeepSeek-Flash","input_tokens":585800,"output_tokens":5600,"cache_read_tokens":453200,"requests":10}]}}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	got := ReadExitMetaFile(path)
	if got == nil || got.SessionID != "01a2ca30-f056-7580-a115-f25e420c9a1e" || !got.Minimal || got.Title != "Fix CI" || got.Model != "dfmodel" || got.ModelName != "DeepSeek-V4-Flash" {
		t.Fatalf("unexpected ExitMeta: %+v", got)
	}
	if got.Usage == nil || got.Usage.InputTokens != 585800 || got.Usage.OutputTokens != 5600 || got.Usage.CacheReadTokens != 453200 || got.Usage.CacheWriteTokens != 1200 || got.Usage.ReasoningTokens != 800 || got.Usage.Requests != 10 || len(got.Usage.Models) != 1 || got.Usage.Models[0].Provider != "qoder-team" || got.Usage.Models[0].Model != "DeepSeek-Flash" {
		t.Fatalf("unexpected ExitMeta.Usage: %+v", got.Usage)
	}

	// Usage-only ExitMeta (without session_id/title/model) is still accepted.
	usageOnlyPath, err := CreateExitMetaFile("usage_only")
	if err != nil {
		t.Fatalf("CreateExitMetaFile(usage_only): %v", err)
	}
	defer os.Remove(usageOnlyPath)
	if err := os.WriteFile(usageOnlyPath, []byte(`{"usage":{"input_tokens":1000,"output_tokens":200,"requests":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	usageOnly := ReadExitMetaFile(usageOnlyPath)
	if usageOnly == nil || usageOnly.Usage == nil || usageOnly.Usage.Requests != 1 {
		t.Fatalf("expected usage-only ExitMeta accepted, got %+v", usageOnly)
	}
}

func TestFormatExitSummaryUnifiedOutput(t *testing.T) {
	if got := FormatExitSummary(ExitSummaryInput{}); got != "" {
		t.Fatalf("expected empty summary when no session/usage/log, got %q", got)
	}

	// Cache read only: 585.8K in (453.2K cached) · 5.6K out (10 reqs).
	out := FormatExitSummary(ExitSummaryInput{
		Meta: &ExitMeta{
			SessionID: "01a2ca30-f056-7580-a115-f25e420c9a1e",
			Minimal:   false,
			Title:     "Refactor provider picker",
			Usage: &ExitUsage{
				InputTokens:     585800,
				OutputTokens:    5600,
				CacheReadTokens: 453200,
				Requests:        10,
				Models: []ExitUsageModel{
					{
						Provider:        "qoder-demo",
						Model:           "Auto",
						InputTokens:     585800,
						OutputTokens:    5600,
						CacheReadTokens: 453200,
						Requests:        10,
					},
				},
			},
		},
		ProviderName:   "qoder-demo",
		DefaultModel:   "Auto",
		ResumeCmd:      "gbx",
		LogPath:        "/tmp/gbx-debug.log",
		RuntimeLogPath: "/tmp/gbx-debug-runtime.log",
	})
	if !strings.HasPrefix(out, "── gbx ──") {
		t.Fatalf("exit summary must start immediately without leading blank line, got:\n%q", out)
	}
	for _, want := range []string{
		"  Title:    Refactor provider picker\n",
		"  Provider: qoder-demo (Auto)\n",
		"  Tokens:   585.8K in (453.2K cached) · 5.6K out (10 reqs)\n",
		"  Resume:   gbx --resume 01a2ca30-f056-7580-a115-f25e420c9a1e\n",
		"  Log:      /tmp/gbx-debug.log\n",
		"  Runtime:  /tmp/gbx-debug-runtime.log\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("exit summary missing %q:\n%s", want, out)
		}
	}
	// RuntimeLogPath alone is also sufficient to render an exit summary.
	runtimeOnly := FormatExitSummary(ExitSummaryInput{RuntimeLogPath: "/tmp/gbx-debug-runtime.log"})
	if !strings.Contains(runtimeOnly, "  Runtime:  /tmp/gbx-debug-runtime.log\n") {
		t.Fatalf("expected runtime-only exit summary, got:\n%s", runtimeOnly)
	}
	// Single model matching active provider omits redundant breakdown row.
	if strings.Contains(out, "qoder-demo / Auto:") {
		t.Fatalf("expected single active-provider model to omit breakdown sub-row:\n%s", out)
	}

	// Both cache read and cache write, singular 1 req.
	bothCache := FormatExitSummary(ExitSummaryInput{
		Meta: &ExitMeta{
			SessionID: "sess-both-cache",
			Usage: &ExitUsage{
				InputTokens:      12400,
				OutputTokens:     2500,
				CacheReadTokens:  4000,
				CacheWriteTokens: 1500,
				Requests:         1,
			},
		},
	})
	if !strings.Contains(bothCache, "Tokens:   12.4K in (4.0K cached, 1.5K cache write) · 2.5K out (1 req)") {
		t.Fatalf("unexpected both-cache formatting:\n%s", bothCache)
	}

	// Cache write only.
	writeOnly := FormatExitSummary(ExitSummaryInput{
		Meta: &ExitMeta{
			SessionID: "sess-write-cache",
			Usage: &ExitUsage{
				InputTokens:      8000,
				OutputTokens:     500,
				CacheWriteTokens: 2000,
				Requests:         2,
			},
		},
	})
	if !strings.Contains(writeOnly, "Tokens:   8.0K in (2.0K cache write) · 500 out (2 reqs)") {
		t.Fatalf("unexpected write-only cache formatting:\n%s", writeOnly)
	}

	// No cache tokens at all.
	noCache := FormatExitSummary(ExitSummaryInput{
		Meta: &ExitMeta{
			SessionID: "sess-no-cache",
			Usage: &ExitUsage{
				InputTokens:  3000,
				OutputTokens: 400,
				Requests:     3,
			},
		},
	})
	if !strings.Contains(noCache, "Tokens:   3.0K in · 400 out (3 reqs)") {
		t.Fatalf("unexpected no-cache formatting:\n%s", noCache)
	}
}

func TestBuildResumeCommandMinimalAndExplicitProvider(t *testing.T) {
	got := BuildResumeCommand("gbx --provider claude", true, "sess-123")
	if got != "gbx --provider claude --minimal --resume sess-123" {
		t.Fatalf("got %q", got)
	}
}

func TestResolveExitDisplayModelAndRuntimeHotSwitchBreakdown(t *testing.T) {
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

	// Multi-provider runtime-reported ExitUsage merges identical (provider, model)
	// entries and keeps different providers sharing a model name strictly separate.
	out := FormatExitSummary(ExitSummaryInput{
		Meta: &ExitMeta{
			SessionID: "sess-hotswitch",
			Title:     "Hot switch attribution",
			Usage: &ExitUsage{
				InputTokens:     76500,
				OutputTokens:    3200,
				CacheReadTokens: 40000,
				Requests:        8,
				Models: []ExitUsageModel{
					{Provider: "qoder-team", Model: "DeepSeek-Flash", InputTokens: 60000, OutputTokens: 1500, Requests: 3},
					{Provider: "qoder-team", Model: "DeepSeek-Flash", InputTokens: 3500, OutputTokens: 500, Requests: 1},
					{Provider: "qoder-team", Model: "Auto", InputTokens: 2000, OutputTokens: 300, Requests: 1},
					{Provider: "cc", Model: "deepseek-v4.1-flash", InputTokens: 10000, OutputTokens: 800, Requests: 2},
					{Provider: "cc", Model: "Auto", InputTokens: 1000, OutputTokens: 100, Requests: 1},
				},
			},
		},
		ProviderName: "cc",
		DefaultModel: "deepseek-v4.1-flash",
		ResumeCmd:    "gbx --provider cc",
	})
	for _, want := range []string{
		"Provider: cc (deepseek-v4.1-flash)",
		"Tokens:   76.5K in (40.0K cached) · 3.2K out (8 reqs)",
		"            qoder-team / DeepSeek-Flash: 63.5K in / 2.0K out (4 reqs)",
		"            qoder-team / Auto: 2.0K in / 300 out (1 req)",
		"            cc / deepseek-v4.1-flash: 10.0K in / 800 out (2 reqs)",
		"            cc / Auto: 1.0K in / 100 out (1 req)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("hot-switch exit summary missing %q:\n%s", want, out)
		}
	}

	// Single usage entry whose provider differs from final active ProviderName still renders sub-row.
	singleDiff := FormatExitSummary(ExitSummaryInput{
		Meta: &ExitMeta{
			SessionID: "sess-diff-prov",
			Usage: &ExitUsage{
				InputTokens:  5000,
				OutputTokens: 400,
				Requests:     2,
				Models: []ExitUsageModel{
					{Provider: "qoder-team", Model: "DeepSeek-Flash", InputTokens: 5000, OutputTokens: 400, Requests: 2},
				},
			},
		},
		ProviderName: "cc",
		DefaultModel: "deepseek-v4.1-flash",
	})
	if !strings.Contains(singleDiff, "            qoder-team / DeepSeek-Flash: 5.0K in / 400 out (2 reqs)") {
		t.Fatalf("expected provider attribution sub-row when single usage entry differs from active provider:\n%s", singleDiff)
	}

	// Empty provider falls back to plain <model> without a leading slash.
	unattributed := FormatExitSummary(ExitSummaryInput{
		Meta: &ExitMeta{
			SessionID: "sess-plain",
			Usage: &ExitUsage{
				InputTokens:  3500,
				OutputTokens: 700,
				Requests:     4,
				Models: []ExitUsageModel{
					{Model: "DeepSeek-V4-Flash", InputTokens: 1500, OutputTokens: 300, Requests: 2},
					{Model: "Sonus", InputTokens: 2000, OutputTokens: 400, Requests: 2},
				},
			},
		},
	})
	for _, want := range []string{
		"            DeepSeek-V4-Flash: 1.5K in / 300 out (2 reqs)",
		"            Sonus: 2.0K in / 400 out (2 reqs)",
	} {
		if !strings.Contains(unattributed, want) {
			t.Fatalf("unattributed exit summary missing %q:\n%s", want, unattributed)
		}
	}
}

func TestRunWithProfileAndResumeOmitsPreLaunchBannerAndDisplaysRuntimeUsage(t *testing.T) {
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
  printf '{"session_id":"sess-no-banner","title":"No Banner Test","model":"dfmodel","usage":{"input_tokens":585800,"output_tokens":5600,"cache_read_tokens":453200,"requests":10,"models":[{"provider":"%s","model":"DeepSeek-V4-Flash","input_tokens":585800,"output_tokens":5600,"cache_read_tokens":453200,"requests":10}]}}\n' "$GBX_PROVIDER_NAME" > "$GBX_EXIT_META_FILE"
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
		"Tokens:   585.8K in (453.2K cached) · 5.6K out (10 reqs)",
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

func TestRunWithOptionsDebugPairsRuntimeLogInExitSummary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX sh")
	}
	fakeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m1","object":"model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(fakeUpstream.Close)

	logDir := t.TempDir()
	t.Setenv("GBX_LOG_FILE", filepath.Join(logDir, runtimelog.DefaultLogName))
	t.Setenv("GBX_DEBUG_LOG", "")
	t.Setenv("GBX_GROK_DEBUG_LOG", "")
	t.Setenv("GBX_GROK_LOG_FILE", "")

	origLevel := oauthproxy.CurrentLogLevel()
	oauthproxy.ConfigureLogLevel(oauthproxy.LogLevelDebug)
	t.Cleanup(func() {
		oauthproxy.CloseLog()
		oauthproxy.ConfigureLogLevel(origLevel)
	})

	scriptPath := filepath.Join(t.TempDir(), "fake-grok-debug")
	script := `#!/bin/sh
if [ -n "$GBX_GROK_DEBUG_LOG" ]; then
  printf 'runtime debug event\n' >> "$GBX_GROK_DEBUG_LOG"
fi
if [ -n "$GBX_EXIT_META_FILE" ]; then
  printf '{"session_id":"sess-debug-pair","title":"Debug Pair"}\n' > "$GBX_EXIT_META_FILE"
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
		Name:     "debug-prov",
		Type:     "openai",
		Endpoint: fakeUpstream.URL + "/v1",
		APIKey:   "test-key",
		Model:    "m1",
	}
	runErr := RunWithOptions(scriptPath, prov, PrepareOptions{
		SessionName:   "grok_pairtest",
		Profile:       t.TempDir(),
		ResumeCmd:     "gbx",
		EnableControl: true,
	}, nil)
	_ = wPipe.Close()
	os.Stderr = origStderr
	captured, readErr := io.ReadAll(rPipe)
	_ = rPipe.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if runErr != nil {
		t.Fatalf("RunWithOptions: %v (stderr=%s)", runErr, captured)
	}

	wantProxyLog := filepath.Join(logDir, "gbx-debug-grok_pairtest.log")
	wantRuntimeLog := filepath.Join(logDir, "gbx-debug-runtime-grok_pairtest.log")
	stderrText := string(captured)
	wantBlock := "  Log:      " + wantProxyLog + "\n  Runtime:  " + wantRuntimeLog + "\n"
	if !strings.Contains(stderrText, wantBlock) {
		t.Fatalf("exit summary missing aligned Log/Runtime block %q:\n%s", wantBlock, stderrText)
	}
	if got, err := os.ReadFile(wantRuntimeLog); err != nil || !strings.Contains(string(got), "runtime debug event") {
		t.Fatalf("paired runtime debug log not written: err=%v content=%q", err, got)
	}

	// When runtime exits before creating the paired debug log file, Runtime: must be omitted.
	noWriteScript := filepath.Join(t.TempDir(), "fake-grok-nowrite")
	if err := os.WriteFile(noWriteScript, []byte("#!/bin/sh\nif [ -n \"$GBX_EXIT_META_FILE\" ]; then\n  printf '{\"session_id\":\"sess-nowrite\"}\\n' > \"$GBX_EXIT_META_FILE\"\nfi\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	rPipe2, wPipe2, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = wPipe2
	runErr2 := RunWithOptions(noWriteScript, prov, PrepareOptions{
		SessionName:   "grok_nowritetest",
		Profile:       t.TempDir(),
		ResumeCmd:     "gbx",
		EnableControl: true,
	}, nil)
	_ = wPipe2.Close()
	os.Stderr = origStderr
	captured2, readErr2 := io.ReadAll(rPipe2)
	_ = rPipe2.Close()
	if readErr2 != nil {
		t.Fatal(readErr2)
	}
	if runErr2 != nil {
		t.Fatalf("RunWithOptions (nowrite): %v (stderr=%s)", runErr2, captured2)
	}
	stderr2 := string(captured2)
	wantProxyLog2 := filepath.Join(logDir, "gbx-debug-grok_nowritetest.log")
	if !strings.Contains(stderr2, "  Log:      "+wantProxyLog2+"\n") {
		t.Fatalf("nowrite exit summary missing Log row:\n%s", stderr2)
	}
	if strings.Contains(stderr2, "  Runtime:") {
		t.Fatalf("nowrite exit summary must omit Runtime row when file does not exist:\n%s", stderr2)
	}
}
