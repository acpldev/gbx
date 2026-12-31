package runtimelog

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAcquireSessionLogRefcountsConcurrentRuntimes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GBX_LOG_FILE", "")
	ConfigureLogLevel(LogLevelInfo)
	t.Cleanup(func() { _ = SetLogLevel(LogLevelOff, "") })

	path1, release1, err := AcquireSessionLog("runtime")
	if err != nil || path1 == "" || !LogEnabled() {
		t.Fatalf("first acquire: path=%q enabled=%t err=%v", path1, LogEnabled(), err)
	}
	path2, release2, err := AcquireSessionLog("runtime")
	if err != nil || path2 != path1 {
		t.Fatalf("second acquire: path=%q want=%q err=%v", path2, path1, err)
	}

	// Releasing the first runtime must keep the log open for the second.
	release1()
	if !LogEnabled() {
		t.Fatal("closing first runtime closed log still used by second runtime")
	}
	// Concurrent logging while closing must remain race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				LogInfof("concurrent runtime log entry")
			}
		}()
	}
	release2()
	wg.Wait()
	if LogEnabled() || !LogConfigured() {
		t.Fatalf("after final release: enabled=%t configured=%t", LogEnabled(), LogConfigured())
	}
}

func TestDebugHTTPBodyGatedByGBXLogPayloads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "payload.log")
	t.Cleanup(func() { _ = SetLogLevel(LogLevelOff, "") })

	if err := SetLogLevel(LogLevelDebug, path); err != nil {
		t.Fatal(err)
	}

	// Default off even when DEBUG logging is active.
	for _, raw := range []string{"", "0", "false", "no", "off", "random"} {
		t.Setenv("GBX_LOG_PAYLOADS", raw)
		if LogPayloadsEnabled() {
			t.Fatalf("LogPayloadsEnabled() = true for GBX_LOG_PAYLOADS=%q, want false", raw)
		}
		DebugHTTPBody("request", []byte(`{"secret":"suppressed-`+raw+`"}`))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "http payload") || strings.Contains(string(data), "suppressed-") {
		t.Fatalf("full payload logged without GBX_LOG_PAYLOADS opt-in:\n%s", data)
	}

	// Opt-in accepts 1 / true / yes case-insensitively at debug level only.
	for _, raw := range []string{"1", "true", "TRUE", "yes", "Yes"} {
		t.Setenv("GBX_LOG_PAYLOADS", raw)
		if !LogPayloadsEnabled() {
			t.Fatalf("LogPayloadsEnabled() = false for GBX_LOG_PAYLOADS=%q, want true", raw)
		}
		marker := "allowed-" + raw
		DebugHTTPBody("request", []byte(`{"input":"`+marker+`"}`))
		data, err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), marker) {
			t.Fatalf("payload missing for GBX_LOG_PAYLOADS=%q:\n%s", raw, data)
		}
	}

	// Never logged at INFO level even when GBX_LOG_PAYLOADS=1.
	t.Setenv("GBX_LOG_PAYLOADS", "1")
	if err := SetLogLevel(LogLevelInfo, path); err != nil {
		t.Fatal(err)
	}
	if LogPayloadsEnabled() {
		t.Fatal("LogPayloadsEnabled() must be false at INFO level")
	}
	DebugHTTPBody("request", []byte(`{"input":"info-blocked"}`))
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "info-blocked") {
		t.Fatalf("payload leaked at INFO level:\n%s", data)
	}
}

func TestDebugHTTPErrorBodyTruncatesUnlessPayloadsEnabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "error-body.log")
	t.Cleanup(func() { _ = SetLogLevel(LogLevelOff, "") })
	if err := SetLogLevel(LogLevelDebug, path); err != nil {
		t.Fatal(err)
	}

	t.Setenv("GBX_LOG_PAYLOADS", "")
	oversized := []byte(strings.Repeat("E", DefaultErrorBodyDebugMaxBytes+2048) + "TAIL_MARKER")
	DebugHTTPErrorBody("upstream error", oversized)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "truncated=true") || strings.Contains(text, "TAIL_MARKER") {
		t.Fatalf("expected truncated error body without GBX_LOG_PAYLOADS:\n%s", text[:min(len(text), 400)])
	}

	// With GBX_LOG_PAYLOADS=true, error body is logged without truncation.
	t.Setenv("GBX_LOG_PAYLOADS", "true")
	DebugHTTPErrorBody("upstream error full", oversized)
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "TAIL_MARKER") {
		t.Fatal("expected full error body when GBX_LOG_PAYLOADS=true")
	}
}
