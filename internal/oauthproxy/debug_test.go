package oauthproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetLogLevelWritesAndDisables(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gbx.log")
	SetLogLevel(LogLevelOff, "")

	SetLogLevel(LogLevelInfo, path)
	if !LogEnabled() || CurrentLogLevel() != LogLevelInfo {
		t.Fatalf("log state = enabled:%t level:%s", LogEnabled(), CurrentLogLevel())
	}
	LogInfof("runtime start provider=chatgpt backend=codex port=1234")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if !strings.Contains(string(data), "level=INFO") || !strings.Contains(string(data), "runtime start provider=chatgpt") {
		t.Fatalf("unexpected slog entry: %s", data)
	}

	SetLogLevel(LogLevelOff, "")
	if LogEnabled() {
		t.Fatal("expected log disabled after off")
	}
	sizeBefore := len(data)
	LogInfof("should not write")
	data2, _ := os.ReadFile(path)
	if len(data2) != sizeBefore {
		t.Fatalf("log grew after disable: before=%d after=%d", sizeBefore, len(data2))
	}
}

func TestConfigureLogLevelDoesNotCreateSharedFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GBX_LOG_FILE", "")
	ConfigureLogLevel(LogLevelInfo)
	t.Cleanup(func() { _ = SetLogLevel(LogLevelOff, "") })
	if !LogConfigured() || LogEnabled() {
		t.Fatalf("configured=%t enabled=%t", LogConfigured(), LogEnabled())
	}
	if _, err := os.Stat(ResolveLogTemplatePath()); !os.IsNotExist(err) {
		t.Fatalf("configuration created shared file: %v", err)
	}
}

func TestEnsureSessionLogCreatesOnlySuffixedRuntimeFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GBX_LOG_FILE", "")
	ConfigureLogLevel(LogLevelInfo)
	t.Cleanup(func() { _ = SetLogLevel(LogLevelOff, "") })
	path, owned, err := EnsureSessionLog("runtime")
	if err != nil {
		t.Fatal(err)
	}
	if !owned || !LogEnabled() || !strings.Contains(filepath.Base(path), "gbx-debug-runtime_") {
		t.Fatalf("path=%q owned=%t enabled=%t", path, owned, LogEnabled())
	}
	if _, err := os.Stat(ResolveLogTemplatePath()); !os.IsNotExist(err) {
		t.Fatalf("session logging created the unsuffixed template: %v", err)
	}
	CloseLog()
	if LogEnabled() || !LogConfigured() {
		t.Fatalf("after close: enabled=%t configured=%t", LogEnabled(), LogConfigured())
	}
}

func TestSetLogLevelReportsFileFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetLogLevel(LogLevelInfo, filepath.Join(blocker, "session.log")); err == nil {
		t.Fatal("expected log path error")
	}
	if LogEnabled() {
		t.Fatal("failed sink should not be active")
	}
}

func TestExplicitLogSeverity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "severity.log")
	if err := SetLogLevel(LogLevelDebug, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetLogLevel(LogLevelOff, "") })
	LogInfof("failed wording stays explicitly info")
	LogUpstreamEvent(403, "status=403")
	LogUpstreamEvent(503, "status=503")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"level=INFO msg=\"failed wording stays explicitly info\"", "level=WARN msg=\"status=403\"", "level=ERROR msg=\"status=503\""} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in log:\n%s", want, text)
		}
	}
}

func TestStructuredEventCarriesCorrelationFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.log")
	if err := SetLogLevel(LogLevelDebug, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetLogLevel(LogLevelOff, "") })

	ctx, requestID := withRequestLogID(context.Background())
	if requestID == "" || requestLogID(ctx) != requestID {
		t.Fatalf("request id was not retained: generated=%q retained=%q", requestID, requestLogID(ctx))
	}
	ctxAgain, requestIDAgain := withRequestLogID(ctx)
	if requestIDAgain != requestID || requestLogID(ctxAgain) != requestID {
		t.Fatalf("request id changed inside one request: first=%q second=%q", requestID, requestIDAgain)
	}

	LogWarnEvent("upstream_retry", "component", "kiro", "request_id", requestID,
		"status", 429, "retry_after", "2")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"level=WARN", "msg=upstream_retry", "component=kiro", "request_id=" + requestID,
		"status=429", "retry_after=2",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in structured log:\n%s", want, text)
		}
	}
}

func TestLogInfofNoOpWhenDisabled(t *testing.T) {
	SetLogLevel(LogLevelOff, "")
	var buf bytes.Buffer
	LogInfof("ignored provider=%s", "chatgpt")
	if buf.Len() != 0 {
		t.Fatalf("unexpected output: %q", buf.String())
	}
}

func TestDebugHTTPBodyRequiresDebugLevel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "payload.log")
	SetLogLevel(LogLevelOff, "")
	t.Cleanup(func() { SetLogLevel(LogLevelOff, "") })

	t.Setenv("GBX_LOG_PAYLOADS", "1")
	SetLogLevel(LogLevelInfo, path)
	DebugHTTPBody("request", []byte(`{"input":"not logged at info"}`))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if strings.Contains(string(data), "not logged at info") {
		t.Fatalf("payload was logged at info: %s", data)
	}

	// Default off at debug level unless GBX_LOG_PAYLOADS is opted in.
	t.Setenv("GBX_LOG_PAYLOADS", "")
	SetLogLevel(LogLevelDebug, path)
	DebugHTTPBody("request", []byte(`{"input":"suppressed by default"}`))
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read debug log: %v", err)
	}
	if strings.Contains(string(data), "suppressed by default") {
		t.Fatalf("payload should be suppressed by default at debug: %s", data)
	}

	t.Setenv("GBX_LOG_PAYLOADS", "yes")
	DebugHTTPBody("request", []byte(`{"input":"logged"}`))
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read debug log: %v", err)
	}
	if !strings.Contains(string(data), "level=DEBUG") || !strings.Contains(string(data), "logged") {
		t.Fatalf("payload missing at debug with GBX_LOG_PAYLOADS=yes: %s", data)
	}
}

func TestQoderDebugLogsOmitFullPayloadsByDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_CONFIG_DIR", filepath.Join(home, "cfg"))
	t.Setenv("GBX_LOG_PAYLOADS", "")

	authDir, err := ensureAuthDir()
	if err != nil {
		t.Fatal(err)
	}
	credPath := filepath.Join(authDir, "qoder-log-test.json")
	rawCred, _ := json.Marshal(map[string]any{
		"type": ProviderQoder, "access_token": "valid-access", "refresh_token": "refresh",
		"user_id": "user-log", "machine_id": "machine-log", "email": "log@example.test",
		"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
	})
	if err := os.WriteFile(credPath, rawCred, 0o600); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/algo/api/v2/model/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"chat": []any{
				map[string]any{
					"key": "qmodel", "enable": true, "display_name": "CATALOG_MARKER_XYZ",
					"max_input_tokens": 180000, "max_output_tokens": 32768, "source": "system",
				},
			}})
		case "/algo/api/v2/service/pro/sse/agent_chat_generation":
			w.Header().Set("Content-Type", "text/event-stream")
			writeQoderTestSSE(w, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "ok"}}}})
			writeQoderTestSSE(w, map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "delta": map[string]any{}}}})
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	origAPI, origCenter := qoderAPIBaseURL, qoderCenterBaseURL
	qoderAPIBaseURL, qoderCenterBaseURL = server.URL, server.URL
	t.Cleanup(func() { qoderAPIBaseURL, qoderCenterBaseURL = origAPI, origCenter })

	logPath := filepath.Join(t.TempDir(), "qoder-debug.log")
	if err := SetLogLevel(LogLevelDebug, logPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetLogLevel(LogLevelOff, "") })

	runTurn := func(prompt string) {
		t.Helper()
		rt, err := StartOAuth(WithForceModelCatalogRefresh(context.Background()), ProviderQoder, "", filepath.Base(credPath))
		if err != nil {
			t.Fatalf("StartOAuth: %v", err)
		}
		defer rt.Stop()
		req, _ := http.NewRequest(http.MethodPost, rt.Endpoint()+"/responses",
			strings.NewReader(`{"model":"qmodel","stream":false,"input":"`+prompt+`"}`))
		req.Header.Set("Authorization", "Bearer "+rt.APIKey())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /responses: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
	}

	// Default debug mode: compact metadata present, full catalog/request bodies omitted.
	runTurn("PROMPT_SECRET_DEFAULT_OFF")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"model_catalog_fetched", "request_converted", "body_bytes=", "upstream_request", "encoded_bytes=", "upstream_response", "status=200", "request_complete"} {
		if !strings.Contains(text, want) {
			t.Fatalf("debug log missing compact metadata %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"http payload data", "CATALOG_MARKER_XYZ", "PROMPT_SECRET_DEFAULT_OFF"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("debug log leaked full payload %q without GBX_LOG_PAYLOADS:\n%s", forbidden, text)
		}
	}

	// Explicit opt-in: both Qoder /models catalog and agent_chat_generation payloads are logged.
	t.Setenv("GBX_LOG_PAYLOADS", "1")
	runTurn("PROMPT_SECRET_OPTED_IN")
	data, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	text = string(data)
	for _, want := range []string{"qoder model catalog", "CATALOG_MARKER_XYZ", "qoder request", "PROMPT_SECRET_OPTED_IN"} {
		if !strings.Contains(text, want) {
			t.Fatalf("debug log with GBX_LOG_PAYLOADS=1 missing %q:\n%s", want, text)
		}
	}
}

func TestResolveLogTemplatePathDefaultsAndOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_LOG_FILE", "")
	t.Setenv("GBX_DEBUG_LOG", "")

	want := filepath.Join(home, ".gbx", "logs", "gbx-debug.log")
	if got := ResolveLogTemplatePath(); got != want {
		t.Fatalf("ResolveLogTemplatePath = %q, want %q", got, want)
	}
	t.Setenv("GBX_LOG_FILE", "/var/log/elsewhere.log")
	if got := ResolveLogTemplatePath(); got != "/var/log/elsewhere.log" {
		t.Fatalf("GBX_LOG_FILE override ignored: %q", got)
	}
}

func TestSessionLogPathIsDerivedFromBase(t *testing.T) {
	t.Setenv("GBX_LOG_FILE", "/var/log/gbx/debug.log")
	if got, want := SessionLogPath("claude_9f2c1b7d"), "/var/log/gbx/debug-claude_9f2c1b7d.log"; got != want {
		t.Fatalf("SessionLogPath = %q, want %q", got, want)
	}
	if got, want := SessionLogPath("../../etc/passwd"), "/var/log/gbx/debug-etcpasswd.log"; got != want {
		t.Fatalf("sanitized session path = %q, want %q", got, want)
	}
}

func TestSafeLogEndpointRemovesCredentialBearingURLParts(t *testing.T) {
	got := SafeLogEndpoint("https://user:password@example.com/v1/responses?api_key=secret#token")
	if want := "https://example.com/v1/responses"; got != want {
		t.Fatalf("SafeLogEndpoint = %q, want %q", got, want)
	}
	if got := SafeLogEndpoint("oauth://qoder"); got != "oauth://qoder" {
		t.Fatalf("OAuth endpoint changed: %q", got)
	}
	if got := SafeLogEndpoint("https://example.com/%zz"); got != "<invalid>" {
		t.Fatalf("invalid endpoint = %q, want <invalid>", got)
	}
}

func TestSetLogLevelCreatesTheLogDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_LOG_FILE", "")
	t.Cleanup(func() { SetLogLevel(LogLevelOff, "") })

	path := ResolveLogTemplatePath()
	SetLogLevel(LogLevelInfo, path)
	if !LogEnabled() {
		t.Fatal("log did not enable; the log directory was probably not created")
	}
	LogInfof("hello")
	SetLogLevel(LogLevelOff, "")

	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("log directory was not created: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Errorf("log directory mode = %o, want 700", mode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if !bytes.Contains(data, []byte("hello")) {
		t.Fatalf("log content = %q", data)
	}
}

func TestParseLogLevel(t *testing.T) {
	for raw, want := range map[string]LogLevel{
		"off": LogLevelOff, "debug": LogLevelDebug, "info": LogLevelInfo,
		"warn": LogLevelWarn, "warning": LogLevelWarn, "error": LogLevelError,
	} {
		got, ok := ParseLogLevel(raw)
		if !ok || got != want {
			t.Errorf("ParseLogLevel(%q) = %q, %t; want %q, true", raw, got, ok, want)
		}
	}
}
